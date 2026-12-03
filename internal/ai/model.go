package ai

import (
	"encoding/json"
	"time"
)

// 所有表位于主库 system，统一 ai_ 前缀；删除模块时只删这些表。
const (
	settingsTable   = "system.ai_settings"
	planTable       = "system.ai_plan"
	accountTable    = "system.ai_account"
	keyTable        = "system.ai_key"
	usageTable      = "system.ai_usage_log"
	usageDailyTable = "system.ai_usage_daily"
	quotaSyncTable  = "system.ai_quota_sync"
	billTable       = "system.ai_bills"
	reconcileTable  = "system.ai_reconcile_records"
	auditTable      = "system.ai_admin_audits"
)

// 账户状态
const (
	AccountClosed      = 0 // 未开通
	AccountActive      = 1 // 正常
	AccountArrears     = 2 // 欠费停用
	AccountSuspended   = 3 // 手动停用
	accountStatusOpen  = AccountActive
	accountPeriodMonth = "MONTH"
)

// Key 状态
const (
	KeyEnabled  = 1
	KeyDisabled = 0
)

// 用量来源：上游回传 / 本地估算 / 无
const (
	UsageFromUpstream  = "upstream"
	UsageFromEstimated = "estimated"
	UsageFromNone      = "none"
)

// 账单状态
const (
	BillPending  = "pending"
	BillCharged  = "charged"
	BillFailed   = "failed"
	BillWaived   = "waived"
	BillTypePlan = "plan"
	BillTypeOver = "overage"
)

// Settings 是 ai_settings 的唯一一行（id=1）；AK/SK 加密存储，接口只回掩码。
type Settings struct {
	ID                  int64           `json:"-" gorm:"column:id"`
	Enabled             bool            `json:"enabled"`
	UpstreamBaseURL     string          `json:"upstreamBaseUrl" gorm:"column:upstream_base_url"`
	AKEncrypted         string          `json:"-" gorm:"column:ak_encrypted"`
	SKEncrypted         string          `json:"-" gorm:"column:sk_encrypted"`
	InferBaseURL        string          `json:"inferBaseUrl" gorm:"column:infer_base_url"`
	InferPath           string          `json:"inferPath" gorm:"column:infer_path"`
	EmbeddingsPath      string          `json:"embeddingsPath" gorm:"column:embeddings_path"`
	ModelsPath          string          `json:"modelsPath" gorm:"column:models_path"`
	InferAuthHeader     string          `json:"inferAuthHeader" gorm:"column:infer_auth_header"`
	InferAuthPrefix     string          `json:"inferAuthPrefix" gorm:"column:infer_auth_prefix"`
	UpstreamQPS         int             `json:"upstreamQps" gorm:"column:upstream_qps"`
	RequestTimeoutMS    int             `json:"requestTimeoutMs" gorm:"column:request_timeout_ms"`
	StreamIdleTimeoutMS int             `json:"streamIdleTimeoutMs" gorm:"column:stream_idle_timeout_ms"`
	Markup              string          `json:"markup" gorm:"column:markup"`
	OverageEnabled      bool            `json:"overageEnabled" gorm:"column:overage_enabled"`
	ModelMap            json.RawMessage `json:"modelMap" gorm:"column:model_map"`
	NotifyChannels      json.RawMessage `json:"notifyChannels" gorm:"column:notify_channels"`
	LogRetentionDays    int             `json:"logRetentionDays" gorm:"column:log_retention_days"`
	AKMasked            string          `json:"akMasked" gorm:"-"`
	HasCredentials      bool            `json:"hasCredentials" gorm:"-"`
	InferConfigured     bool            `json:"inferConfigured" gorm:"-"`
	UpdatedAt           time.Time       `json:"updatedAt" gorm:"column:updated_at"`
	CreatedAt           time.Time       `json:"createdAt" gorm:"column:created_at"`
}

// Plan 套餐：月度 token 额度 + 超出单价。
type Plan struct {
	ID             int64           `json:"id,string"`
	Name           string          `json:"name"`
	MonthlyTokens  int64           `json:"monthlyTokens"`
	Price          Yuan            `json:"price"`
	OverPricePer1K MicroYuan       `json:"overPricePer1k" gorm:"column:over_price_per_1k"`
	ModelScope     json.RawMessage `json:"modelScope"`
	Status         bool            `json:"status"`
	Sort           int             `json:"sort"`
	CreatedAt      time.Time       `json:"createdAt"`
	UpdatedAt      time.Time       `json:"updatedAt"`
}

// Account 一个客户一条；quota_month=0 表示不限量（仍按量计价）。
type Account struct {
	ID            int64     `json:"id,string"`
	UID           int64     `json:"uid,string"`
	Status        int       `json:"status"`
	PlanID        int64     `json:"planId,string"`
	QuotaMonth    int64     `json:"quotaMonth"`
	QuotaUsed     int64     `json:"quotaUsed"`
	Period        string    `json:"period"`
	ResetAt       time.Time `json:"resetAt"`
	OverageTokens int64     `json:"overageTokens"`
	UpstreamLLMID string    `json:"upstreamLlmId"`
	Note          string    `json:"note"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

func (a Account) Active() bool { return a.Status == AccountActive }

func (a Account) Remaining() int64 {
	if a.QuotaMonth <= 0 {
		return -1 // 不限量
	}
	if a.QuotaUsed >= a.QuotaMonth {
		return 0
	}
	return a.QuotaMonth - a.QuotaUsed
}

// Key 客户 Key：明文只在创建时返回一次，库里只留 SHA-256 与上游凭证密文。
type Key struct {
	ID              int64           `json:"id,string"`
	UID             int64           `json:"uid,string"`
	Name            string          `json:"name"`
	KeyPrefix       string          `json:"keyPrefix"`
	KeyHash         string          `json:"-" gorm:"column:key_hash"`
	UpstreamKeyID   string          `json:"upstreamKeyId"`
	UpstreamQuotaID string          `json:"upstreamQuotaId"`
	UpstreamKeyEnc  string          `json:"-" gorm:"column:upstream_key_encrypted"`
	ExpiresAt       *time.Time      `json:"expiresAt"`
	IPAllowlist     json.RawMessage `json:"ipAllowlist"`
	Status          int             `json:"status"`
	LastUsedAt      *time.Time      `json:"lastUsedAt"`
	Deleted         bool            `json:"-"`
	CreatedAt       time.Time       `json:"createdAt"`
	UpdatedAt       time.Time       `json:"updatedAt"`
}

// UsageLog 单次调用明细。request_id 是幂等键，重放命中唯一索引即跳过计费。
type UsageLog struct {
	ID               int64     `json:"id,string"`
	UID              int64     `json:"uid,string"`
	KeyID            int64     `json:"keyId,string"`
	RequestID        string    `json:"requestId"`
	Model            string    `json:"model"`
	UpstreamModel    string    `json:"upstreamModel"`
	PromptTokens     int64     `json:"promptTokens"`
	CompletionTokens int64     `json:"completionTokens"`
	TotalTokens      int64     `json:"totalTokens"`
	StatusCode       int       `json:"statusCode"`
	LatencyMS        int       `json:"latencyMs"`
	DurationMS       int       `json:"durationMs"`
	UsageSource      string    `json:"usageSource"`
	Stream           bool      `json:"stream"`
	Cost             MicroYuan `json:"cost"`
	Billed           MicroYuan `json:"billed"`
	CreatedAt        time.Time `json:"createdAt"`
}

// UsageDaily 小时聚合后的日汇总，供曲线与账单使用。
type UsageDaily struct {
	ID               int64     `json:"id,string"`
	UID              int64     `json:"uid,string"`
	Day              string    `json:"day"`
	Requests         int64     `json:"requests"`
	PromptTokens     int64     `json:"promptTokens"`
	CompletionTokens int64     `json:"completionTokens"`
	TotalTokens      int64     `json:"totalTokens"`
	Cost             MicroYuan `json:"cost"`
	Billed           MicroYuan `json:"billed"`
}

// QuotaSync 额度同步队列：上游失败可重试，保证最终一致。
type QuotaSync struct {
	ID          int64           `json:"id,string"`
	UID         int64           `json:"uid,string"`
	KeyID       int64           `json:"keyId,string"`
	TargetType  string          `json:"targetType"`
	TargetID    string          `json:"targetId"`
	Action      string          `json:"action"`
	Rules       json.RawMessage `json:"rules"`
	Status      string          `json:"status"`
	Retry       int             `json:"retry"`
	LastError   string          `json:"lastError"`
	NextRetryAt *time.Time      `json:"nextRetryAt"`
	CreatedAt   time.Time       `json:"createdAt"`
	UpdatedAt   time.Time       `json:"updatedAt"`
}

// Bill 月度账单：plan=套餐月费，overage=超额用量。
type Bill struct {
	ID        int64     `json:"id,string"`
	UID       int64     `json:"uid,string"`
	Period    string    `json:"period"`
	BillType  string    `json:"billType"`
	Tokens    int64     `json:"tokens"`
	Amount    Yuan      `json:"amount"`
	Status    string    `json:"status"`
	ChargeRef string    `json:"chargeRef"`
	Notes     string    `json:"notes"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// ReconcileRecord 每日对账结果：上游有本地无＝告警；本地有上游无＝标记异常。
type ReconcileRecord struct {
	ID            int64           `json:"id,string"`
	RunAt         time.Time       `json:"runAt"`
	UpstreamTotal int             `json:"upstreamTotal"`
	LocalTotal    int             `json:"localTotal"`
	UpstreamOnly  json.RawMessage `json:"upstreamOnly"`
	LocalOnly     json.RawMessage `json:"localOnly"`
	Status        string          `json:"status"`
}

// AdminAudit 管理端操作审计：真实 admin_id、动作、载荷与来源 IP。
type AdminAudit struct {
	ID         int64           `json:"id,string"`
	AdminID    int64           `json:"adminId,string"`
	Action     string          `json:"action"`
	Target     string          `json:"target"`
	Payload    json.RawMessage `json:"payload"`
	OperatorIP string          `json:"operatorIp"`
	CreatedAt  time.Time       `json:"createdAt"`
}

// ModelOption 上游模型（对客户只暴露包装后的名字）。
type ModelOption struct {
	ModelID     string `json:"modelId"`
	Name        string `json:"name"`
	Application string `json:"application"`
	Trial       bool   `json:"trial"`
}

// Overview 客户控制台概览。
type Overview struct {
	PlanName      string       `json:"planName"`
	Status        int          `json:"status"`
	QuotaMonth    int64        `json:"quotaMonth"`
	QuotaUsed     int64        `json:"quotaUsed"`
	Remaining     int64        `json:"remaining"`
	Period        string       `json:"period"`
	ResetAt       time.Time    `json:"resetAt"`
	OverageTokens int64        `json:"overageTokens"`
	TodayTokens   int64        `json:"todayTokens"`
	MonthTokens   int64        `json:"monthTokens"`
	MonthCost     MicroYuan    `json:"monthCost"`
	Keys          int          `json:"keys"`
	Trend         []TrendPoint `json:"trend"`
}

type TrendPoint struct {
	Day      string `json:"day"`
	Tokens   int64  `json:"tokens"`
	Requests int64  `json:"requests"`
}

// KeyCreateResult 创建 Key 的结果：plaintext 只在此刻出现一次。
type KeyCreateResult struct {
	Key         Key    `json:"key"`
	Plaintext   string `json:"plaintext"`
	UpstreamKey string `json:"-"`
}
