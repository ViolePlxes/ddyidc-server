package wangsu

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"ddyidc/internal/cdnsell/provider"
)

// 18 个配置模块 ↔ 网宿 version 字段的映射（任务书 6.7）。
//
// 这里有一条硬约束来自 cdnsell 自身：processConfigTask 下发后会调
// syncDomainConfig 做回读比对，本地载荷与回读结果**逐字段**相等才算成功
// （p2_config.go:425 moduleConfigDiff）。所以每个模块都必须做到
//
//	read(apply(local)) == local
//
// 做不到精确往返的模块一律返回 ErrCapabilityNotOpen —— 显式标 false，
// 不许"写进去了但回读对不上"这种半成功（任务书 6.7 要求）。
var moduleNotes = map[string]string{
	"basic_origin": "originHost/originType/originProtocol/accelerateRegion ↔ origins[] + hasBeian",
	"origin_host":  "host/followRequestDomain ↔ origins[0].hostHeader",
	"ip_acl":       "黑名单 ↔ accessControlRules[].conditions.clientIpRange",
	"tls_version":  "versions[] ↔ tlsMinVersion/tlsMaxVersion",
	"http2":        "enabled ↔ disableHttp2",
	"cache_rules":  "rules[] ↔ edgeLogic 的 location 块",
}

// supportedModules 是当前版本真正能精确往返的模块集合。
func supportedModule(module string) bool {
	_, ok := moduleNotes[module]
	return ok
}

// ModuleNote 供上层写能力探测用：说明该模块在网宿侧怎么落地。
func ModuleNote(module string) string { return moduleNotes[module] }

// applyModule 把一次配置改动合并进版本配置 map。
// 直接改传入的 map（调用方已经拷过一份），失败时不保证回滚，由调用方丢弃。
func applyModule(module string, local map[string]any, version map[string]any) error {
	if !supportedModule(module) {
		return provider.ErrCapabilityNotOpen
	}
	switch module {
	case "basic_origin":
		return applyBasicOrigin(local, version)
	case "origin_host":
		return applyOriginHost(local, version)
	case "ip_acl":
		return applyIPACL(local, version)
	case "tls_version":
		return applyTLSVersion(local, version)
	case "http2":
		return applyHTTP2(local, version)
	case "cache_rules":
		return applyCacheRules(local, version)
	default:
		return provider.ErrCapabilityNotOpen
	}
}

// readModule 从版本配置 map 反解出本模块的本地形态。
func readModule(module string, version map[string]any) (map[string]any, error) {
	if !supportedModule(module) {
		return nil, provider.ErrCapabilityNotOpen
	}
	switch module {
	case "basic_origin":
		return readBasicOrigin(version)
	case "origin_host":
		return readOriginHost(version)
	case "ip_acl":
		return readIPACL(version)
	case "tls_version":
		return readTLSVersion(version)
	case "http2":
		return readHTTP2(version)
	case "cache_rules":
		return readCacheRules(version)
	default:
		return nil, provider.ErrCapabilityNotOpen
	}
}

// ---------- basic_origin ----------

func applyBasicOrigin(local map[string]any, version map[string]any) error {
	originHost := text(local, "originHost")
	if originHost == "" {
		return fmt.Errorf("%w：回源地址不能为空", ErrInvalidArgument)
	}
	originType := strings.ToLower(text(local, "originType"))
	if originType == "" {
		originType = "domain"
	}
	if err := checkOriginAddress(originType, originHost); err != nil {
		return err
	}
	protocol := strings.ToLower(text(local, "originProtocol"))
	if protocol == "" {
		protocol = "follow"
	}
	switch protocol {
	case "http", "https", "follow":
	default:
		return fmt.Errorf("%w：回源协议只能是 http/https/follow", ErrInvalidArgument)
	}
	// [wangsu] 区域只有「是否走中国大陆节点」这一个布尔维度（hasBeian），
	// 没有 global 这一档，硬塞 global 会导致回读对不上，直接拒绝更安全。
	region := strings.ToLower(text(local, "accelerateRegion"))
	switch region {
	case "", "mainland", "global":
		version["hasBeian"] = true
		version["beianContentType"] = 24
	case "overseas":
		version["hasBeian"] = false
		delete(version, "beianContentType")
	default:
		return fmt.Errorf("%w：加速区域只能是 mainland/overseas/global", ErrInvalidArgument)
	}
	if region == "global" {
		return fmt.Errorf("%w：上游不支持 global 区域，请选择中国大陆或海外", ErrInvalidArgument)
	}
	origins := originsOf(version)
	if len(origins) == 0 {
		origins = []map[string]any{{"name": defaultOriginName, "directConnection": "auto"}}
	}
	origin := origins[0]
	origin["servers"] = []any{originHost}
	origin["supportedProtocol"] = originProtocolOf(protocol)
	origins[0] = origin
	version["origins"] = toAnySlice(origins)
	return nil
}

func readBasicOrigin(version map[string]any) (map[string]any, error) {
	origin := firstOrigin(version)
	if origin == nil {
		return nil, fmt.Errorf("%w：上游版本缺少源站配置", ErrUpstreamUnavailable)
	}
	host := serverHostOf(stringsOf(origin["servers"]))
	if host == "" {
		return nil, fmt.Errorf("%w：上游版本源站地址为空", ErrUpstreamUnavailable)
	}
	originType := "domain"
	if isIPLiteral(host) {
		originType = "ip"
	}
	region := "overseas"
	if flagOf(version["hasBeian"]) {
		region = "mainland"
	}
	return map[string]any{
		"accelerateRegion": region,
		"originType":       originType,
		"originHost":       host,
		"originProtocol":   originProtocolBack(text(origin, "supportedProtocol")),
	}, nil
}

// ---------- origin_host ----------

func applyOriginHost(local map[string]any, version map[string]any) error {
	follow := flagOf(local["followRequestDomain"])
	host := text(local, "host")
	origin := firstOrigin(version)
	if origin == nil {
		return fmt.Errorf("%w：上游版本缺少源站配置", ErrUpstreamUnavailable)
	}
	if follow {
		// 跟随请求域名 = 不指定回源 Host，上游会直接用客户端的 Host 头。
		delete(origin, "hostHeader")
		if host != "" {
			return fmt.Errorf("%w：跟随请求域名时不能同时指定回源 Host", ErrInvalidArgument)
		}
	} else {
		if host == "" {
			return fmt.Errorf("%w：请填写回源 Host", ErrInvalidArgument)
		}
		origin["hostHeader"] = host
	}
	origins := originsOf(version)
	origins[0] = origin
	version["origins"] = toAnySlice(origins)
	return nil
}

func readOriginHost(version map[string]any) (map[string]any, error) {
	origin := firstOrigin(version)
	if origin == nil {
		return nil, fmt.Errorf("%w：上游版本缺少源站配置", ErrUpstreamUnavailable)
	}
	host := text(origin, "hostHeader")
	if host == "" {
		return map[string]any{"followRequestDomain": true, "host": ""}, nil
	}
	return map[string]any{"followRequestDomain": false, "host": host}, nil
}

// ---------- ip_acl ----------

const aclIDIPBlacklist = "ddyidc-ip-blacklist"

func applyIPACL(local map[string]any, version map[string]any) error {
	enabled := flagOf(local["enabled"])
	kind := strings.ToLower(text(local, "type"))
	values := stringList(local, "values")
	if kind == "" {
		kind = "blacklist"
	}
	if !enabled {
		// 关闭时上游不保留名单，回读只能给出空表；提前拒绝带名单的关闭请求，
		// 避免下发成功后在回读比对阶段才报"配置差异"。
		if len(values) > 0 {
			return fmt.Errorf("%w：关闭 IP 名单时会清空名单，请先清空内容再关闭", ErrInvalidArgument)
		}
		version["accessControlRules"] = removeRule(rulesOf(version), aclIDIPBlacklist)
		return nil
	}
	switch kind {
	case "blacklist":
		// 网宿访问控制只能表达"命中即拦截"，白名单需要取反，当前不支持。
	case "whitelist":
		return fmt.Errorf("%w：网宿访问控制不支持白名单语义（无法表达取反）", provider.ErrCapabilityNotOpen)
	default:
		return fmt.Errorf("%w：名单类型只能是 blacklist 或 whitelist", ErrInvalidArgument)
	}
	if len(values) == 0 {
		return fmt.Errorf("%w：请填写 IP 名单", ErrInvalidArgument)
	}
	cidrs := make([]any, 0, len(values))
	for _, value := range values {
		if _, err := normalizeIPRange(value); err != nil {
			return err
		}
		cidrs = append(cidrs, value)
	}
	rule := map[string]any{
		"id":         aclIDIPBlacklist,
		"conditions": map[string]any{"clientIpRange": cidrs},
		"action":     map[string]any{"statusCode": "403"},
	}
	version["accessControlRules"] = append(removeRule(rulesOf(version), aclIDIPBlacklist), rule)
	return nil
}

func readIPACL(version map[string]any) (map[string]any, error) {
	for _, rule := range rulesOf(version) {
		if text(rule, "id") != aclIDIPBlacklist {
			continue
		}
		conditions, _ := rule["conditions"].(map[string]any)
		values := stringList(conditions, "clientIpRange")
		return map[string]any{"enabled": true, "type": "blacklist", "values": toAnyStrings(values)}, nil
	}
	return map[string]any{"enabled": false, "type": "blacklist", "values": []any{}}, nil
}

// ---------- tls_version ----------

var tlsVersionOrder = []string{"1", "1.1", "1.2", "1.3"}

func applyTLSVersion(local map[string]any, version map[string]any) error {
	values := stringList(local, "versions")
	if len(values) == 0 {
		return fmt.Errorf("%w：至少保留一个 TLS 版本", ErrInvalidArgument)
	}
	// 只支持连续区间：网宿只存 min/max 两档，跳档的清单无法精确回读。
	low, high, err := tlsRange(values)
	if err != nil {
		return err
	}
	version["tlsMinVersion"] = low
	version["tlsMaxVersion"] = high
	return nil
}

func readTLSVersion(version map[string]any) (map[string]any, error) {
	low := text(version, "tlsMinVersion")
	high := text(version, "tlsMaxVersion")
	values := []any{}
	started := false
	for _, candidate := range tlsVersionOrder {
		if candidate == low {
			started = true
		}
		if started {
			values = append(values, candidate)
		}
		if started && candidate == high {
			break
		}
	}
	if len(values) == 0 {
		return nil, fmt.Errorf("%w：上游 TLS 版本配置无法解析", ErrUpstreamUnavailable)
	}
	return map[string]any{"versions": values}, nil
}

func tlsRange(values []string) (string, string, error) {
	index := func(value string) int {
		for i, candidate := range tlsVersionOrder {
			if candidate == value {
				return i
			}
		}
		return -1
	}
	low, high := -1, -1
	for _, value := range values {
		position := index(value)
		if position < 0 {
			return "", "", fmt.Errorf("%w：TLS 版本只能是 1/1.1/1.2/1.3", ErrInvalidArgument)
		}
		if low < 0 || position < low {
			low = position
		}
		if position > high {
			high = position
		}
	}
	if high-low != len(values)-1 {
		return "", "", fmt.Errorf("%w：网宿只支持连续的 TLS 版本区间，请勿跳档", ErrInvalidArgument)
	}
	return tlsVersionOrder[low], tlsVersionOrder[high], nil
}

// ---------- http2 ----------

func applyHTTP2(local map[string]any, version map[string]any) error {
	version["disableHttp2"] = !flagOf(local["enabled"])
	return nil
}

func readHTTP2(version map[string]any) (map[string]any, error) {
	return map[string]any{"enabled": !flagOf(version["disableHttp2"])}, nil
}

// ---------- cache_rules ----------

var (
	cacheRuleLocationExact  = regexp.MustCompile(`^location = (\S+)$`)
	cacheRuleLocationPrefix = regexp.MustCompile(`^location \^~ (\S+)$`)
	cacheRuleLocationSuffix = regexp.MustCompile(`^location ~\* \\\.(.+)\$$`)
	cacheRuleValidLine      = regexp.MustCompile(`^proxy_cache_valid 200 206 (\d+)s;$`)
)

func applyCacheRules(local map[string]any, version map[string]any) error {
	rows, ok := local["rules"].([]any)
	if !ok || len(rows) == 0 {
		return fmt.Errorf("%w：请填写至少 1 条缓存规则", ErrInvalidArgument)
	}
	blocks := make([]string, 0, len(rows)+1)
	for _, raw := range rows {
		row, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("%w：缓存规则格式无效", ErrInvalidArgument)
		}
		block, err := cacheRuleBlock(row)
		if err != nil {
			return err
		}
		blocks = append(blocks, block)
	}
	// 默认路径必须保留 origin_pass，否则整份边缘逻辑不合法。
	blocks = append(blocks, fmt.Sprintf("location / {\n\torigin_pass %s;\n}", originNameOf(version)))
	version["edgeLogic"] = strings.Join(blocks, "\n")
	return nil
}

func cacheRuleBlock(row map[string]any) (string, error) {
	kind := strings.ToLower(text(row, "type"))
	value := text(row, "value")
	enabled := flagOf(row["enabled"])
	seconds := numberText(row, "seconds")
	respectOrigin := flagOf(row["respectOrigin"])
	if value == "" || strings.ContainsAny(value, "\r\n") {
		return "", fmt.Errorf("%w：缓存匹配值不能为空或包含换行", ErrInvalidArgument)
	}
	var header string
	switch kind {
	case "directory":
		if !strings.HasPrefix(value, "/") || !strings.HasSuffix(value, "/") {
			return "", fmt.Errorf("%w：目录缓存路径必须以 / 开头和结尾", ErrInvalidArgument)
		}
		header = "location ^~ " + value + " {"
	case "exact":
		if !strings.HasPrefix(value, "/") {
			return "", fmt.Errorf("%w：精确缓存路径必须以 / 开头", ErrInvalidArgument)
		}
		header = "location = " + value + " {"
	case "file_suffix":
		header = `location ~* \.` + regexp.QuoteMeta(strings.TrimPrefix(value, ".")) + `$ {`
	default:
		return "", fmt.Errorf("%w：缓存类型只能是 directory/exact/file_suffix", ErrInvalidArgument)
	}
	lines := []string{header}
	switch {
	case !enabled:
		if seconds != "" && seconds != "0" {
			return "", fmt.Errorf("%w：关闭缓存时秒数必须为 0，否则回读无法还原", ErrInvalidArgument)
		}
		if respectOrigin {
			return "", fmt.Errorf("%w：关闭缓存时不能勾选遵循源站", ErrInvalidArgument)
		}
		lines = append(lines, "\tproxy_cache_bypass 1;", "\tproxy_no_cache 1;")
	case respectOrigin:
		// 遵循源站 = 不下发 proxy_cache_valid，让源站缓存头说话。
		// [wangsu] 但这样回读时区分不出"遵循源站"和"漏配"，所以补一条注释标记；
		// 已实测上游边缘逻辑接受 # 注释（2026-12-08 建项目+验证通过）。
		if seconds != "" && seconds != "0" {
			return "", fmt.Errorf("%w：勾选遵循源站时不能设置缓存秒数", ErrInvalidArgument)
		}
		lines = append(lines, "\t"+cacheRuleRespectOriginMarker)
	default:
		if seconds == "" {
			seconds = "0"
		}
		if _, err := strconv.ParseInt(seconds, 10, 64); err != nil {
			return "", fmt.Errorf("%w：缓存秒数必须是整数", ErrInvalidArgument)
		}
		lines = append(lines, "\tproxy_cache_valid 200 206 "+seconds+"s;")
	}
	lines = append(lines, "\torigin_pass "+defaultOriginName+";", "}")
	return strings.Join(lines, "\n"), nil
}

func readCacheRules(version map[string]any) (map[string]any, error) {
	logic := text(version, "edgeLogic")
	rules := []any{}
	current := map[string]any(nil)
	isDefault := false
	flush := func() {
		if current != nil && !isDefault {
			rules = append(rules, current)
		}
		current, isDefault = nil, false
	}
	for _, raw := range strings.Split(logic, "\n") {
		line := strings.TrimSpace(raw)
		switch {
		case line == "":
			continue
		case strings.HasPrefix(line, "location "):
			flush()
			// 生成的块形如 `location ^~ /static/ {`，比对前先去掉行尾的 `{`。
			header := strings.TrimSpace(strings.TrimSuffix(line, "{"))
			if m := cacheRuleLocationExact.FindStringSubmatch(header); m != nil {
				current = map[string]any{"type": "exact", "value": m[1], "enabled": true, "seconds": float64(0), "respectOrigin": false}
			} else if m := cacheRuleLocationPrefix.FindStringSubmatch(header); m != nil {
				current = map[string]any{"type": "directory", "value": m[1], "enabled": true, "seconds": float64(0), "respectOrigin": false}
			} else if m := cacheRuleLocationSuffix.FindStringSubmatch(header); m != nil {
				pattern := strings.ReplaceAll(m[1], `\.`, ".")
				current = map[string]any{"type": "file_suffix", "value": pattern, "enabled": true, "seconds": float64(0), "respectOrigin": false}
			} else {
				// location / 之类：默认块不参与模块映射。
				isDefault = true
			}
			continue
		case current == nil && !isDefault:
			continue
		case line == "}" || line == "};":
			flush()
			continue
		}
		if current == nil {
			continue
		}
		switch {
		case line == "proxy_cache_bypass 1;" || line == "proxy_no_cache 1;":
			current["enabled"] = false
		case line == cacheRuleRespectOriginMarker:
			current["respectOrigin"] = true
		case strings.HasPrefix(line, "proxy_cache_valid "):
			m := cacheRuleValidLine.FindStringSubmatch(line)
			if m == nil {
				return nil, fmt.Errorf("%w：边缘逻辑里的缓存指令无法解析", ErrUpstreamUnavailable)
			}
			seconds, err := strconv.ParseFloat(m[1], 64)
			if err != nil {
				return nil, fmt.Errorf("%w：边缘逻辑里的缓存秒数无法解析", ErrUpstreamUnavailable)
			}
			current["seconds"] = seconds
			current["respectOrigin"] = false
		default:
			// origin_pass 与其他合并进来的指令不回映到模块字段，直接忽略。
		}
	}
	flush()
	return map[string]any{"rules": rules}, nil
}

// ---------- 通用小工具 ----------

const (
	defaultOriginName = "ddyidc_origin"
	// cacheRuleRespectOriginMarker 标记「遵循源站缓存头」的 location 块。
	cacheRuleRespectOriginMarker = "# ddyidc:respect_origin"
)

var ipRangePattern = regexp.MustCompile(`^[0-9A-Fa-f:./]+$`)

func normalizeIPRange(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || !ipRangePattern.MatchString(value) {
		return "", fmt.Errorf("%w：IP 或网段格式无效", ErrInvalidArgument)
	}
	return value, nil
}

func isIPLiteral(host string) bool {
	if host == "" {
		return false
	}
	for _, r := range host {
		if (r >= '0' && r <= '9') || r == '.' || r == ':' {
			continue
		}
		return false
	}
	return strings.Count(host, ":") >= 1 || strings.Count(host, ".") == 3
}

func checkOriginAddress(originType, address string) error {
	switch originType {
	case "ip":
		if !isIPLiteral(address) {
			return fmt.Errorf("%w：IP 回源的地址格式不正确", ErrInvalidArgument)
		}
	case "domain":
	default:
		return fmt.Errorf("%w：源站类型只能是 ip 或 domain", ErrInvalidArgument)
	}
	return nil
}

func text(config map[string]any, key string) string {
	if config == nil {
		return ""
	}
	switch value := config[key].(type) {
	case string:
		return strings.TrimSpace(value)
	case nil:
		return ""
	default:
		return ""
	}
}

func flagOf(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		return strings.EqualFold(typed, "true") || typed == "on" || typed == "1"
	case float64:
		return typed != 0
	case int:
		return typed != 0
	default:
		return false
	}
}

func numberText(config map[string]any, key string) string {
	switch value := config[key].(type) {
	case float64:
		return strconv.FormatInt(int64(value), 10)
	case int:
		return strconv.Itoa(value)
	case int64:
		return strconv.FormatInt(value, 10)
	case string:
		return strings.TrimSpace(value)
	default:
		return ""
	}
}

func stringList(config map[string]any, key string) []string {
	raw, ok := config[key].([]any)
	if !ok {
		if typed, yes := config[key].([]string); yes {
			return typed
		}
		return nil
	}
	values := make([]string, 0, len(raw))
	for _, item := range raw {
		if value, yes := item.(string); yes && strings.TrimSpace(value) != "" {
			values = append(values, strings.TrimSpace(value))
		}
	}
	return values
}

func stringsOf(value any) []string {
	switch typed := value.(type) {
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
		return out
	case []string:
		return typed
	default:
		return nil
	}
}

func toAnyStrings(values []string) []any {
	out := make([]any, 0, len(values))
	for _, value := range values {
		out = append(out, value)
	}
	return out
}

func toAnySlice(rows []map[string]any) []any {
	out := make([]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, row)
	}
	return out
}

func originsOf(version map[string]any) []map[string]any {
	raw, ok := version["origins"].([]any)
	if !ok {
		if typed, yes := version["origins"].([]map[string]any); yes {
			return typed
		}
		return nil
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if row, yes := item.(map[string]any); yes {
			out = append(out, row)
		}
	}
	return out
}

func firstOrigin(version map[string]any) map[string]any {
	origins := originsOf(version)
	if len(origins) == 0 {
		return nil
	}
	return origins[0]
}

func rulesOf(version map[string]any) []map[string]any {
	raw, ok := version["accessControlRules"].([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if row, yes := item.(map[string]any); yes {
			out = append(out, row)
		}
	}
	return out
}

func removeRule(rules []map[string]any, id string) []any {
	out := make([]any, 0, len(rules))
	for _, rule := range rules {
		if text(rule, "id") == id {
			continue
		}
		out = append(out, rule)
	}
	return out
}

// originNameOf 取版本里第一个源站的名字，生成边缘逻辑时要用它的 origin_pass。
func originNameOf(version map[string]any) string {
	if origin := firstOrigin(version); origin != nil {
		if name := text(origin, "name"); name != "" {
			return name
		}
	}
	return defaultOriginName
}

// cloneMap 深拷贝一层 version 配置，避免把上游缓存对象改脏。
func cloneMap(source map[string]any) map[string]any {
	out := make(map[string]any, len(source))
	for key, value := range source {
		out[key] = cloneValue(value)
	}
	return out
}

// cloneValue 深拷贝一层配置值。
func cloneValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return cloneMap(typed)
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = cloneValue(item)
		}
		return out
	default:
		return value
	}
}
