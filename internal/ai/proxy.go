package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"ddyidc/internal/shared/logger"
	"ddyidc/internal/shared/snowflake"
	"github.com/zeromicro/go-zero/core/logx"
)

// ProxyRequest 是转发入口解析后的请求事实。
type ProxyRequest struct {
	Key           Key
	Account       Account
	Settings      Settings
	ClientModel   string
	UpstreamModel string
	Stream        bool
	Body          []byte
	RequestID     string
	ClientIP      string
}

// AuthorizeProxy 校验客户 Key、账户状态、IP 白名单与额度，并完成模型名映射。
// 任何一步失败都返回可对外展示的错误，不透传上游内容。
func (s *Service) AuthorizeProxy(ctx context.Context, token, clientIP, requestID string, body []byte) (ProxyRequest, error) {
	settings, err := s.LoadSettings(ctx)
	if err != nil {
		return ProxyRequest{}, err
	}
	if !settings.Enabled {
		return ProxyRequest{}, unavailable(ErrNotConfigured, "AI 服务未启用")
	}
	key, account, err := s.accountFromToken(ctx, token)
	if err != nil {
		return ProxyRequest{}, err
	}
	if !ipAllowed(key.IPAllowlist, clientIP) {
		return ProxyRequest{}, newError(http.StatusForbidden, ErrKeyIPDenied, "来源 IP 不在白名单内")
	}
	var payload struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ProxyRequest{}, newError(http.StatusBadRequest, ErrInvalidParam, "请求体不是合法 JSON")
	}
	if strings.TrimSpace(payload.Model) == "" {
		return ProxyRequest{}, newError(http.StatusBadRequest, ErrInvalidParam, "缺少 model 参数")
	}
	upstreamModel, ok := settings.mapModel(payload.Model)
	if !ok {
		return ProxyRequest{}, newError(http.StatusForbidden, ErrModelDenied, "当前套餐未包含该模型")
	}
	if account.Remaining() == 0 && !settings.OverageEnabled {
		return ProxyRequest{}, newError(http.StatusTooManyRequests, ErrQuotaExceeded, "本月额度已用完，请升级套餐或等待下月重置")
	}
	if requestID == "" {
		requestID = newRequestID()
	}
	return ProxyRequest{Key: key, Account: account, Settings: settings, ClientModel: payload.Model,
		UpstreamModel: upstreamModel, Stream: payload.Stream, Body: body, RequestID: requestID, ClientIP: clientIP}, nil
}

// Settle 记录一次调用的用量、成本与售价，并累加额度计数。
// 幂等：request_id 唯一索引，重放不会重复计费。
func (s *Service) Settle(ctx context.Context, req ProxyRequest, usage Usage, statusCode, latencyMS, durationMS int) (UsageLog, error) {
	now := s.now()
	period := req.Account.Period
	if period == "" {
		period = forPeriod(now)
	}
	if usage.Empty() {
		usage.Source = UsageFromNone
	}
	plan, _ := s.planByID(ctx, req.Account.PlanID, true)
	withinQuota := req.Account.QuotaMonth <= 0 || req.Account.QuotaUsed+usage.TotalTokens <= req.Account.QuotaMonth
	cost, billed := priceUsage(usage, plan, req.Settings.markup(), withinQuota, req.Settings.OverageEnabled)
	entry := UsageLog{
		ID: snowflake.GenID(), UID: req.Key.UID, KeyID: req.Key.ID, RequestID: req.RequestID,
		Model: req.ClientModel, UpstreamModel: req.UpstreamModel,
		PromptTokens: usage.PromptTokens, CompletionTokens: usage.CompletionTokens, TotalTokens: usage.TotalTokens,
		StatusCode: statusCode, LatencyMS: latencyMS, DurationMS: durationMS, UsageSource: usage.Source,
		Stream: req.Stream, Cost: cost, Billed: billed, CreatedAt: now,
	}
	err := s.db.WithContext(ctx).Table(usageTable).Create(map[string]any{
		"id": entry.ID, "uid": entry.UID, "key_id": entry.KeyID, "request_id": entry.RequestID,
		"model": entry.Model, "upstream_model": entry.UpstreamModel,
		"prompt_tokens": entry.PromptTokens, "completion_tokens": entry.CompletionTokens,
		"total_tokens": entry.TotalTokens, "status_code": entry.StatusCode,
		"latency_ms": entry.LatencyMS, "duration_ms": entry.DurationMS,
		"usage_source": entry.UsageSource, "stream": boolToInt(entry.Stream), "cost": cost, "billed": billed,
	}).Error
	if err != nil {
		if !isDuplicateKey(err) {
			return UsageLog{}, err
		}
		// 幂等重放：返回既有记录语义，不再累加额度。
		return entry, nil
	}
	s.applySettlement(ctx, req, usage, entry, period, now)
	return entry, nil
}

// priceUsage 计算成本与售价（均为 MicroYuan）：
//   - 售价：套餐内 0；超出按套餐 over_price_per_1k；未开超额计费时不再产生费用。
//   - 成本：按售价/加价倍率反推（上游正式价格确认后改为按模型单价表）。
func priceUsage(usage Usage, plan Plan, markup decimal4, withinQuota, overageEnabled bool) (MicroYuan, MicroYuan) {
	if usage.TotalTokens <= 0 {
		return 0, 0
	}
	sell := per1kCost(usage.TotalTokens, plan.OverPricePer1K)
	cost := sell
	if markup > 0 && markup != decimal4(10_000) {
		cost = MicroYuan(roundDiv(int64(sell)*10_000, int64(markup)))
	}
	if !overageEnabled {
		return cost, 0
	}
	if withinQuota {
		return cost, 0
	}
	return cost, sell
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func isDuplicateKey(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "duplicate entry") || strings.Contains(text, "1062")
}

func newRequestID() string {
	return "req_" + itoa64(snowflake.GenID())
}

func requestIDFrom(r *http.Request) string {
	if value := strings.TrimSpace(r.Header.Get("X-Request-Id")); value != "" && len(value) <= 64 {
		return value
	}
	return ""
}

func durationMS(start time.Time) int { return int(time.Since(start).Milliseconds()) }

// applySettlement 落额度计数、标记 Key 活跃、超额告警并写业务日志。
func (s *Service) applySettlement(ctx context.Context, req ProxyRequest, usage Usage, entry UsageLog, period string, now time.Time) {
	if usage.TotalTokens > 0 {
		// 计数失败不影响已完成的调用；RunHourlyBilling 会按明细校准。
		_, _ = s.quota.Add(ctx, req.Key.UID, period, usage.TotalTokens)
	}
	_ = s.db.WithContext(ctx).Table(keyTable).Where("id=?", req.Key.ID).Update("last_used_at", now).Error
	if req.Account.QuotaMonth > 0 && req.Account.QuotaUsed+usage.TotalTokens > req.Account.QuotaMonth && req.Settings.OverageEnabled {
		_ = s.notify(ctx, "ai_quota_overage", req.Key.UID, itoa64(req.Account.ID), map[string]string{
			"quota": itoa64(req.Account.QuotaMonth), "used": itoa64(req.Account.QuotaUsed + usage.TotalTokens),
		})
	}
	// 业务节点日志必须带 uid / request_id / upstream_key_id / latency，且不含 Key 明文。
	logger.Info("ai usage settled",
		logx.Field("uid", entry.UID),
		logx.Field("requestId", entry.RequestID),
		logx.Field("upstreamKeyId", req.Key.UpstreamKeyID),
		logx.Field("latency", entry.LatencyMS),
		logx.Field("duration", entry.DurationMS),
		logx.Field("tokens", entry.TotalTokens),
		logx.Field("status", entry.StatusCode),
	)
}
