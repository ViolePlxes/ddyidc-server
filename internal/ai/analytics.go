package ai

import (
	"context"
	"strings"
	"time"
)

// CatalogModel 是模型广场的一行：上游事实 + 本地映射/套餐可见性。
type CatalogModel struct {
	ModelID     string `json:"modelId"`
	Name        string `json:"name"`
	Application string `json:"application"`
	Trial       bool   `json:"trial"`
	PublicName  string `json:"publicName"`
	Mapped      bool   `json:"mapped"`
	Published   bool   `json:"published"`
	InPlan      bool   `json:"inPlan"`
	Context     string `json:"contextWindow,omitempty"`
	MaxOutput   string `json:"maxOutput,omitempty"`
	MetaSource  string `json:"metaSource,omitempty"`
	MetaUpdated string `json:"metaUpdatedAt,omitempty"`
}

// UpstreamModels 读取本地缓存的网宿模型目录（必要时自动同步一次）。
func (s *Service) UpstreamModels(ctx context.Context) ([]CatalogModel, error) {
	stored, err := s.loadStoredCatalog(ctx)
	if err != nil {
		return nil, err
	}
	if len(stored.Models) == 0 {
		if _, _, err := s.SyncModelCatalog(ctx); err != nil {
			return nil, err
		}
		if stored, err = s.loadStoredCatalog(ctx); err != nil {
			return nil, err
		}
	}
	mapping := map[string]string{}
	if settings, err := s.LoadSettings(ctx); err == nil {
		mapping = settings.modelMap()
	}
	reverse := map[string]string{}
	for public, upstream := range mapping {
		reverse[upstream] = public
	}
	published := map[string]bool{}
	for _, modelID := range stored.Published {
		published[modelID] = true
	}
	usePublished := len(published) > 0
	out := make([]CatalogModel, 0, len(stored.Models))
	for _, model := range stored.Models {
		public, mapped := reverse[model.ModelID]
		visible := mapped
		if usePublished {
			visible = published[model.ModelID]
		}
		out = append(out, CatalogModel{
			ModelID: model.ModelID, Name: model.Name, Application: model.Application,
			Trial: model.Trial, PublicName: public, Mapped: mapped, Published: visible,
			Context: model.Context, MaxOutput: model.MaxOutput,
			MetaSource: model.MetaSource, MetaUpdated: model.MetaUpdated,
		})
	}
	return out, nil
}

// Catalog 是客户侧模型广场：只返回套餐范围且已映射的模型。
func (s *Service) Catalog(ctx context.Context, uid int64) ([]CatalogModel, error) {
	account, err := s.accountByUID(ctx, uid)
	var plan Plan
	hasPlan := false
	if err != nil {
		// 未开通的客户也能浏览模型广场：返回运营方已映射的模型，
		// 但不标记套餐可用，调用时仍由账户校验拦截。
		if apiErr := AsAPIError(err); apiErr.Code != ErrAccountInactive {
			return nil, err
		}
		account = Account{}
	} else {
		plan, _ = s.planByID(ctx, account.PlanID, true)
		hasPlan = true
	}
	settings, err := s.LoadSettings(ctx)
	if err != nil {
		return nil, err
	}
	upstream, err := s.UpstreamModels(ctx)
	if err != nil {
		return nil, err
	}
	scope := map[string]bool{}
	if hasPlan {
		for _, model := range planModelIDs(plan.ModelScope) {
			scope[model] = true
		}
	}
	accountOpen := hasPlan
	out := make([]CatalogModel, 0, len(upstream))
	for _, model := range upstream {
		if !model.Published {
			continue
		}
		// 模型广场以展示为主：未映射的模型也展示，只标记为不可调用。
		model.InPlan = accountOpen && model.Mapped && (len(scope) == 0 || scope[model.ModelID])
		if model.PublicName == "" {
			model.PublicName = settings.publicModelName(model.ModelID)
		}
		out = append(out, model)
	}
	return out, nil
}

// AdminOverview 是管理端数据看板：账户/Key/当日与当月用量/当月账单。
func (s *Service) AdminOverview(ctx context.Context) (map[string]any, error) {
	now := s.now()
	startOfDay := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	startOfMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())

	var accounts, active, keys int64
	if err := s.db.WithContext(ctx).Table(accountTable).Count(&accounts).Error; err != nil {
		return nil, err
	}
	if err := s.db.WithContext(ctx).Table(accountTable).Where("status=?", AccountActive).Count(&active).Error; err != nil {
		return nil, err
	}
	if err := s.db.WithContext(ctx).Table(keyTable).Where("deleted=0").Count(&keys).Error; err != nil {
		return nil, err
	}
	type totals struct {
		Requests int64
		Tokens   int64
		Billed   MicroYuan
		Cost     MicroYuan
	}
	read := func(since time.Time) (totals, error) {
		var row totals
		err := s.db.WithContext(ctx).Table(usageTable).
			Select("COUNT(*) AS requests, COALESCE(SUM(total_tokens),0) AS tokens, COALESCE(SUM(billed),0) AS billed, COALESCE(SUM(cost),0) AS cost").
			Where("created_at >= ?", since).Scan(&row).Error
		return row, err
	}
	today, err := read(startOfDay)
	if err != nil {
		return nil, err
	}
	month, err := read(startOfMonth)
	if err != nil {
		return nil, err
	}
	var pendingBills int64
	if err := s.db.WithContext(ctx).Table(billTable).Where("status IN (?,?)", BillPending, BillFailed).Count(&pendingBills).Error; err != nil {
		return nil, err
	}
	return map[string]any{
		"accounts": accounts, "activeAccounts": active, "keys": keys,
		"todayRequests": today.Requests, "todayTokens": today.Tokens,
		"monthRequests": month.Requests, "monthTokens": month.Tokens,
		"monthBilled": month.Billed, "monthCost": month.Cost,
		"pendingBills": pendingBills, "period": forPeriod(now),
	}, nil
}

// AdminLogQuery 是请求日志筛选条件。
type AdminLogQuery struct {
	UID      int64
	Model    string
	Status   int
	Page     int
	PageSize int
}

// AdminLogs 跨客户查询请求日志。
func (s *Service) AdminLogs(ctx context.Context, query AdminLogQuery) (map[string]any, error) {
	if query.Page <= 0 {
		query.Page = 1
	}
	if query.PageSize <= 0 || query.PageSize > 100 {
		query.PageSize = 20
	}
	db := s.db.WithContext(ctx).Table(usageTable)
	if query.UID > 0 {
		db = db.Where("uid=?", query.UID)
	}
	if strings.TrimSpace(query.Model) != "" {
		db = db.Where("model=?", strings.TrimSpace(query.Model))
	}
	if query.Status > 0 {
		db = db.Where("status_code=?", query.Status)
	}
	var total int64
	if err := db.Count(&total).Error; err != nil {
		return nil, err
	}
	var rows []UsageLog
	if err := db.Order("created_at DESC").Offset((query.Page - 1) * query.PageSize).Limit(query.PageSize).Find(&rows).Error; err != nil {
		return nil, err
	}
	if rows == nil {
		rows = []UsageLog{}
	}
	return map[string]any{"list": rows, "total": total, "page": query.Page, "pageSize": query.PageSize}, nil
}

// AdminUsage 是管理端按日的用量曲线；uid=0 表示全站。
func (s *Service) AdminUsage(ctx context.Context, uid int64, from, to string) (map[string]any, error) {
	query := UsageQuery{From: from, To: to}
	resolvedFrom, resolvedTo, err := usageWindow(s.now(), query)
	if err != nil {
		return nil, err
	}
	db := s.db.WithContext(ctx).Table(usageTable)
	where := "created_at >= ? AND created_at <= ?"
	args := []any{resolvedFrom, resolvedTo}
	if uid > 0 {
		where += " AND uid = ?"
		args = append(args, uid)
	}
	var rows []struct {
		Day      time.Time
		Requests int64
		Tokens   int64
		Billed   MicroYuan
	}
	if err := db.Select("DATE(created_at) AS day, COUNT(*) AS requests, COALESCE(SUM(total_tokens),0) AS tokens, COALESCE(SUM(billed),0) AS billed").
		Where(where, args...).Group("DATE(created_at)").Order("day").Scan(&rows).Error; err != nil {
		return nil, err
	}
	trend := make([]map[string]any, 0, len(rows))
	var tokens, requests int64
	var billed MicroYuan
	for _, row := range rows {
		trend = append(trend, map[string]any{"day": row.Day.Format("2006-01-02"), "requests": row.Requests, "tokens": row.Tokens, "billed": row.Billed})
		tokens += row.Tokens
		requests += row.Requests
		billed += row.Billed
	}
	return map[string]any{
		"from": resolvedFrom.Format("2006-01-02"), "to": resolvedTo.Format("2006-01-02"),
		"trend": trend, "totalTokens": tokens, "totalRequests": requests, "totalBilled": billed,
	}, nil
}

// AdminKeysByUID 是管理端令牌管理列表（不含明文与上游凭证）。
func (s *Service) AdminKeysByUID(ctx context.Context, uid int64) ([]Key, error) {
	return s.AdminKeys(ctx, uid)
}

// AdminCreateKey 由管理端代客户创建令牌。
func (s *Service) AdminCreateKey(ctx context.Context, adminID int64, operatorIP string, uid int64, in CreateKeyInput) (KeyCreateResult, error) {
	result, err := s.CreateKey(ctx, uid, in)
	if err != nil {
		return KeyCreateResult{}, err
	}
	_ = s.audit(ctx, adminID, "key_create", itoa64(uid), map[string]any{"name": in.Name, "keyId": result.Key.ID}, operatorIP)
	return result, nil
}

// AdminUpdateKey 由管理端改令牌（名称/白名单/启停/过期）。
func (s *Service) AdminUpdateKey(ctx context.Context, adminID int64, operatorIP string, uid, keyID int64, in UpdateKeyInput) (Key, error) {
	key, err := s.UpdateKey(ctx, uid, keyID, in)
	if err != nil {
		return Key{}, err
	}
	_ = s.audit(ctx, adminID, "key_update", itoa64(keyID), map[string]any{"uid": uid, "status": in.Status}, operatorIP)
	return key, nil
}

// AdminDeleteKey 由管理端删令牌（上游同步删除 + 本地软删）。
func (s *Service) AdminDeleteKey(ctx context.Context, adminID int64, operatorIP string, uid, keyID int64) error {
	if err := s.DeleteKey(ctx, uid, keyID); err != nil {
		return err
	}
	_ = s.audit(ctx, adminID, "key_delete", itoa64(keyID), map[string]any{"uid": uid}, operatorIP)
	return nil
}

// ModelConfig 是管理端「模型配置」页所需的只读事实。
func (s *Service) ModelConfig(ctx context.Context) (map[string]any, error) {
	settings, err := s.LoadSettings(ctx)
	if err != nil {
		return nil, err
	}
	plans, err := s.Plans(ctx, true)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"inferBaseUrl":    settings.InferBaseURL,
		"inferPath":       settings.InferPath,
		"inferAuthHeader": settings.InferAuthHeader,
		"inferAuthPrefix": settings.InferAuthPrefix,
		"models":          settings.modelMap(),
		"plans":           plans,
		"hasCredentials":  settings.HasCredentials,
	}, nil
}
