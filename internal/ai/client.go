package ai

import (
	"context"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
)

// ClientOverview 客户控制台概览：套餐、额度、本月用量与近 30 天趋势。
func (s *Service) ClientOverview(ctx context.Context, uid int64) (Overview, error) {
	account, err := s.accountByUID(ctx, uid)
	if err != nil {
		return Overview{}, err
	}
	overview := Overview{
		Status: account.Status, QuotaMonth: account.QuotaMonth, QuotaUsed: account.QuotaUsed,
		Remaining: account.Remaining(), Period: account.Period, ResetAt: account.ResetAt,
		OverageTokens: account.OverageTokens,
	}
	if plan, err := s.planByID(ctx, account.PlanID, true); err == nil {
		overview.PlanName = plan.Name
	}
	var keyCount int64
	_ = s.db.WithContext(ctx).Table(keyTable).Where("uid=? AND deleted=0", uid).Count(&keyCount).Error
	overview.Keys = int(keyCount)

	today := s.now().Format("2006-01-02")
	since := s.now().AddDate(0, 0, -29).Format("2006-01-02")
	var rows []struct {
		Day      time.Time
		Tokens   int64
		Requests int64
		Cost     MicroYuan
	}
	if err := s.db.WithContext(ctx).Table(usageDailyTable).
		Select("day, total_tokens AS tokens, requests, cost").
		Where("uid=? AND day>=?", uid, since).Order("day").Scan(&rows).Error; err != nil {
		return Overview{}, err
	}
	for _, row := range rows {
		day := row.Day.Format("2006-01-02")
		overview.Trend = append(overview.Trend, TrendPoint{Day: day, Tokens: row.Tokens, Requests: row.Requests})
		overview.MonthTokens += row.Tokens
		overview.MonthCost += row.Cost
		if day == today {
			overview.TodayTokens = row.Tokens
		}
	}
	if overview.Trend == nil {
		overview.Trend = []TrendPoint{}
	}
	return overview, nil
}

// ClientKeys 客户 Key 列表（只含前缀，不含明文与上游凭证）。
func (s *Service) ClientKeys(ctx context.Context, uid int64) ([]Key, error) {
	var keys []Key
	if err := s.db.WithContext(ctx).Table(keyTable).Where("uid=? AND deleted=0", uid).Order("created_at DESC").Find(&keys).Error; err != nil {
		return nil, err
	}
	if keys == nil {
		keys = []Key{}
	}
	return keys, nil
}

// UsageQuery 用量查询条件。
type UsageQuery struct {
	From  string
	To    string
	KeyID int64
}

// ClientUsage 按天返回用量曲线与账期汇总。
func (s *Service) ClientUsage(ctx context.Context, uid int64, query UsageQuery) (map[string]any, error) {
	from, to, err := usageWindow(s.now(), query)
	if err != nil {
		return nil, err
	}
	where := "uid=? AND created_at>=? AND created_at<=?"
	args := []any{uid, from, to}
	if query.KeyID > 0 {
		where += " AND key_id=?"
		args = append(args, query.KeyID)
	}
	var rows []struct {
		Day      time.Time
		Requests int64
		Tokens   int64
		Billed   MicroYuan
	}
	if err := s.db.WithContext(ctx).Table(usageTable).
		Select("DATE(created_at) AS day, COUNT(*) AS requests, COALESCE(SUM(total_tokens),0) AS tokens, COALESCE(SUM(billed),0) AS billed").
		Where(where, args...).Group("DATE(created_at)").Order("day").Scan(&rows).Error; err != nil {
		return nil, err
	}
	points := make([]TrendPoint, 0, len(rows))
	var totalTokens, totalRequests int64
	var totalBilled MicroYuan
	for _, row := range rows {
		points = append(points, TrendPoint{Day: row.Day.Format("2006-01-02"), Tokens: row.Tokens, Requests: row.Requests})
		totalTokens += row.Tokens
		totalRequests += row.Requests
		totalBilled += row.Billed
	}
	return map[string]any{
		"from": from.Format("2006-01-02"), "to": to.Format("2006-01-02"),
		"trend": points, "totalTokens": totalTokens, "totalRequests": totalRequests, "totalBilled": totalBilled,
	}, nil
}

// ClientLogs 调用明细分页。
func (s *Service) ClientLogs(ctx context.Context, uid int64, keyID int64, page, pageSize int) (map[string]any, error) {
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 20
	}
	query := s.db.WithContext(ctx).Table(usageTable).Where("uid=?", uid)
	if keyID > 0 {
		query = query.Where("key_id=?", keyID)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, err
	}
	var logs []UsageLog
	if err := query.Order("created_at DESC").Offset((page - 1) * pageSize).Limit(pageSize).Find(&logs).Error; err != nil {
		return nil, err
	}
	if logs == nil {
		logs = []UsageLog{}
	}
	return map[string]any{"list": logs, "total": total, "page": page, "pageSize": pageSize}, nil
}

// ClientBills 客户账单列表。
func (s *Service) ClientBills(ctx context.Context, uid int64) ([]Bill, error) {
	var bills []Bill
	if err := s.db.WithContext(ctx).Table(billTable).Where("uid=?", uid).
		Order("period DESC, created_at DESC").Limit(24).Find(&bills).Error; err != nil {
		return nil, err
	}
	if bills == nil {
		bills = []Bill{}
	}
	return bills, nil
}

// ClientModels 返回包装后的模型名：只暴露客户视角的名字，不泄露上游 modelId。
func (s *Service) ClientModels(ctx context.Context, uid int64) ([]string, error) {
	account, err := s.accountByUID(ctx, uid)
	if err != nil {
		return nil, err
	}
	settings, err := s.LoadSettings(ctx)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(settings.modelMap()))
	if plan, err := s.planByID(ctx, account.PlanID, true); err == nil {
		for _, modelID := range planModelIDs(plan.ModelScope) {
			names = append(names, settings.publicModelName(modelID))
		}
	}
	if len(names) == 0 {
		for public := range settings.modelMap() {
			names = append(names, public)
		}
	}
	sort.Strings(names)
	return names, nil
}

// BillOf 读取单张账单（供客户接口返回扣款结果）。
func (s *Service) BillOf(ctx context.Context, uid, billID int64) (Bill, error) {
	var bill Bill
	err := s.db.WithContext(ctx).Table(billTable).Where("id=? AND uid=?", billID, uid).Take(&bill).Error
	if err == gorm.ErrRecordNotFound {
		return Bill{}, notFound("账单不存在")
	}
	return bill, err
}

// usageWindow 解析查询区间：默认近 30 天，含结束日全天。
func usageWindow(now time.Time, query UsageQuery) (time.Time, time.Time, error) {
	from := now.AddDate(0, 0, -29)
	to := now
	if strings.TrimSpace(query.From) != "" {
		parsed, err := ParseDay(query.From)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		from = parsed
	}
	if strings.TrimSpace(query.To) != "" {
		parsed, err := ParseDay(query.To)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		to = parsed.Add(24*time.Hour - time.Second)
	}
	if to.Before(from) {
		return time.Time{}, time.Time{}, invalidParam("结束日期不能早于开始日期")
	}
	return from, to, nil
}
