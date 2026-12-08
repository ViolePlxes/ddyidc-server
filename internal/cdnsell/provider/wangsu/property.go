package wangsu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"ddyidc/internal/cdnsell/provider"
)

// 项目生命周期相关的原子操作。所有请求都走 c.call（签名 + 限频 + 重试 + 错误映射），
// 这里只负责拼参数和把上游语义翻译成 cdnsell 的语义。

// getProperty 读项目详情。404 保留 ErrUpstreamNotFound，由调用方决定翻成什么。
func (c *Client) getProperty(ctx context.Context, account provider.Account, propertyID string) (propertyDetail, error) {
	var out propertyDetail
	if err := c.call(ctx, account, callRequest{
		method: http.MethodGet,
		path:   propertyPath(propertyID),
		out:    &out,
	}); err != nil {
		return propertyDetail{}, err
	}
	return out, nil
}

// findPropertyByName 按项目名精确查 ID（search 支持 ^ 前缀锚定）。
// 命中返回 ID，未命中返回空串——用于让 AddDomain 变成幂等操作。
func (c *Client) findPropertyByName(ctx context.Context, account provider.Account, name string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", nil
	}
	var out propertyList
	if err := c.call(ctx, account, callRequest{
		method: http.MethodGet,
		path:   pathProperties,
		query:  url.Values{"search": {"^" + name}, "limit": {"5"}},
		out:    &out,
	}); err != nil {
		return "", err
	}
	for _, item := range out.Properties {
		if item.Name == name {
			return item.ID, nil
		}
	}
	return "", nil
}

// hostnameOwner 查域名是否已被某个项目占用（同一域名同一时间只能在一个已部署项目里）。
// 上游对未使用的域名返回 200 + null，这里统一翻译成 nil。
func (c *Client) hostnameOwner(ctx context.Context, account provider.Account, hostname string) (*hostnameProperty, error) {
	var out hostnameDetail
	err := c.call(ctx, account, callRequest{
		method: http.MethodGet,
		path:   hostnamePath(hostname),
		out:    &out,
	})
	if errors.Is(err, ErrUpstreamNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return out.PropertyInProduction, nil
}

// createProperty 建项目（版本 1 随项目一起下发），ID 从 Location 头取（响应体为空）。
func (c *Client) createProperty(ctx context.Context, account provider.Account, body createPropertyRequest) (string, error) {
	var header http.Header
	if err := c.call(ctx, account, callRequest{
		method:  http.MethodPost,
		path:    pathProperties,
		body:    body,
		headers: &header,
	}); err != nil {
		return "", err
	}
	id := locationID(header)
	if id == "" {
		return "", fmt.Errorf("%w：上游建项目成功但未返回项目 ID", ErrUpstreamUnavailable)
	}
	return id, nil
}

// startValidation 提交验证任务。部署前版本必须验证通过，
// 否则 deploy 直接返回 400 InvalidPropertyStatus（2026-12-08 实测）。
func (c *Client) startValidation(ctx context.Context, account provider.Account, propertyID string, version int) (string, error) {
	var header http.Header
	body := map[string]any{
		"name":       fmt.Sprintf("ddyidc-validate-%s-v%d", propertyID, version),
		"propertyId": propertyID,
		"version":    version,
	}
	if err := c.call(ctx, account, callRequest{
		method:  http.MethodPost,
		path:    pathValidations,
		body:    body,
		headers: &header,
	}); err != nil {
		return "", err
	}
	id := locationID(header)
	if id == "" {
		return "", fmt.Errorf("%w：上游未返回验证任务 ID", ErrUpstreamUnavailable)
	}
	return id, nil
}

// waitValidation 轮询验证任务直到结束。验证约 20s（实测），超时返回错误让 worker 退避重试。
func (c *Client) waitValidation(ctx context.Context, account provider.Account, taskID string) error {
	fetch := func() (*validationTask, error) {
		var out validationTask
		if err := c.call(ctx, account, callRequest{method: http.MethodGet, path: validationPath(taskID), out: &out}); err != nil {
			return nil, err
		}
		return &out, nil
	}
	status, err := pollTask(ctx, fetch, func(task *validationTask) string { return task.Status }, validatePollInterval, validateWaitLimit)
	if err != nil {
		return err
	}
	if !strings.EqualFold(status, "succeeded") {
		return fmt.Errorf("%w：上游版本验证未通过（%s）", ErrInvalidArgument, strings.ToLower(status))
	}
	return nil
}

// startDeployment 建部署任务（部署/卸载项目或证书都走这个接口）。
func (c *Client) startDeployment(ctx context.Context, account provider.Account, name, target string, actions []deploymentAction) (string, error) {
	var header http.Header
	body := map[string]any{"name": name, "target": target, "actions": actions}
	if err := c.call(ctx, account, callRequest{
		method:  http.MethodPost,
		path:    pathDeploymentTask,
		body:    body,
		headers: &header,
	}); err != nil {
		return "", err
	}
	id := locationID(header)
	if id == "" {
		return "", fmt.Errorf("%w：上游未返回部署任务 ID", ErrUpstreamUnavailable)
	}
	return id, nil
}

// startDeploymentQuiet 先等该项目的上一条部署任务结束，再提交新任务。
// [wangsu] 同一项目同时只允许一个部署/卸载任务，否则 409 DuplicateDeployment
// （实测：下发完配置立刻再下发，第二次必被拒）。
func (c *Client) startDeploymentQuiet(ctx context.Context, account provider.Account, propertyID, name, target string, actions []deploymentAction) (string, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if propertyID != "" {
			if err := c.awaitQuietDeployment(ctx, account, propertyID); err != nil {
				return "", err
			}
		}
		taskID, err := c.startDeployment(ctx, account, name, target, actions)
		if err == nil {
			return taskID, nil
		}
		if !errors.Is(err, ErrDeploymentInFlight) {
			return "", err
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("%w：上游部署任务持续排队", ErrUpstreamUnavailable)
	}
	return "", lastErr
}

// awaitQuietDeployment 等在跑的部署/卸载任务结束（最多 deployWaitLimit）。
func (c *Client) awaitQuietDeployment(ctx context.Context, account provider.Account, propertyID string) error {
	deadline := time.Now().Add(deployWaitLimit)
	for {
		task, err := c.latestProductionTask(ctx, account, propertyID)
		if err != nil {
			return fmt.Errorf("查询上游部署任务失败: %w", err)
		}
		if task == nil {
			return nil
		}
		switch strings.ToLower(strings.TrimSpace(task.Status)) {
		case "waiting", "in progress", "inprogress":
			if time.Now().After(deadline) {
				return fmt.Errorf("%w：上游仍有部署任务未结束", ErrUpstreamUnavailable)
			}
			timer := time.NewTimer(deployPollInterval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
			continue
		}
		return nil
	}
}

// waitDeployment 轮询部署任务直到结束（部署约 30s，卸载约 25s，实测）。
func (c *Client) waitDeployment(ctx context.Context, account provider.Account, taskID string) (deploymentTask, error) {
	var last deploymentTask
	fetch := func() (*deploymentTask, error) {
		var out deploymentTask
		if err := c.call(ctx, account, callRequest{method: http.MethodGet, path: deploymentTaskPath(taskID), out: &out}); err != nil {
			return nil, err
		}
		last = out
		return &out, nil
	}
	status, err := pollTask(ctx, fetch, func(task *deploymentTask) string { return task.Status }, deployPollInterval, deployWaitLimit)
	if err != nil {
		return last, err
	}
	last.Status = status
	return last, nil
}

// pollTask 统一轮询：waiting / in progress 继续等，succeeded / failed 立即返回，超时报错。
// 用真实时钟计算截止时间（不受注入时钟影响，测试里也不会被冻住）。
func pollTask[T any](ctx context.Context, fetch func() (*T, error), statusOf func(*T) string, interval, limit time.Duration) (string, error) {
	deadline := time.Now().Add(limit)
	for {
		task, err := fetch()
		if err != nil {
			return "", err
		}
		status := statusOf(task)
		switch {
		case strings.EqualFold(status, "succeeded"), strings.EqualFold(status, "failed"):
			return status, nil
		case time.Now().After(deadline):
			return status, fmt.Errorf("%w：上游任务等待超时（%s）", ErrUpstreamUnavailable, strings.ToLower(status))
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		case <-timer.C:
		}
	}
}

// deleteProperty 删除项目。上游要求先卸载（409 PropertyInUse），调用方负责顺序。
// 已经不存在时按幂等处理。
func (c *Client) deleteProperty(ctx context.Context, account provider.Account, propertyID string) error {
	err := c.call(ctx, account, callRequest{
		method: http.MethodDelete,
		path:   propertyPath(propertyID),
	})
	if errors.Is(err, ErrUpstreamNotFound) {
		return nil
	}
	return err
}

// versionDetailCached 读某版本配置（带 TTL 缓存），返回 configs 的类型化视图。
func (c *Client) versionConfig(ctx context.Context, account provider.Account, propertyID string, version int) (versionConfig, error) {
	detail, ok := c.cache.get(propertyID, version)
	if !ok {
		if err := c.call(ctx, account, callRequest{
			method: http.MethodGet,
			path:   propertyVersionPath(propertyID, version),
			out:    &detail,
		}); err != nil {
			return versionConfig{}, err
		}
		c.cache.put(propertyID, version, detail)
	}
	typed, err := detail.typed()
	if err != nil {
		return versionConfig{}, fmt.Errorf("%w：上游版本配置无法解析", ErrUpstreamUnavailable)
	}
	return typed, nil
}

// versionRawCached 读某版本配置的原始 map，M3 合并配置时需要保留未建模字段。
func (c *Client) versionRaw(ctx context.Context, account provider.Account, propertyID string, version int) (map[string]any, error) {
	detail, ok := c.cache.get(propertyID, version)
	if !ok {
		if err := c.call(ctx, account, callRequest{
			method: http.MethodGet,
			path:   propertyVersionPath(propertyID, version),
			out:    &detail,
		}); err != nil {
			return nil, err
		}
		c.cache.put(propertyID, version, detail)
	}
	if len(detail.Configs) == 0 {
		return map[string]any{}, nil
	}
	return detail.Configs, nil
}

// edgeHostnameOf 返回账号的调度域名（客户 CNAME 目标）。
// 网宿的调度域名是账号级资源，可被多个加速域名共用，变化极少，缓存一分钟省调用。
func (c *Client) edgeHostnameOf(ctx context.Context, account provider.Account) (string, error) {
	c.edgeMu.Lock()
	cached, cachedAt := c.edgeName, c.edgeAt
	c.edgeMu.Unlock()
	if cached != "" && c.clock().Sub(cachedAt) < time.Minute {
		return cached, nil
	}
	var out edgeHostnameList
	if err := c.call(ctx, account, callRequest{
		method: http.MethodGet,
		path:   pathEdgeHostnames,
		query:  url.Values{"limit": {"20"}},
		out:    &out,
	}); err != nil {
		return "", err
	}
	name := ""
	for _, item := range out.EdgeHostnames {
		if strings.TrimSpace(item.EdgeHostname) == "" {
			continue
		}
		if name == "" {
			name = item.EdgeHostname
		}
		if strings.EqualFold(item.Status, "active") {
			name = item.EdgeHostname
			break
		}
	}
	if name != "" {
		c.edgeMu.Lock()
		c.edgeName, c.edgeAt = name, c.clock()
		c.edgeMu.Unlock()
	}
	return name, nil
}

func (c *Client) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// latestProductionTask 取项目最近一次生产环境部署任务；从未部署过返回 nil。
func (c *Client) latestProductionTask(ctx context.Context, account provider.Account, propertyID string) (*deploymentTask, error) {
	var out deploymentTaskList
	if err := c.call(ctx, account, callRequest{
		method: http.MethodGet,
		path:   pathDeploymentTask,
		query: url.Values{
			"propertyId": {propertyID},
			"target":     {"production"},
			"limit":      {"1"},
			"sortBy":     {"submissionTime"},
			"sortOrder":  {"desc"},
		},
		out: &out,
	}); err != nil {
		return nil, err
	}
	if len(out.Deploy) == 0 {
		return nil, nil
	}
	task := out.Deploy[0]
	return &task, nil
}

// taskDetail 读部署任务详情（列表里没有 actions，判断部署/卸载要看详情）。
func (c *Client) taskDetail(ctx context.Context, account provider.Account, taskID string) (deploymentTask, error) {
	var out deploymentTask
	if err := c.call(ctx, account, callRequest{
		method: http.MethodGet,
		path:   deploymentTaskPath(taskID),
		out:    &out,
	}); err != nil {
		return deploymentTask{}, err
	}
	return out, nil
}

// propertyName 生成稳定的项目名：同一域名永远得到同一个名字，
// 这样 AddDomain 重试能靠「同名已存在」识别出上一次其实成功了。
func propertyName(hostname string) string {
	cleaned := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			return r
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		default:
			return '-'
		}
	}, hostname)
	cleaned = strings.Trim(cleaned, "-")
	const prefix = "ddyidc-"
	const maxLen = 60
	if len(prefix)+len(cleaned) <= maxLen {
		return prefix + cleaned
	}
	sum := sha256.Sum256([]byte(hostname))
	keep := maxLen - len(prefix) - 9
	head := strings.Trim(cleaned[:keep], "-")
	return prefix + head + "-" + hex.EncodeToString(sum[:4])
}

// legacyTypeOf 把 cdnsell 的业务类型映射成网宿商品类型。
func legacyTypeOf(businessType string) string {
	switch strings.ToLower(strings.TrimSpace(businessType)) {
	case "video":
		return "vodpro"
	case "download":
		return "downloadpro"
	default:
		// web 以及历史脏值都按网页加速处理，和 ksyun 侧默认 page 一致。
		return "webpro"
	}
}

// businessTypeOf 反向映射，供 GetDomain 回传 businessType。
func businessTypeOf(legacyType string) string {
	switch strings.ToLower(strings.TrimSpace(legacyType)) {
	case "vodpro":
		return "video"
	case "downloadpro":
		return "download"
	default:
		return "web"
	}
}

// buildVersionSpec 把 DomainInput 翻译成网宿 version 配置（任务书 6.6）。
func buildVersionSpec(hostname string, input provider.DomainInput) (versionCreateBody, error) {
	origin := strings.TrimSpace(input.OriginHost)
	if origin == "" {
		return versionCreateBody{}, fmt.Errorf("%w：回源地址不能为空", ErrInvalidArgument)
	}
	originType := strings.ToLower(strings.TrimSpace(input.OriginType))
	if originType == "" {
		originType = "domain"
	}
	switch originType {
	case "ip":
		if net.ParseIP(origin) == nil {
			return versionCreateBody{}, fmt.Errorf("%w：IP 回源地址格式不正确", ErrInvalidArgument)
		}
	case "domain":
	default:
		return versionCreateBody{}, fmt.Errorf("%w：不支持的源站类型", ErrInvalidArgument)
	}
	// [wangsu] 回源 Host 必填且必须是合法域名：IP 回源时把源站地址当 Host 会被上游校验拒绝，
	// 所以默认用加速域名（与 ksyun「未配置回源 Host 时取加速域名」一致），
	// 客户要自定义回源 Host 走 origin_host 配置模块（M3）。
	spec := versionCreateBody{
		SyntaxVersion: 1,
		Hostnames:     []string{hostname},
		Origins: []originSpec{{
			Name:              "ddyidc_origin",
			Servers:           []string{origin},
			SupportedProtocol: originProtocolOf(input.OriginProtocol),
			HostHeader:        hostname,
			DirectConnection:  "auto",
		}},
		EdgeLogic: "location / { origin_pass ddyidc_origin; }",
	}
	// 中国大陆节点只服务已备案域名；Region 为 overseas 时不声明备案。
	if region := strings.ToLower(strings.TrimSpace(input.Region)); region != "overseas" {
		spec.HasBeian = true
		spec.BeianContentType = 24 // 其他
	}
	return spec, nil
}

// originProtocolOf 把 cdnsell 的回源协议映射成网宿 supportedProtocol（http/https/both）。
func originProtocolOf(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "http":
		return "http"
	case "https":
		return "https"
	default:
		// follow / 空值都按 both 处理：回源协议跟随源站能力，避免误判成 http。
		return "both"
	}
}

// originProtocolBack 反向映射。
func originProtocolBack(supported string) string {
	switch strings.ToLower(strings.TrimSpace(supported)) {
	case "http":
		return "http"
	case "https":
		return "https"
	case "both", "follow":
		return "follow"
	default:
		return ""
	}
}

// originTypeBack 按源站地址判断是 IP 还是域名回源。
func originTypeBack(servers []string) string {
	host := serverHostOf(servers)
	if host == "" {
		return ""
	}
	if net.ParseIP(host) != nil {
		return "ip"
	}
	return "domain"
}

// configVersion 取「要读配置」的版本：一律用最新版本。
// [wangsu] worker 下发配置后只等 2s 就回读（p2_worker.go:329），而部署要 30s，
// 生产版本此时还是旧版本，读生产版本必然回读到旧配置、被判成"配置差异"。
func configVersion(detail propertyDetail) int {
	if detail.LatestVersion > 0 {
		return detail.LatestVersion
	}
	return detail.VersionInProduction
}

// createVersion 用完整配置建新版本，返回新版本号（从 Location 末段取）。
func (c *Client) createVersion(ctx context.Context, account provider.Account, propertyID string, config map[string]any) (int, error) {
	var header http.Header
	if err := c.call(ctx, account, callRequest{
		method:  http.MethodPost,
		path:    propertyVersionsPath(propertyID),
		body:    sanitizeVersionConfig(config),
		headers: &header,
	}); err != nil {
		return 0, err
	}
	version, err := strconv.Atoi(locationID(header))
	if err != nil || version <= 0 {
		return 0, fmt.Errorf("%w：上游未返回新版本号", ErrUpstreamUnavailable)
	}
	return version, nil
}

// writableVersionFields 是文档允许下发的 version 字段白名单。
// [wangsu] 回读会带回一堆只读字段（maxConnections/peerSelectionAlgorithm/tlsVerifyClient 等），
// 原样回传可能被 400 拒绝，所以新建版本时只挑白名单字段。
var writableVersionFields = []string{
	"description", "hostnames", "hasBeian", "beianContentType", "origins", "allowProtocolDowngrade",
	"enableIpv6Origin", "followClientIpVersion", "edgeLogic", "syntaxVersion", "cacheKeyHostname",
	"cacheKeyUri", "schemeInCacheKey", "redirectHttpToHttps", "disableHttp2", "enableHttp3",
	"extraServicePorts", "tlsCertificateId", "tlsCertificateId1", "tlsMaxVersion", "tlsMinVersion",
	"tlsCiphers", "tlsSessionTimeout", "tls0Rtt", "enableOcspStapling", "disableCertAutomation",
	"accessControlRules", "realTimeLog", "videoSeek",
}

var writableOriginFields = []string{
	"name", "servers", "supportedProtocol", "directConnection", "hostHeader", "verifyOrigin",
	"keepAliveTimeout", "peerFailureTimeout", "tlsCertificateId", "shield", "authentication",
}

func sanitizeVersionConfig(source map[string]any) map[string]any {
	out := make(map[string]any, len(writableVersionFields))
	for _, key := range writableVersionFields {
		if value, ok := source[key]; ok {
			out[key] = value
		}
	}
	if origins, ok := out["origins"].([]any); ok {
		cleaned := make([]any, 0, len(origins))
		for _, item := range origins {
			origin, yes := item.(map[string]any)
			if !yes {
				continue
			}
			trimmed := make(map[string]any, len(writableOriginFields))
			for _, key := range writableOriginFields {
				if value, exists := origin[key]; exists {
					trimmed[key] = value
				}
			}
			cleaned = append(cleaned, trimmed)
		}
		out["origins"] = cleaned
	}
	if _, ok := out["syntaxVersion"]; !ok {
		out["syntaxVersion"] = 1
	}
	return out
}
