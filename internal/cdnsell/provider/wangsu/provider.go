package wangsu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"ddyidc/internal/cdnsell/provider"
)

// 编译期断言：网宿实现必须完整覆盖 provider.Provider 的 14 个方法，签名不许改。
var _ provider.Provider = (*Client)(nil)

// cdnsell 侧只认这三个状态：
//   - online   已部署到生产环境，对外服务
//   - creating 部署/验证进行中，或部署失败待重试（worker 会保持在 creating 直到上线）
//   - offline  未部署（刚卸载或从未部署），删除链路的前置条件
//
// [wangsu] 网宿没有 online/offline 这种域名状态字段，必须由部署任务反推。
const (
	statusOnline   = "online"
	statusCreating = "creating"
	statusOffline  = "offline"

	targetProduction = "production"
)

// capabilityClosed 用于「网宿本身没有这个概念」的能力，永久关闭（任务书 3 节表格）。
func capabilityClosed() error { return provider.ErrCapabilityNotOpen }

// TestConnection 用 GET /cdn/properties?limit=1 做连通性探测：200 即通。
func (c *Client) TestConnection(ctx context.Context, account provider.Account) error {
	if _, err := c.listProperties(ctx, account, 1); err != nil {
		return fmt.Errorf("CDN 上游连通性测试失败: %w", err)
	}
	return nil
}

// listProperties 查加速项目列表，是所有域名类操作的公共入口。
// limit 与上游分页参数一致，取 1..200（过大上游会拒绝）。
func (c *Client) listProperties(ctx context.Context, account provider.Account, limit int) (*propertyList, error) {
	if limit < 1 || limit > 200 {
		return nil, fmt.Errorf("%w：limit 必须在 1..200 之间", ErrInvalidArgument)
	}
	query := url.Values{"limit": []string{strconv.Itoa(limit)}}
	var out propertyList
	if err := c.call(ctx, account, callRequest{
		method: http.MethodGet,
		path:   pathProperties,
		query:  query,
		out:    &out,
	}); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetResourcePackages 网宿没有资源包概念（任务书 3 节 #2）。
func (c *Client) GetResourcePackages(context.Context, provider.Account) ([]provider.ResourcePackage, error) {
	return nil, capabilityClosed()
}

// AddDomain 建项目 → 验证版本 → 触发部署，然后立即返回 propertyId。
// [wangsu] 部署要几十秒，这里绝不能阻塞等部署完成，否则会拖死串行 worker（任务书 3.2）；
// 状态由后续 domain_sync 通过 GetDomain 轮询。
func (c *Client) AddDomain(ctx context.Context, account provider.Account, input provider.DomainInput) (string, error) {
	hostname := strings.ToLower(strings.TrimSpace(input.Domain))
	if hostname == "" {
		return "", fmt.Errorf("%w：加速域名不能为空", ErrInvalidArgument)
	}
	name := propertyName(hostname)

	// ① 幂等：同名项目已存在，说明上一次其实建成功了（或响应在网络上丢了），直接复用。
	existing, err := c.findPropertyByName(ctx, account, name)
	if err != nil {
		return "", fmt.Errorf("查询上游加速项目失败: %w", err)
	}
	if existing != "" {
		return existing, nil
	}

	// ② 域名占用检查：同一域名同一时间只能存在于一个已部署项目里。
	owner, err := c.hostnameOwner(ctx, account, hostname)
	if err != nil {
		return "", fmt.Errorf("查询上游域名占用失败: %w", err)
	}
	if owner != nil && strings.TrimSpace(owner.PropertyID) != "" {
		return "", fmt.Errorf("%w：该加速域名已在其他加速项目中使用", ErrInvalidArgument)
	}

	// ③ 建项目：版本 1 随项目一起下发（POST /cdn/properties 的 version 字段）。
	spec, err := buildVersionSpec(hostname, input)
	if err != nil {
		return "", err
	}
	propertyID, err := c.createProperty(ctx, account, createPropertyRequest{
		Name:        name,
		LegacyType:  legacyTypeOf(input.BusinessType),
		Description: "domain:" + hostname,
		Version:     &spec,
	})
	if err != nil {
		// 并发/重试撞上同名项目：按已存在复用，避免把"其实建成功"误判成失败。
		if errors.Is(err, ErrNameConflict) {
			id, findErr := c.findPropertyByName(ctx, account, name)
			if findErr != nil || id == "" {
				return "", err
			}
			propertyID = id
		} else {
			return "", fmt.Errorf("上游建加速项目失败: %w", err)
		}
	}

	// ④ 部署前版本必须验证通过，否则 deploy 返回 400 InvalidPropertyStatus（实测）。
	validationID, err := c.startValidation(ctx, account, propertyID, 1)
	if err != nil {
		return "", fmt.Errorf("上游提交版本验证失败: %w", err)
	}
	if err = c.waitValidation(ctx, account, validationID); err != nil {
		return "", err
	}

	// ⑤ 触发部署后立即返回；部署状态由 GetDomain 通过部署任务列表反查。
	if _, err = c.startDeploymentQuiet(ctx, account, propertyID, "ddyidc-deploy-"+propertyID, targetProduction, []deploymentAction{{
		Action:     "deploy_property",
		PropertyID: propertyID,
		Version:    flexString("1"),
	}}); err != nil {
		return "", fmt.Errorf("上游触发部署失败: %w", err)
	}
	c.cache.drop(propertyID)
	return propertyID, nil
}

// RemoveDomain 先卸载生产环境部署，再删除项目。
// [wangsu] 项目仍处于部署状态时删除返回 409 PropertyInUse，必须先卸载；
// 卸载是异步任务，必须等它结束才能删，否则删除必然失败。
func (c *Client) RemoveDomain(ctx context.Context, account provider.Account, serviceNo string) error {
	propertyID := strings.TrimSpace(serviceNo)
	if propertyID == "" {
		return nil
	}
	detail, err := c.getProperty(ctx, account, propertyID)
	if errors.Is(err, ErrUpstreamNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("查询上游加速项目失败: %w", err)
	}
	if detail.VersionInProduction > 0 {
		taskID, startErr := c.startDeploymentQuiet(ctx, account, propertyID, "ddyidc-remove-"+propertyID, targetProduction, []deploymentAction{{
			Action:     "remove_property",
			PropertyID: propertyID,
			Version:    flexString(strconv.Itoa(detail.VersionInProduction)),
		}})
		if startErr != nil && !errors.Is(startErr, ErrAlreadyUndeployed) {
			return fmt.Errorf("上游卸载加速项目失败: %w", startErr)
		}
		if startErr == nil {
			task, waitErr := c.waitDeployment(ctx, account, taskID)
			if waitErr != nil {
				return waitErr
			}
			if !strings.EqualFold(task.Status, "succeeded") {
				return fmt.Errorf("%w：上游卸载加速项目未成功（%s）", ErrUpstreamUnavailable, strings.ToLower(task.Status))
			}
		}
	}
	if err = c.deleteProperty(ctx, account, propertyID); err != nil {
		return fmt.Errorf("上游删除加速项目失败: %w", err)
	}
	c.cache.drop(propertyID)
	return nil
}

// SetDomainEnabled 用「部署/卸载生产环境」实现启停。
//
// [wangsu] 任务书 3 节把这条列为 ErrCapabilityNotOpen，但 p2_worker 的删除链路
// （p2_worker.go:141）强制要求 GetDomain 返回 offline 才允许发删除请求，
// 而 offline 只能由卸载产生；不实现启停就永远删不掉已上线的域名。
// 所以这里用 remove_property / deploy_property 部署任务真实落地，不做任何伪造。
func (c *Client) SetDomainEnabled(ctx context.Context, account provider.Account, serviceNo string, enabled bool) error {
	propertyID := strings.TrimSpace(serviceNo)
	if propertyID == "" {
		return fmt.Errorf("%w：缺少上游项目 ID", ErrInvalidArgument)
	}
	detail, err := c.getProperty(ctx, account, propertyID)
	if errors.Is(err, ErrUpstreamNotFound) {
		return provider.ErrDomainNotFound
	}
	if err != nil {
		return fmt.Errorf("查询上游加速项目失败: %w", err)
	}
	if enabled {
		if detail.VersionInProduction > 0 {
			return nil // 已经在线，重复启用按幂等处理
		}
		version := detail.LatestVersion
		if version <= 0 {
			return fmt.Errorf("%w：上游项目没有可部署的版本", ErrInvalidArgument)
		}
		taskID, startErr := c.startDeploymentQuiet(ctx, account, propertyID, "ddyidc-enable-"+propertyID, targetProduction, []deploymentAction{{
			Action:     "deploy_property",
			PropertyID: propertyID,
			Version:    flexString(strconv.Itoa(version)),
		}})
		if startErr != nil {
			return fmt.Errorf("上游启用加速项目失败: %w", startErr)
		}
		return c.expectTaskSucceeded(ctx, account, taskID, "启用")
	}
	if detail.VersionInProduction == 0 {
		return nil // 已经离线，重复停用按幂等处理
	}
	taskID, startErr := c.startDeploymentQuiet(ctx, account, propertyID, "ddyidc-disable-"+propertyID, targetProduction, []deploymentAction{{
		Action:     "remove_property",
		PropertyID: propertyID,
		Version:    flexString(strconv.Itoa(detail.VersionInProduction)),
	}})
	if startErr != nil {
		// 卸载请求打到未部署的项目：说明已经离线，按幂等成功处理。
		if errors.Is(startErr, ErrAlreadyUndeployed) {
			return nil
		}
		return fmt.Errorf("上游停用加速项目失败: %w", startErr)
	}
	return c.expectTaskSucceeded(ctx, account, taskID, "停用")
}

func (c *Client) expectTaskSucceeded(ctx context.Context, account provider.Account, taskID, action string) error {
	task, err := c.waitDeployment(ctx, account, taskID)
	if err != nil {
		return err
	}
	if !strings.EqualFold(task.Status, "succeeded") {
		return fmt.Errorf("%w：上游%s未成功（%s）", ErrUpstreamUnavailable, action, strings.ToLower(task.Status))
	}
	return nil
}

// GetDomain 返回 cdnsell 约定的 9 个 key（任务书 3.0-A），少一个就会写错库。
// status 只能是 online / creating / offline，否则域名永远停在 creating。
func (c *Client) GetDomain(ctx context.Context, account provider.Account, serviceNo string) (map[string]any, error) {
	propertyID := strings.TrimSpace(serviceNo)
	if propertyID == "" {
		// 本地还没落上游 ID，等同"云端不存在"。
		return nil, provider.ErrDomainNotFound
	}
	detail, err := c.getProperty(ctx, account, propertyID)
	if errors.Is(err, ErrUpstreamNotFound) {
		return nil, provider.ErrDomainNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询上游加速项目失败: %w", err)
	}

	var config versionConfig
	if version := configVersion(detail); version > 0 {
		config, err = c.versionConfig(ctx, account, propertyID, version)
		if err != nil && !errors.Is(err, ErrUpstreamNotFound) {
			return nil, fmt.Errorf("查询上游版本配置失败: %w", err)
		}
	}

	status, err := c.domainStatus(ctx, account, propertyID, detail)
	if err != nil {
		return nil, err
	}
	cname, err := c.edgeHostnameOf(ctx, account)
	if err != nil {
		return nil, fmt.Errorf("查询上游调度域名失败: %w", err)
	}

	domainName := ""
	if len(config.Hostnames) > 0 {
		domainName = config.Hostnames[0]
	}
	originHost, originProtocol, originType := "", "", ""
	if len(config.Origins) > 0 {
		origin := config.Origins[0]
		originHost = serverHostOf(origin.Servers)
		originProtocol = originProtocolBack(origin.SupportedProtocol)
		originType = originTypeBack(origin.Servers)
	}
	region := "overseas"
	if config.HasBeian {
		region = "mainland"
	}
	return map[string]any{
		"domain":         domainName,
		"serviceNo":      propertyID,
		"cname":          cname,
		"status":         status,
		"businessType":   businessTypeOf(detail.LegacyType),
		"region":         region,
		"originType":     originType,
		"originProtocol": originProtocol,
		"originHost":     originHost,
	}, nil
}

// domainStatus 用部署任务反推域名状态：
//
//	已部署生产版本          → online
//	部署/卸载任务进行中      → creating
//	部署失败               → creating（交给 domain_sync 重试与告警兜底）
//	最近一次任务已卸载完成    → offline
//	从未部署过             → offline
func (c *Client) domainStatus(ctx context.Context, account provider.Account, propertyID string, detail propertyDetail) (string, error) {
	if detail.VersionInProduction > 0 {
		return statusOnline, nil
	}
	task, err := c.latestProductionTask(ctx, account, propertyID)
	if err != nil {
		return "", fmt.Errorf("查询上游部署任务失败: %w", err)
	}
	if task == nil {
		return statusOffline, nil
	}
	switch strings.ToLower(strings.TrimSpace(task.Status)) {
	case "waiting", "in progress", "inprogress":
		return statusCreating, nil
	case "failed":
		return statusCreating, nil
	}
	// 任务已结束但生产环境没有部署：要看这次任务到底是部署还是卸载。
	full, err := c.taskDetail(ctx, account, task.ID)
	if err != nil {
		return "", fmt.Errorf("查询上游部署任务详情失败: %w", err)
	}
	for _, action := range full.Actions {
		if strings.EqualFold(action.Action, "remove_property") {
			return statusOffline, nil
		}
	}
	return statusCreating, nil
}

// SetDomainConfig 网宿配置不可原地改：读最新版本 → merge → 建新版本 → 验证 → 部署（任务书 3.1）。
// 外部调用方无感：调用方拿到的仍然是"下发成功"，版本差异由 provider 内部吸收。
func (c *Client) SetDomainConfig(ctx context.Context, account provider.Account, serviceNo, module string, config map[string]any) error {
	propertyID := strings.TrimSpace(serviceNo)
	if propertyID == "" {
		return fmt.Errorf("%w：缺少上游项目 ID", ErrInvalidArgument)
	}
	if !supportedModule(module) {
		// 显式不开放：宁可报错，也不写一半再让回读比对失败（任务书 6.7）。
		return fmt.Errorf("%w：配置模块 %s 在网宿侧无法精确回读，暂不支持", provider.ErrCapabilityNotOpen, module)
	}
	detail, err := c.getProperty(ctx, account, propertyID)
	if errors.Is(err, ErrUpstreamNotFound) {
		return provider.ErrDomainNotFound
	}
	if err != nil {
		return fmt.Errorf("查询上游加速项目失败: %w", err)
	}
	base := configVersion(detail)
	if base <= 0 {
		return fmt.Errorf("%w：上游项目没有可编辑的版本", ErrInvalidArgument)
	}
	current, err := c.versionRaw(ctx, account, propertyID, base)
	if err != nil {
		return fmt.Errorf("读取上游版本配置失败: %w", err)
	}
	merged := cloneMap(current)
	if err = applyModule(module, config, merged); err != nil {
		return err
	}
	version, err := c.createVersion(ctx, account, propertyID, merged)
	if err != nil {
		return fmt.Errorf("上游建新版本失败: %w", err)
	}
	// 新版本同样要先验证才能部署（与建项目时一致）。
	validationID, err := c.startValidation(ctx, account, propertyID, version)
	if err != nil {
		return fmt.Errorf("上游提交版本验证失败: %w", err)
	}
	if err = c.waitValidation(ctx, account, validationID); err != nil {
		return err
	}
	if _, err = c.startDeploymentQuiet(ctx, account, propertyID, fmt.Sprintf("ddyidc-config-%s-v%d", propertyID, version), targetProduction, []deploymentAction{{
		Action:     "deploy_property",
		PropertyID: propertyID,
		Version:    flexString(strconv.Itoa(version)),
	}}); err != nil {
		return fmt.Errorf("上游触发部署失败: %w", err)
	}
	c.cache.drop(propertyID)
	return nil
}

// GetDomainConfig 回读配置：读最新版本的 configs，再反解成本地模块形态。
// 必须与本地载荷逐字段一致，否则 cdnsell 会把这次下发判成失败（p2_config.go:425）。
func (c *Client) GetDomainConfig(ctx context.Context, account provider.Account, serviceNo, module string) (map[string]any, error) {
	if !supportedModule(module) {
		return nil, fmt.Errorf("%w：配置模块 %s 在网宿侧无法精确回读，暂不支持", provider.ErrCapabilityNotOpen, module)
	}
	propertyID := strings.TrimSpace(serviceNo)
	if propertyID == "" {
		return nil, provider.ErrDomainNotFound
	}
	detail, err := c.getProperty(ctx, account, propertyID)
	if errors.Is(err, ErrUpstreamNotFound) {
		return nil, provider.ErrDomainNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询上游加速项目失败: %w", err)
	}
	version := configVersion(detail)
	if version <= 0 {
		return nil, fmt.Errorf("%w：上游项目没有可回读的版本", ErrUpstreamUnavailable)
	}
	raw, err := c.versionRaw(ctx, account, propertyID, version)
	if err != nil {
		if errors.Is(err, ErrUpstreamNotFound) {
			return nil, provider.ErrDomainNotFound
		}
		return nil, fmt.Errorf("读取上游版本配置失败: %w", err)
	}
	out, err := readModule(module, raw)
	if err != nil {
		return nil, err
	}
	return normalizeJSONMap(out)
}

// normalizeJSONMap 让返回值经过一次 JSON 往返，数值统一成 float64：
// cdnsell 的本地载荷也是 JSON 解出来的，类型不一致会被判成"配置差异"。
func normalizeJSONMap(in map[string]any) (map[string]any, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, fmt.Errorf("%w：配置回读结果无法序列化", ErrUpstreamUnavailable)
	}
	var out map[string]any
	if err = json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("%w：配置回读结果无法解析", ErrUpstreamUnavailable)
	}
	return out, nil
}

// GetUsage 见 usage.go：POST /cdn/report/vol + filters.hostnames（任务书 3.0）。
// SubmitRefresh / GetRefreshProgress 见 refresh.go。
// DeployCertificate 见 certificate.go。

// GetLogs 需要先配 logConfig，首版不开放（任务书 3 节 #13）。
func (c *Client) GetLogs(context.Context, provider.Account, string, time.Time, time.Time) ([]map[string]any, error) {
	return nil, capabilityClosed()
}

// CheckIP 是金山特有能力，网宿只有 publicIpList 可近似，首版不开放（任务书 3 节 #14）。
func (c *Client) CheckIP(context.Context, provider.Account, string) (map[string]any, error) {
	return nil, capabilityClosed()
}
