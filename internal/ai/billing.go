package ai

import (
	"context"
	"time"

	"ddyidc/internal/shared/snowflake"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// RunHourlyBilling 把明细聚合进日汇总，并按明细校准账户当月已用额度。
// 幂等：日汇总按 (uid, day) 覆盖写；额度按明细重算，不累加。
func (s *Service) RunHourlyBilling(ctx context.Context) error {
	now := s.now()
	since := now.AddDate(0, 0, -2)
	var rows []struct {
		UID              int64
		Day              time.Time
		Requests         int64
		PromptTokens     int64
		CompletionTokens int64
		TotalTokens      int64
		Cost             MicroYuan
		Billed           MicroYuan
	}
	err := s.db.WithContext(ctx).Raw(`
SELECT uid, DATE(created_at) AS day, COUNT(*) AS requests,
       COALESCE(SUM(prompt_tokens),0) AS prompt_tokens,
       COALESCE(SUM(completion_tokens),0) AS completion_tokens,
       COALESCE(SUM(total_tokens),0) AS total_tokens,
       COALESCE(SUM(cost),0) AS cost, COALESCE(SUM(billed),0) AS billed
FROM `+usageTable+`
WHERE created_at >= ?
GROUP BY uid, DATE(created_at)`, since).Scan(&rows).Error
	if err != nil {
		return err
	}
	for _, row := range rows {
		data := map[string]any{
			"id": snowflake.GenID(), "uid": row.UID, "day": row.Day.Format("2006-01-02"),
			"requests": row.Requests, "prompt_tokens": row.PromptTokens, "completion_tokens": row.CompletionTokens,
			"total_tokens": row.TotalTokens, "cost": row.Cost, "billed": row.Billed,
		}
		if err := s.db.WithContext(ctx).Table(usageDailyTable).Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "uid"}, {Name: "day"}},
			DoUpdates: clause.AssignmentColumns([]string{"requests", "prompt_tokens", "completion_tokens",
				"total_tokens", "cost", "billed"}),
		}).Create(data).Error; err != nil {
			return err
		}
	}
	return s.reconcileQuotaUsed(ctx)
}

// reconcileQuotaUsed 按账期明细重算 quota_used，修正 Redis/DB 计数漂移。
func (s *Service) reconcileQuotaUsed(ctx context.Context) error {
	var accounts []Account
	if err := s.db.WithContext(ctx).Table(accountTable).Select("uid, period, reset_at, quota_used").Find(&accounts).Error; err != nil {
		return err
	}
	for _, account := range accounts {
		if account.Period == "" {
			continue
		}
		since := periodStart(account.Period)
		if since.IsZero() {
			continue
		}
		var total int64
		if err := s.db.WithContext(ctx).Table(usageTable).
			Select("COALESCE(SUM(total_tokens),0)").
			Where("uid=? AND created_at >= ?", account.UID, since).Scan(&total).Error; err != nil {
			return err
		}
		if total != account.QuotaUsed {
			if err := s.db.WithContext(ctx).Table(accountTable).Where("uid=?", account.UID).
				Update("quota_used", total).Error; err != nil {
				return err
			}
			if counter, ok := s.quota.(*RedisQuotaCounter); ok {
				_ = counter.Reset(ctx, account.UID, account.Period)
				if total > 0 {
					_, _ = counter.Add(ctx, account.UID, account.Period, total)
				}
			}
		}
	}
	return nil
}

// RunMonthlyClose 账单结算：套餐月费 + 超额用量入账，扣款成功后重置账期。
// 扣款失败不阻断账期切换，但账户转欠费停用并停上游 Key。
func (s *Service) RunMonthlyClose(ctx context.Context) error {
	now := s.now()
	current := forPeriod(now)
	var accounts []Account
	if err := s.db.WithContext(ctx).Table(accountTable).
		Where("status IN (?,?) AND period <> '' AND period < ?", AccountActive, AccountArrears, current).
		Find(&accounts).Error; err != nil {
		return err
	}
	for _, account := range accounts {
		if err := s.closePeriod(ctx, account, current, now); err != nil {
			return err
		}
	}
	// 未结算完成的账单持续重试（含人工重试点）。
	var bills []Bill
	if err := s.db.WithContext(ctx).Table(billTable).Where("status IN (?,?) AND period < ?", BillPending, BillFailed, current).
		Limit(200).Find(&bills).Error; err != nil {
		return err
	}
	for _, bill := range bills {
		_ = s.chargeBill(ctx, bill)
	}
	s.resumeArrearsAccounts(ctx)
	return nil
}

// resumeArrearsAccounts 欠费账户在旧账单全部结清后自动恢复服务与上游 Key。
func (s *Service) resumeArrearsAccounts(ctx context.Context) {
	var accounts []Account
	if err := s.db.WithContext(ctx).Table(accountTable).Where("status=?", AccountArrears).Find(&accounts).Error; err != nil {
		return
	}
	for _, account := range accounts {
		var pending int64
		if err := s.db.WithContext(ctx).Table(billTable).
			Where("uid=? AND status IN (?,?)", account.UID, BillPending, BillFailed).Count(&pending).Error; err != nil {
			continue
		}
		if pending > 0 {
			continue
		}
		if err := s.db.WithContext(ctx).Table(accountTable).Where("uid=?", account.UID).
			Update("status", AccountActive).Error; err != nil {
			continue
		}
		_ = s.syncAccountKeys(ctx, account.UID, true)
		_ = s.notify(ctx, "ai_arrears_resumed", account.UID, itoa64(account.ID), map[string]string{"period": account.Period})
	}
}

func (s *Service) closePeriod(ctx context.Context, account Account, current string, now time.Time) error {
	plan, err := s.planByID(ctx, account.PlanID, true)
	if err != nil {
		plan = Plan{}
	}
	settings, err := s.LoadSettings(ctx)
	if err != nil {
		return err
	}
	period := account.Period
	failed, err := s.settlePeriodBills(ctx, account, plan, settings, period)
	if err != nil {
		return err
	}
	status := AccountActive
	if failed {
		status = AccountArrears
	}
	if err := s.db.WithContext(ctx).Table(accountTable).Where("uid=?", account.UID).Updates(map[string]any{
		"period": current, "quota_used": 0, "overage_tokens": 0, "reset_at": nextResetAt(now), "status": status,
	}).Error; err != nil {
		return err
	}
	if counter, ok := s.quota.(*RedisQuotaCounter); ok {
		_ = counter.Reset(ctx, account.UID, period)
	}
	if failed {
		_ = s.syncAccountKeys(ctx, account.UID, false)
		_ = s.notify(ctx, "ai_arrears_suspended", account.UID, itoa64(account.ID), map[string]string{"period": period})
	}
	return nil
}

// settlePeriodBills 生成并扣款当月套餐费与超额账单；返回是否有扣款失败。
func (s *Service) settlePeriodBills(ctx context.Context, account Account, plan Plan, settings Settings,
	period string) (bool, error) {
	failed := false
	if plan.Price > 0 {
		bill, err := s.createBill(ctx, account.UID, period, BillTypePlan, 0, plan.Price)
		if err != nil {
			return false, err
		}
		if bill != nil {
			if err := s.chargeBill(ctx, *bill); err != nil {
				failed = true
			}
		}
	}
	overage := account.OverageTokens
	if account.QuotaMonth > 0 && account.QuotaUsed > account.QuotaMonth {
		overage = account.QuotaUsed - account.QuotaMonth
	}
	if overage > 0 && settings.OverageEnabled {
		amount := Yuan(roundDiv(int64(per1kCost(overage, plan.OverPricePer1K)), 10_000))
		bill, err := s.createBill(ctx, account.UID, period, BillTypeOver, overage, amount)
		if err != nil {
			return false, err
		}
		if bill != nil {
			if err := s.chargeBill(ctx, *bill); err != nil {
				failed = true
			}
		}
	}
	return failed, nil
}

// createBill 幂等建账单；已存在时返回既有行，已扣款则返回 nil。
func (s *Service) createBill(ctx context.Context, uid int64, period, billType string, tokens int64, amount Yuan) (*Bill, error) {
	var existing Bill
	err := s.db.WithContext(ctx).Table(billTable).Where("uid=? AND period=? AND bill_type=?", uid, period, billType).Take(&existing).Error
	if err == nil {
		if existing.Status == BillCharged {
			return nil, nil
		}
		return &existing, nil
	}
	if err != gorm.ErrRecordNotFound {
		return nil, err
	}
	if amount < 0 {
		return nil, invalidParam("账单金额不能为负")
	}
	bill := Bill{ID: snowflake.GenID(), UID: uid, Period: period, BillType: billType, Tokens: tokens,
		Amount: amount, Status: BillPending, CreatedAt: s.now(), UpdatedAt: s.now()}
	if err := s.db.WithContext(ctx).Table(billTable).Create(map[string]any{
		"id": bill.ID, "uid": bill.UID, "period": bill.Period, "bill_type": bill.BillType,
		"tokens": bill.Tokens, "amount": bill.Amount, "status": bill.Status, "notes": "",
	}).Error; err != nil {
		if isDuplicateKey(err) {
			return nil, nil
		}
		return nil, err
	}
	return &bill, nil
}

// chargeBill 调注入的扣款通道；未注入时保持 pending 并说明原因，不伪装成功。
func (s *Service) chargeBill(ctx context.Context, bill Bill) error {
	if s.billing == nil {
		return s.db.WithContext(ctx).Table(billTable).Where("id=?", bill.ID).
			Updates(map[string]any{"status": BillPending, "notes": "扣款通道未接入，仅记账"}).Error
	}
	requestID := "ai:" + itoa64(bill.UID) + ":" + bill.Period + ":" + bill.BillType
	result, err := s.billing.Charge(ctx, ChargeRequest{
		UID: bill.UID, BillID: bill.ID, Period: bill.Period, BillType: bill.BillType,
		Tokens: bill.Tokens, Amount: bill.Amount, RequestID: requestID,
		Notes: "AI 服务" + map[string]string{BillTypePlan: "套餐月费", BillTypeOver: "超额用量"}[bill.BillType],
	})
	if err != nil {
		_ = s.db.WithContext(ctx).Table(billTable).Where("id=?", bill.ID).
			Updates(map[string]any{"status": BillFailed, "notes": truncate(err.Error(), 240)}).Error
		return wrapError(502, ErrBillingFailed, "账单扣款失败", err)
	}
	status := BillPending
	if result.Charged {
		status = BillCharged
	}
	return s.db.WithContext(ctx).Table(billTable).Where("id=?", bill.ID).Updates(map[string]any{
		"status": status, "charge_ref": truncate(result.Reference, 64),
	}).Error
}

// syncAccountKeys 批量启停该账户下的上游 Key；失败只记录，不影响状态流转。
func (s *Service) syncAccountKeys(ctx context.Context, uid int64, enabled bool) error {
	var keys []Key
	if err := s.db.WithContext(ctx).Table(keyTable).Where("uid=? AND deleted=0", uid).Find(&keys).Error; err != nil {
		return err
	}
	if len(keys) == 0 {
		return nil
	}
	provider, _, err := s.providerFor(ctx)
	if err != nil {
		return err
	}
	flag := enabled
	for _, key := range keys {
		if key.UpstreamKeyID == "" {
			continue
		}
		if err := provider.UpdateKey(ctx, key.UpstreamKeyID, KeySpec{
			Name: upstreamKeyName(uid, key.KeyHash), ExpiresAt: key.ExpiresAt,
			IPAllowlist: decodeAllowlist(key.IPAllowlist), Enabled: &flag,
		}); err != nil {
			return mapProviderError(err, "上游 Key 状态同步失败")
		}
	}
	return nil
}

// RunLogCleanup 删除超期明细，保留日汇总与账单。
func (s *Service) RunLogCleanup(ctx context.Context) error {
	settings, err := s.LoadSettings(ctx)
	if err != nil {
		return err
	}
	days := settings.LogRetentionDays
	if days < 7 {
		days = 90
	}
	cutoff := s.now().AddDate(0, 0, -days)
	for i := 0; i < 50; i++ {
		result := s.db.WithContext(ctx).Exec("DELETE FROM "+usageTable+" WHERE created_at < ? LIMIT 5000", cutoff)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected < 5000 {
			break
		}
	}
	return nil
}
