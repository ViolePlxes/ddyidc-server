package ai

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"ddyidc/internal/shared/snowflake"
	"gorm.io/gorm"
)

// AccountView 管理端账户视图：账户 + 套餐名 + 本月用量。
type AccountView struct {
	Account
	PlanName  string `json:"planName"`
	KeyCount  int64  `json:"keyCount"`
	MonthUsed int64  `json:"monthUsed"`
}

// AdminAccounts 分页列出已开通账户。
func (s *Service) AdminAccounts(ctx context.Context, page, pageSize int) ([]AccountView, int64, error) {
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 20
	}
	var total int64
	if err := s.db.WithContext(ctx).Table(accountTable).Where("status<>?", AccountClosed).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var accounts []Account
	if err := s.db.WithContext(ctx).Table(accountTable).Where("status<>?", AccountClosed).
		Order("updated_at DESC").Offset((page - 1) * pageSize).Limit(pageSize).Find(&accounts).Error; err != nil {
		return nil, 0, err
	}
	views := make([]AccountView, 0, len(accounts))
	for _, account := range accounts {
		view := AccountView{Account: account}
		if plan, err := s.planByID(ctx, account.PlanID, true); err == nil {
			view.PlanName = plan.Name
		}
		_ = s.db.WithContext(ctx).Table(keyTable).Where("uid=? AND deleted=0", account.UID).Count(&view.KeyCount).Error
		view.MonthUsed = account.QuotaUsed
		views = append(views, view)
	}
	return views, total, nil
}

// UpdateAccountInput 管理端改套餐/额度/状态/备注。
type UpdateAccountInput struct {
	PlanID     *int64  `json:"planId"`
	QuotaMonth *int64  `json:"quotaMonth"`
	Status     *int    `json:"status"`
	Note       *string `json:"note"`
}

// UpdateAccount 改套餐或额度后，逐个 Key 重建上游限额（失败入队重试）。
func (s *Service) UpdateAccount(ctx context.Context, adminID int64, operatorIP string, uid int64, in UpdateAccountInput) (Account, error) {
	account, err := s.applyAccountPatch(ctx, uid, in)
	if err != nil {
		return Account{}, err
	}
	if in.QuotaMonth != nil || in.PlanID != nil {
		if err := s.resyncAccountQuotas(ctx, account); err != nil {
			return Account{}, err
		}
	}
	if in.Status != nil {
		s.syncAccountStatus(ctx, uid, *in.Status)
	}
	_ = s.audit(ctx, adminID, "account_update", itoa64(uid), map[string]any{
		"planId": in.PlanID, "quotaMonth": in.QuotaMonth, "status": in.Status, "note": in.Note,
	}, operatorIP)
	return s.accountByUID(ctx, uid)
}

// applyAccountPatch 校验并写入套餐/额度/状态/备注，返回更新后的账户快照。
func (s *Service) applyAccountPatch(ctx context.Context, uid int64, in UpdateAccountInput) (Account, error) {
	if uid <= 0 {
		return Account{}, invalidParam("客户 ID 无效")
	}
	account, err := s.accountByUID(ctx, uid)
	if err != nil {
		return Account{}, err
	}
	updates := map[string]any{}
	if in.PlanID != nil {
		if _, err := s.planByID(ctx, *in.PlanID, true); err != nil {
			return Account{}, err
		}
		updates["plan_id"] = *in.PlanID
		account.PlanID = *in.PlanID
		if in.QuotaMonth == nil {
			plan, _ := s.planByID(ctx, *in.PlanID, true)
			updates["quota_month"] = plan.MonthlyTokens
			account.QuotaMonth = plan.MonthlyTokens
		}
	}
	if in.QuotaMonth != nil {
		if *in.QuotaMonth < 0 {
			return Account{}, invalidParam("月度额度不能为负")
		}
		updates["quota_month"] = *in.QuotaMonth
		account.QuotaMonth = *in.QuotaMonth
	}
	if in.Status != nil {
		switch *in.Status {
		case AccountActive, AccountArrears, AccountSuspended, AccountClosed:
			updates["status"] = *in.Status
			account.Status = *in.Status
		default:
			return Account{}, invalidParam("状态取值无效")
		}
	}
	if in.Note != nil {
		note := truncate(strings.TrimSpace(*in.Note), 240)
		updates["note"] = note
		account.Note = note
	}
	if len(updates) > 0 {
		if err := s.db.WithContext(ctx).Table(accountTable).Where("uid=?", uid).Updates(updates).Error; err != nil {
			return Account{}, err
		}
	}
	return account, nil
}

// resyncAccountQuotas 把新额度推到该账户所有 Key；单项失败进补偿队列。
func (s *Service) resyncAccountQuotas(ctx context.Context, account Account) error {
	var keys []Key
	if err := s.db.WithContext(ctx).Table(keyTable).Where("uid=? AND deleted=0", account.UID).Find(&keys).Error; err != nil {
		return err
	}
	for _, key := range keys {
		if err := s.ensureQuota(ctx, account, key); err != nil {
			_ = s.enqueueQuota(ctx, account, key, err)
		}
	}
	return nil
}

// syncAccountStatus 状态变化时同步上游 Key 的启停；失败只记录，不回滚状态。
func (s *Service) syncAccountStatus(ctx context.Context, uid int64, status int) {
	switch status {
	case AccountActive:
		_ = s.syncAccountKeys(ctx, uid, true)
	case AccountArrears, AccountSuspended, AccountClosed:
		_ = s.syncAccountKeys(ctx, uid, false)
	}
}

// ResetAccountQuota 手动清零当月已用（不影响历史明细与账单）。
func (s *Service) ResetAccountQuota(ctx context.Context, adminID int64, operatorIP string, uid int64) (Account, error) {
	account, err := s.accountByUID(ctx, uid)
	if err != nil {
		return Account{}, err
	}
	now := s.now()
	if err := s.db.WithContext(ctx).Table(accountTable).Where("uid=?", uid).Updates(map[string]any{
		"quota_used": 0, "overage_tokens": 0, "period": forPeriod(now), "reset_at": nextResetAt(now),
	}).Error; err != nil {
		return Account{}, err
	}
	if counter, ok := s.quota.(*RedisQuotaCounter); ok {
		_ = counter.Reset(ctx, uid, account.Period)
		_ = counter.Reset(ctx, uid, forPeriod(now))
	}
	_ = s.audit(ctx, adminID, "account_reset", itoa64(uid), map[string]any{"period": account.Period}, operatorIP)
	return s.accountByUID(ctx, uid)
}

// CloseAccount 关闭账户：先停上游 Key，再落本地状态；关闭不移除用量与账单。
func (s *Service) CloseAccount(ctx context.Context, adminID int64, operatorIP string, uid int64) error {
	account, err := s.accountByUID(ctx, uid)
	if err != nil {
		return err
	}
	if err := s.syncAccountKeys(ctx, uid, false); err != nil {
		return err
	}
	if err := s.db.WithContext(ctx).Table(accountTable).Where("uid=?", uid).Update("status", AccountClosed).Error; err != nil {
		return err
	}
	_ = s.audit(ctx, adminID, "account_close", itoa64(uid), map[string]any{"planId": account.PlanID}, operatorIP)
	return nil
}

// AdminKeys 管理端查看某客户 Key（无明文、无上游凭证）。
func (s *Service) AdminKeys(ctx context.Context, uid int64) ([]Key, error) {
	var keys []Key
	if err := s.db.WithContext(ctx).Table(keyTable).Where("uid=? AND deleted=0", uid).Order("created_at DESC").Find(&keys).Error; err != nil {
		return nil, err
	}
	return keys, nil
}

// PlanInput 套餐写入参数。
type PlanInput struct {
	ID             int64           `json:"id,string"`
	Name           string          `json:"name"`
	MonthlyTokens  int64           `json:"monthlyTokens"`
	Price          Yuan            `json:"price"`
	OverPricePer1K MicroYuan       `json:"overPricePer1k"`
	ModelScope     json.RawMessage `json:"modelScope"`
	Status         *bool           `json:"status"`
	Sort           int             `json:"sort"`
}

// SavePlan 新增或更新套餐。
func (s *Service) SavePlan(ctx context.Context, adminID int64, operatorIP string, in PlanInput) (Plan, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || len([]rune(name)) > 60 {
		return Plan{}, invalidParam("套餐名称需为 1-60 个字符")
	}
	if in.MonthlyTokens < 0 || in.Price < 0 || in.OverPricePer1K < 0 {
		return Plan{}, invalidParam("额度与价格不能为负")
	}
	scope := in.ModelScope
	if len(scope) == 0 || string(scope) == "null" {
		scope = json.RawMessage("[]")
	}
	if !json.Valid(scope) {
		return Plan{}, invalidParam("模型范围必须是 JSON 数组")
	}
	status := true
	if in.Status != nil {
		status = *in.Status
	}
	now := s.now()
	plan := Plan{ID: in.ID, Name: name, MonthlyTokens: in.MonthlyTokens, Price: in.Price,
		OverPricePer1K: in.OverPricePer1K, ModelScope: scope, Status: status, Sort: in.Sort,
		CreatedAt: now, UpdatedAt: now}
	if plan.ID == 0 {
		plan.ID = snowflake.GenID()
		if err := s.db.WithContext(ctx).Table(planTable).Create(map[string]any{
			"id": plan.ID, "name": plan.Name, "monthly_tokens": plan.MonthlyTokens, "price": plan.Price,
			"over_price_per_1k": plan.OverPricePer1K, "model_scope": string(scope), "status": boolToInt(status), "sort": plan.Sort,
		}).Error; err != nil {
			return Plan{}, err
		}
	} else {
		if err := s.db.WithContext(ctx).Table(planTable).Where("id=?", plan.ID).Updates(map[string]any{
			"name": plan.Name, "monthly_tokens": plan.MonthlyTokens, "price": plan.Price,
			"over_price_per_1k": plan.OverPricePer1K, "model_scope": string(scope),
			"status": boolToInt(status), "sort": plan.Sort,
		}).Error; err != nil {
			return Plan{}, err
		}
	}
	_ = s.audit(ctx, adminID, "plan_save", itoa64(plan.ID), map[string]any{"name": plan.Name, "monthlyTokens": plan.MonthlyTokens}, operatorIP)
	return plan, nil
}

// Plans 列出套餐；includeDisabled=true 用于管理端。
func (s *Service) Plans(ctx context.Context, includeDisabled bool) ([]Plan, error) {
	query := s.db.WithContext(ctx).Table(planTable)
	if !includeDisabled {
		query = query.Where("status=1")
	}
	var plans []Plan
	if err := query.Order("sort,id").Find(&plans).Error; err != nil {
		return nil, err
	}
	return plans, nil
}

// DeletePlan 只在无账户引用时允许删除。
func (s *Service) DeletePlan(ctx context.Context, adminID int64, operatorIP string, id int64) error {
	var count int64
	if err := s.db.WithContext(ctx).Table(accountTable).Where("plan_id=? AND status<>?", id, AccountClosed).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return conflict("仍有账户使用该套餐，请先迁移")
	}
	if err := s.db.WithContext(ctx).Table(planTable).Where("id=?", id).Delete(nil).Error; err != nil {
		return err
	}
	_ = s.audit(ctx, adminID, "plan_delete", itoa64(id), map[string]any{}, operatorIP)
	return nil
}

// ChargeBill 管理端手动重试一张账单的扣款。
func (s *Service) ChargeBill(ctx context.Context, adminID int64, operatorIP string, billID int64) (Bill, error) {
	var bill Bill
	if err := s.db.WithContext(ctx).Table(billTable).Where("id=?", billID).Take(&bill).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return Bill{}, notFound("账单不存在")
		}
		return Bill{}, err
	}
	if bill.Status == BillCharged {
		return bill, nil
	}
	if err := s.chargeBill(ctx, bill); err != nil {
		return Bill{}, err
	}
	_ = s.audit(ctx, adminID, "bill_charge", itoa64(billID), map[string]any{"uid": bill.UID, "period": bill.Period}, operatorIP)
	if err := s.db.WithContext(ctx).Table(billTable).Where("id=?", billID).Take(&bill).Error; err != nil {
		return Bill{}, err
	}
	return bill, nil
}

// AdminBills 管理端账单列表。
func (s *Service) AdminBills(ctx context.Context, uid int64, period string) ([]Bill, error) {
	query := s.db.WithContext(ctx).Table(billTable)
	if uid > 0 {
		query = query.Where("uid=?", uid)
	}
	if period != "" {
		query = query.Where("period=?", period)
	}
	var bills []Bill
	if err := query.Order("created_at DESC").Limit(500).Find(&bills).Error; err != nil {
		return nil, err
	}
	return bills, nil
}

// ParseDay 解析 YYYY-MM-DD，非法时给出可读错误。
func ParseDay(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, invalidParam("日期不能为空")
	}
	day, err := time.ParseInLocation("2006-01-02", raw, time.Local)
	if err != nil {
		return time.Time{}, invalidParam("日期格式应为 YYYY-MM-DD")
	}
	return day, nil
}
