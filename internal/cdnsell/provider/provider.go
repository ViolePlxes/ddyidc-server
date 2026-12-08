package provider

import (
	"context"
	"errors"
	"time"
)

var ErrDomainNotFound = errors.New("CDN domain not found")

var ErrCapabilityNotOpen = errors.New("金山云当前账号未开放该 API 能力")

// Account 是一次上游调用的凭据。
// APIKey 只有网宿上传证书时需要（私钥必须用账号 API key 做 AES 加密），
// 金山实现忽略该字段。
type Account struct {
	AccessKey string
	SecretKey string
	APIKey    string
}

// Domain 标识一次上游域名操作的目标。
// Hostname 是加速域名本身：网宿流量报表只支持按 filters.hostnames 过滤，
// 返回的 dataSeries 里没有域名/propertyId 维度，只给 ServiceNo 无法按域名取数。
// 金山实现忽略该字段，行为不变。
type Domain struct {
	ServiceNo    string
	BusinessType string
	Hostname     string
}
type ResourcePackage struct {
	ID, Name                  string
	CapacityBytes, UsedBytes  int64
	EffectiveTime, ExpireTime time.Time
}
type UsagePoint struct {
	Start, End time.Time
	Bytes      int64
}
type DomainInput struct{ Domain, BusinessType, Region, OriginType, OriginHost, OriginProtocol string }

// Provider is the complete CDN capability boundary. P1-supported methods are
// implemented by the Kingsoft provider; unopened capabilities return
// ErrCapabilityNotOpen rather than simulated success.
type Provider interface {
	TestConnection(context.Context, Account) error
	GetResourcePackages(context.Context, Account) ([]ResourcePackage, error)
	GetUsage(context.Context, Account, Domain, time.Time, time.Time) ([]UsagePoint, error)
	AddDomain(context.Context, Account, DomainInput) (string, error)
	RemoveDomain(context.Context, Account, string) error
	SetDomainEnabled(context.Context, Account, string, bool) error
	GetDomain(context.Context, Account, string) (map[string]any, error)
	SetDomainConfig(context.Context, Account, string, string, map[string]any) error
	GetDomainConfig(context.Context, Account, string, string) (map[string]any, error)
	DeployCertificate(context.Context, Account, string, string, string) error
	SubmitRefresh(context.Context, Account, string, []string) (string, error)
	GetRefreshProgress(context.Context, Account, string) (map[string]any, error)
	GetLogs(context.Context, Account, string, time.Time, time.Time) ([]map[string]any, error)
	CheckIP(context.Context, Account, string) (map[string]any, error)
}
