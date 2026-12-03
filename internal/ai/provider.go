package ai

import (
	"context"
	"encoding/json"
	"time"
)

// Provider 是与上游耦合的唯一一层：域名、路径、字段名、错误码映射都只出现在
// provider_*.go 里。业务层只认 KeySpec / QuotaSpec / ModelOption。
type Provider interface {
	Models(ctx context.Context) ([]ModelOption, error)

	CreateKey(ctx context.Context, spec KeySpec) (string, error)
	GetKey(ctx context.Context, keyID string) (UpstreamKey, error)
	ListKeys(ctx context.Context, page, pageSize int) ([]UpstreamKey, int, error)
	UpdateKey(ctx context.Context, keyID string, spec KeySpec) error
	DeleteKey(ctx context.Context, keyID string) error

	CreateLLM(ctx context.Context, spec LLMSpec) (string, error)
	ListLLMs(ctx context.Context) ([]UpstreamLLM, error)
	DeleteLLM(ctx context.Context, llmID string) error

	CreateQuota(ctx context.Context, spec QuotaSpec) (string, error)
	UpdateQuota(ctx context.Context, quotaID string, rules []QuotaRule) error
	ListQuotas(ctx context.Context, page, pageSize int) ([]UpstreamQuota, int, error)
	DeleteQuota(ctx context.Context, quotaID string) error
}

// KeySpec 创建/更新上游 Key 的入参。ExpiresAt 为 nil 表示不传（更新时可省略）。
type KeySpec struct {
	Name        string
	ExpiresAt   *time.Time
	GroupID     string
	IPAllowlist []string
	Enabled     *bool
	LLMID       string
}

type UpstreamKey struct {
	ID          string
	Name        string
	Key         string
	GroupID     string
	ExpiresAt   string
	Enabled     bool
	IPAllowlist []string
	LLMID       string
}

type LLMSpec struct {
	Name     string
	ModelIDs []string
}

type UpstreamLLM struct {
	ID       string
	Name     string
	ModelIDs []string
}

const (
	QuotaTargetKey      = "KEY"
	QuotaTargetKeyGroup = "KEY_GROUP"

	QuotaPeriodDay   = "DAY"
	QuotaPeriodWeek  = "WEEK"
	QuotaPeriodMonth = "MONTH"

	QuotaMetricTokens   = "TOKEN_COUNT"
	QuotaMetricRequests = "REQUEST_COUNT"
	QuotaMetricCost     = "COST_AT_LIST_PRICE"
)

// QuotaRule 每个周期只能有一条规则。
type QuotaRule struct {
	Period  string `json:"period"`
	Metric  string `json:"metric"`
	Limit   int64  `json:"limit"`
	Enabled bool   `json:"enabled"`
}

type QuotaSpec struct {
	Type     string
	TargetID string
	Rules    []QuotaRule
}

type UpstreamQuota struct {
	ID       string
	Type     string
	TargetID string
	Rules    []QuotaRule
}

// ProviderError 上游错误：只保留可判定的语义，原文只在日志里出现。
type ProviderError struct {
	HTTPStatus int
	Code       string
	Message    string
	Retryable  bool
	cause      error
}

func (e *ProviderError) Error() string {
	if e == nil {
		return ""
	}
	if e.cause != nil {
		return e.Code + " (" + e.Message + "): " + e.cause.Error()
	}
	return e.Code + " (" + e.Message + ")"
}

func (e *ProviderError) Unwrap() error { return e.cause }

// upstreamEnvelope 是上游统一响应外壳。
type upstreamEnvelope struct {
	Code    json.RawMessage `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// upstreamCode 兼容 code 为数字或字符串两种返回。
func (e upstreamEnvelope) code() string {
	raw := string(e.Code)
	if raw == "" || raw == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(e.Code, &s) == nil {
		return s
	}
	return raw
}
