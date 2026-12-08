package cdnsell

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"ddyidc/internal/cdnsell/provider"
	"ddyidc/internal/cdnsell/provider/ksyun"
	"ddyidc/internal/cdnsell/provider/wangsu"
)

// WangsuOptions 是网宿上游的连接参数（任务书 8.1）。
// AK/SK 不在这里：它们只存在上游账号表（加密列），绝不进配置文件。
type WangsuOptions struct {
	// Enabled 是网宿线路的总开关（任务书 12.5 的 feature flag）。
	// 关闭时网宿账号的任何调用都返回 ErrCapabilityNotOpen，不会静默落到金山链路上。
	Enabled bool
	BaseURL string
	QPS     float64
	Timeout time.Duration
}

// Option 是 NewService 的可选配置，保持既有调用方无需改动。
type Option func(*Service)

// WithWangsu 注入网宿上游连接参数。
func WithWangsu(opt WangsuOptions) Option {
	return func(s *Service) { s.wangsu = opt }
}

// providerKind 归一化上游类型：存量账号（provider 列为空）一律按金山处理。
func providerKind(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "wangsu":
		return "wangsu"
	default:
		return "kingsoft"
	}
}

// providerFor 按上游账号选择实现（任务书 2.2）。
func (s *Service) providerFor(account UpstreamAccount) provider.Provider {
	return s.providerInstance(providerKind(account.Provider))
}

// providerInstance 每种实现只建一个实例：
// 令牌桶（300/5min）和版本配置缓存必须跨调用复用，每次 new 会把限频和缓存都打散。
func (s *Service) providerInstance(kind string) provider.Provider {
	s.providersMu.Lock()
	defer s.providersMu.Unlock()
	if s.providers == nil {
		s.providers = make(map[string]provider.Provider, 2)
	}
	if existing, ok := s.providers[kind]; ok {
		return existing
	}
	var instance provider.Provider
	if kind == "wangsu" {
		if !s.wangsu.Enabled {
			// [wangsu] 总开关默认关（CdnSell.Wangsu.Enabled=false）：
			// 账号配好了也不放行，避免测试环境真的往网宿建资源。
			s.providers[kind] = disabledProvider{}
			return s.providers[kind]
		}
		client, err := wangsu.NewWithOptions(wangsu.Options{
			BaseURL: s.wangsu.BaseURL,
			QPS:     s.wangsu.QPS,
			Timeout: s.wangsu.Timeout,
		})
		if err != nil {
			// 配置写错时退化成生产默认值，让 TestConnection 把错误暴露给管理员，
			// 而不是把整块 CDN 功能启动失败。
			client = wangsu.New()
		}
		instance = client
	} else {
		instance = ksyun.New()
	}
	s.providers[kind] = instance
	return instance
}

// disabledProvider 是网宿线路总开关关闭时的占位实现：
// 任何调用都明确返回"能力未开放"，绝不假装成功、也绝不回落到金山。
type disabledProvider struct{}

func disabledErr() error {
	return fmt.Errorf("%w：网宿线路未启用（CdnSell.Wangsu.Enabled=false）", provider.ErrCapabilityNotOpen)
}

func (disabledProvider) TestConnection(context.Context, provider.Account) error { return disabledErr() }

func (disabledProvider) GetResourcePackages(context.Context, provider.Account) ([]provider.ResourcePackage, error) {
	return nil, disabledErr()
}

func (disabledProvider) GetUsage(context.Context, provider.Account, provider.Domain, time.Time, time.Time) ([]provider.UsagePoint, error) {
	return nil, disabledErr()
}

func (disabledProvider) AddDomain(context.Context, provider.Account, provider.DomainInput) (string, error) {
	return "", disabledErr()
}

func (disabledProvider) RemoveDomain(context.Context, provider.Account, string) error {
	return disabledErr()
}

func (disabledProvider) SetDomainEnabled(context.Context, provider.Account, string, bool) error {
	return disabledErr()
}

func (disabledProvider) GetDomain(context.Context, provider.Account, string) (map[string]any, error) {
	return nil, disabledErr()
}

func (disabledProvider) SetDomainConfig(context.Context, provider.Account, string, string, map[string]any) error {
	return disabledErr()
}

func (disabledProvider) GetDomainConfig(context.Context, provider.Account, string, string) (map[string]any, error) {
	return nil, disabledErr()
}

func (disabledProvider) DeployCertificate(context.Context, provider.Account, string, string, string) error {
	return disabledErr()
}

func (disabledProvider) SubmitRefresh(context.Context, provider.Account, string, []string) (string, error) {
	return "", disabledErr()
}

func (disabledProvider) GetRefreshProgress(context.Context, provider.Account, string) (map[string]any, error) {
	return nil, disabledErr()
}

func (disabledProvider) GetLogs(context.Context, provider.Account, string, time.Time, time.Time) ([]map[string]any, error) {
	return nil, disabledErr()
}

func (disabledProvider) CheckIP(context.Context, provider.Account, string) (map[string]any, error) {
	return nil, disabledErr()
}

// resolveProvider 按 AccessKey 找该账号的实现；没有登记过就按存量默认（金山）处理。
func (s *Service) resolveProvider(account provider.Account) provider.Provider {
	if route, ok := s.routes.Load(account.AccessKey); ok {
		if instance, yes := route.(provider.Provider); yes {
			return instance
		}
	}
	return s.providerInstance("kingsoft")
}

// registerProvider 在读到上游账号时登记 AK → 实现的路由。
//
// [wangsu] 任务书硬约束要求 p2_worker.go 一行不改，而 worker 只认识 s.cloud，
// 所以路由必须放在 s.cloud 这一层：accountSecret 是每个 provider 调用前都会走的入口，
// 在这里登记一次，worker 后续的 s.cloud.XXX 就能落到正确的上游实现上。
func (s *Service) registerProvider(row UpstreamAccount, account provider.Account) {
	if strings.TrimSpace(account.AccessKey) == "" {
		return
	}
	s.routes.Store(account.AccessKey, s.providerFor(row))
}

// cloudRouter 把既有调用按账号分发到对应实现，同时保留金山链路的原有行为。
type cloudRouter struct{ service *Service }

func (r *cloudRouter) pick(account provider.Account) provider.Provider {
	if r == nil || r.service == nil {
		return ksyun.New()
	}
	return r.service.resolveProvider(account)
}

func (r *cloudRouter) TestConnection(ctx context.Context, account provider.Account) error {
	return r.pick(account).TestConnection(ctx, account)
}

func (r *cloudRouter) GetResourcePackages(ctx context.Context, account provider.Account) ([]provider.ResourcePackage, error) {
	return r.pick(account).GetResourcePackages(ctx, account)
}

func (r *cloudRouter) GetUsage(ctx context.Context, account provider.Account, domain provider.Domain, start, end time.Time) ([]provider.UsagePoint, error) {
	return r.pick(account).GetUsage(ctx, account, domain, start, end)
}

func (r *cloudRouter) AddDomain(ctx context.Context, account provider.Account, input provider.DomainInput) (string, error) {
	return r.pick(account).AddDomain(ctx, account, input)
}

func (r *cloudRouter) RemoveDomain(ctx context.Context, account provider.Account, serviceNo string) error {
	return r.pick(account).RemoveDomain(ctx, account, serviceNo)
}

func (r *cloudRouter) SetDomainEnabled(ctx context.Context, account provider.Account, serviceNo string, enabled bool) error {
	return r.pick(account).SetDomainEnabled(ctx, account, serviceNo, enabled)
}

func (r *cloudRouter) GetDomain(ctx context.Context, account provider.Account, serviceNo string) (map[string]any, error) {
	return r.pick(account).GetDomain(ctx, account, serviceNo)
}

func (r *cloudRouter) SetDomainConfig(ctx context.Context, account provider.Account, serviceNo, module string, config map[string]any) error {
	return r.pick(account).SetDomainConfig(ctx, account, serviceNo, module, config)
}

func (r *cloudRouter) GetDomainConfig(ctx context.Context, account provider.Account, serviceNo, module string) (map[string]any, error) {
	return r.pick(account).GetDomainConfig(ctx, account, serviceNo, module)
}

func (r *cloudRouter) DeployCertificate(ctx context.Context, account provider.Account, serviceNo, cert, key string) error {
	return r.pick(account).DeployCertificate(ctx, account, serviceNo, cert, key)
}

func (r *cloudRouter) SubmitRefresh(ctx context.Context, account provider.Account, kind string, urls []string) (string, error) {
	return r.pick(account).SubmitRefresh(ctx, account, kind, urls)
}

func (r *cloudRouter) GetRefreshProgress(ctx context.Context, account provider.Account, taskID string) (map[string]any, error) {
	return r.pick(account).GetRefreshProgress(ctx, account, taskID)
}

func (r *cloudRouter) GetLogs(ctx context.Context, account provider.Account, serviceNo string, start, end time.Time) ([]map[string]any, error) {
	return r.pick(account).GetLogs(ctx, account, serviceNo, start, end)
}

func (r *cloudRouter) CheckIP(ctx context.Context, account provider.Account, ip string) (map[string]any, error) {
	return r.pick(account).CheckIP(ctx, account, ip)
}

// 可选能力：解析到的实现支持就委托，不支持就明确报"未开放"，
// 绝不静默落到默认实现上（否则网宿账号的证书/统计请求会打到金山云）。
func (r *cloudRouter) GetCertificates(ctx context.Context, account provider.Account, domain string) ([]provider.CloudCertificate, error) {
	reader, ok := r.pick(account).(provider.CertificateReader)
	if !ok {
		return nil, provider.ErrCapabilityNotOpen
	}
	return reader.GetCertificates(ctx, account, domain)
}

func (r *cloudRouter) GetStatistics(ctx context.Context, account provider.Account, domain provider.Domain, metric string, query provider.StatisticsQuery) (provider.StatisticsData, error) {
	backend, ok := r.pick(account).(provider.StatisticsProvider)
	if !ok {
		return provider.StatisticsData{}, provider.ErrCapabilityNotOpen
	}
	return backend.GetStatistics(ctx, account, domain, metric, query)
}

func (r *cloudRouter) VerifyCertificate(ctx context.Context, account provider.Account, serviceNo, cert string) error {
	verifier, ok := r.pick(account).(certificateVerifier)
	if !ok {
		return errors.New("证书实际生效核验需配置后可用")
	}
	return verifier.VerifyCertificate(ctx, account, serviceNo, cert)
}
