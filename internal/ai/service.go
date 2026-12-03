package ai

import (
	"context"
	_ "embed"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"ddyidc/internal/shared/distsync"
	schemamode "ddyidc/internal/shared/schema"
	"ddyidc/internal/shared/snowflake"
	"gorm.io/gorm"
)

//go:embed schema.sql
var schemaSQL string

// Notifier 由主系统注入（notify.Manager 已满足该接口）；为 nil 时静默跳过。
type Notifier interface {
	NotifyCustomer(ctx context.Context, scene string, customerID int64, businessID string, params map[string]string) error
}

// BillingSink 是余额扣款出口。默认不注入（只记账不扣款），
// 接入时由主系统实现并 WithBillingSink 注入；模块本身不直接写 billing 表。
type BillingSink interface {
	Charge(ctx context.Context, req ChargeRequest) (ChargeResult, error)
}

type ChargeRequest struct {
	UID       int64
	BillID    int64
	Period    string
	BillType  string
	Tokens    int64
	Amount    Yuan
	RequestID string
	Notes     string
}

type ChargeResult struct {
	Reference string
	Charged   bool
}

// BillingSinkFunc 让普通函数直接满足 BillingSink，便于在启动处注入。
type BillingSinkFunc func(ctx context.Context, req ChargeRequest) (ChargeResult, error)

func (f BillingSinkFunc) Charge(ctx context.Context, req ChargeRequest) (ChargeResult, error) {
	return f(ctx, req)
}

type Options struct {
	Key      []byte
	Quota    QuotaCounter
	Notifier Notifier
	Billing  BillingSink
	Relay    *Relay
	Now      func() time.Time
	// Provider 仅用于测试注入；生产走 providerWithSecret。
	Provider func(Settings) (Provider, error)
}

// Service 是 AI 模块入口：与主系统只通过 db、注入接口与路由交互。
type Service struct {
	db       *gorm.DB
	key      []byte
	quota    QuotaCounter
	notifier Notifier
	billing  BillingSink
	relay    *Relay
	now      func() time.Time
	factory  func(Settings) (Provider, error)

	providerMu sync.Mutex
	provider   Provider
	providerID string
}

func NewService(db *gorm.DB, options Options) *Service {
	now := options.Now
	if now == nil {
		now = time.Now
	}
	relay := options.Relay
	if relay == nil {
		relay = NewRelay()
	}
	s := &Service{db: db, key: options.Key, quota: options.Quota, notifier: options.Notifier,
		billing: options.Billing, relay: relay, now: now, factory: options.Provider}
	if s.quota == nil {
		s.quota = NewDBQuotaCounter(db)
	}
	if s.factory == nil {
		s.factory = s.providerWithSecret
	}
	return s
}

// WithBillingSink 启动阶段后注入扣款实现。
func (s *Service) WithBillingSink(sink BillingSink) *Service {
	s.billing = sink
	return s
}

// WithNotifier 启动阶段后注入通知实现。
func (s *Service) WithNotifier(notifier Notifier) *Service {
	s.notifier = notifier
	return s
}

// EnsureSchema 只在离线迁移进程里执行 DDL；运行时依赖内部迁移 076_ai_module.sql。
// 语句逐条执行，不依赖连接的 multiStatements（迁移连接与测试连接配置不同）。
func (s *Service) EnsureSchema(ctx context.Context) error {
	if !schemamode.MigrationsEnabled() {
		return nil
	}
	for _, statement := range splitStatements(schemaSQL) {
		if err := s.db.WithContext(ctx).Exec(statement).Error; err != nil {
			return err
		}
	}
	return nil
}

// splitStatements 按行尾分号拆分 DDL，并丢弃纯注释行。
// 本模块的 schema 不含存储过程/触发器，也没有字符串内的分号，按行拆分是安全的。
func splitStatements(script string) []string {
	var statements []string
	var current []string
	flush := func() {
		if len(current) == 0 {
			return
		}
		statement := strings.TrimSpace(strings.Join(current, "\n"))
		current = current[:0]
		if statement == "" || strings.HasPrefix(statement, "--") {
			return
		}
		statements = append(statements, statement)
	}
	for _, raw := range strings.Split(strings.ReplaceAll(script, "\r\n", "\n"), "\n") {
		line := strings.TrimRight(raw, " \t")
		if strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		current = append(current, line)
		if strings.HasSuffix(strings.TrimSpace(line), ";") {
			flush()
		}
	}
	flush()
	return statements
}

// Enabled 读设置开关；读不到即视为关闭。
func (s *Service) Enabled(ctx context.Context) (bool, error) {
	var enabled bool
	err := s.db.WithContext(ctx).Table(settingsTable).Select("enabled").Where("id=1").Scan(&enabled).Error
	return enabled, err
}

// Readiness 给管理端/客户端的"模块是否可用"提示，不暴露凭据。
func (s *Service) Readiness(ctx context.Context) (map[string]any, error) {
	settings, err := s.LoadSettings(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"enabled":         settings.Enabled,
		"hasCredentials":  settings.HasCredentials,
		"inferConfigured": settings.InferConfigured,
		"billingSink":     s.billing != nil,
		"upstreamQps":     settings.UpstreamQPS,
		"markup":          settings.Markup,
	}, nil
}

// providerFor 按当前设置构建/复用 Provider；AK/SK/地址/限速变化即重建。
func (s *Service) providerFor(ctx context.Context) (Provider, Settings, error) {
	settings, err := s.LoadSettings(ctx)
	if err != nil {
		return nil, Settings{}, err
	}
	if !settings.HasCredentials {
		return nil, settings, unavailable(ErrNotConfigured, "上游凭据尚未配置，请联系管理员")
	}
	fingerprint := strings.Join([]string{settings.UpstreamBaseURL, settings.AKEncrypted, settings.SKEncrypted,
		strconv.Itoa(settings.UpstreamQPS), strconv.Itoa(settings.RequestTimeoutMS)}, "|")
	s.providerMu.Lock()
	defer s.providerMu.Unlock()
	if s.provider != nil && s.providerID == fingerprint {
		return s.provider, settings, nil
	}
	provider, err := s.factory(settings)
	if err != nil {
		return nil, settings, wrapError(503, ErrNotConfigured, "上游适配器初始化失败", err)
	}
	s.provider, s.providerID = provider, fingerprint
	return provider, settings, nil
}

func (s *Service) invalidateProvider() {
	s.providerMu.Lock()
	s.provider = nil
	s.providerID = ""
	s.providerMu.Unlock()
}

// providerWithSecret 用解密后的 AK/SK 构造 Provider（生产路径）。
func (s *Service) providerWithSecret(settings Settings) (Provider, error) {
	return NewUpstreamProvider(ProviderOptions{
		BaseURL:   settings.UpstreamBaseURL,
		AccessKey: s.decrypt(settings.AKEncrypted),
		SecretKey: s.decrypt(settings.SKEncrypted),
		QPS:       settings.UpstreamQPS,
		Timeout:   settings.requestTimeout(),
		Now:       s.now,
	})
}

// Start 注册到主系统 cron 领导者循环；ticker 触发后读 enabled 决定是否工作。
func (s *Service) Start(ctx context.Context) {
	go func() {
		quotaTicker := time.NewTicker(5 * time.Minute)
		hourlyTicker := time.NewTicker(10 * time.Minute)
		monthlyTicker := time.NewTicker(time.Hour)
		cleanupTicker := time.NewTicker(6 * time.Hour)
		reconcileTicker := time.NewTicker(24 * time.Hour)
		catalogTicker := time.NewTicker(12 * time.Hour)
		defer quotaTicker.Stop()
		defer hourlyTicker.Stop()
		defer monthlyTicker.Stop()
		defer cleanupTicker.Stop()
		defer reconcileTicker.Stop()
		defer catalogTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-quotaTicker.C:
				if s.enabledOrSkip(ctx) {
					distsync.Task(ctx, "ai_quota_sync", 4*time.Minute, s.RunQuotaSync)
				}
			case <-hourlyTicker.C:
				if s.enabledOrSkip(ctx) {
					distsync.Task(ctx, "ai_usage_hourly", 9*time.Minute, s.RunHourlyBilling)
				}
			case <-monthlyTicker.C:
				if s.enabledOrSkip(ctx) {
					distsync.Task(ctx, "ai_monthly_close", 55*time.Minute, s.RunMonthlyClose)
				}
			case <-cleanupTicker.C:
				if s.enabledOrSkip(ctx) {
					distsync.Task(ctx, "ai_log_cleanup", 5*time.Hour, s.RunLogCleanup)
				}
			case <-catalogTicker.C:
				if s.enabledOrSkip(ctx) {
					distsync.Task(ctx, "ai_catalog_sync", 10*time.Minute, s.RunCatalogSync)
				}
			case <-reconcileTicker.C:
				if s.enabledOrSkip(ctx) && s.now().Hour() == 3 {
					distsync.Task(ctx, "ai_reconcile", 20*time.Minute, func(ctx context.Context) error {
						_, err := s.RunReconcile(ctx, 0, "")
						return err
					})
				}
			}
		}
	}()
}

func (s *Service) enabledOrSkip(ctx context.Context) bool {
	enabled, err := s.Enabled(ctx)
	return err == nil && enabled
}

func (s *Service) audit(ctx context.Context, adminID int64, action, target string, payload any, ip string) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return s.db.WithContext(ctx).Table(auditTable).Create(map[string]any{
		"id": snowflake.GenID(), "admin_id": adminID, "action": action, "target": target,
		"payload": string(raw), "operator_ip": ip,
	}).Error
}
