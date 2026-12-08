package wangsu

import (
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"

	"ddyidc/internal/cdnsell/provider"
)

// 复刻 cdnsell 的回读比对规则（p2_config.go flattenConfig/configDiff）：
// 本地载荷的每个规范化字段都必须在回读结果里存在且相等，否则这次下发会被判成失败。
func normalizeConfigKey(value string) string {
	return strings.ToLower(strings.NewReplacer("_", "", "-", "", " ", "").Replace(value))
}

func flattenConfig(prefix string, value any, out map[string]any) {
	switch item := value.(type) {
	case map[string]any:
		for key, val := range item {
			next := key
			if prefix != "" {
				next = prefix + "." + key
			}
			flattenConfig(next, val, out)
		}
	case []any:
		out[normalizeConfigKey(prefix)] = item
	default:
		out[normalizeConfigKey(prefix)] = item
	}
}

func configDiff(local, cloud map[string]any) []string {
	localFlat, cloudFlat := map[string]any{}, map[string]any{}
	flattenConfig("", local, localFlat)
	flattenConfig("", cloud, cloudFlat)
	fields := make([]string, 0)
	for key, expected := range localFlat {
		actual, ok := cloudFlat[key]
		if !ok || !reflect.DeepEqual(expected, actual) {
			fields = append(fields, key)
		}
	}
	sort.Strings(fields)
	return fields
}

func jsonRoundTrip(value map[string]any) map[string]any {
	raw, _ := json.Marshal(value)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

// baseVersion 模拟上游回读到的、已经部署过的版本配置。
func baseVersion() map[string]any {
	return map[string]any{
		"syntaxVersion":    float64(1),
		"hostnames":        []any{"a.example.com"},
		"hasBeian":         true,
		"beianContentType": float64(24),
		"edgeLogic":        "location / {\n\torigin_pass ddyidc_origin;\n}",
		"origins": []any{map[string]any{
			"name": "ddyidc_origin", "servers": []any{"1.2.3.4"},
			"supportedProtocol": "both", "hostHeader": "a.example.com", "directConnection": "auto",
		}},
	}
}

func TestConfigModulesRoundTrip(t *testing.T) {
	cases := []struct {
		module string
		local  map[string]any
	}{
		{"basic_origin", map[string]any{"accelerateRegion": "mainland", "originType": "ip", "originHost": "1.2.3.4", "originProtocol": "https"}},
		{"basic_origin", map[string]any{"accelerateRegion": "overseas", "originType": "domain", "originHost": "origin.example.com", "originProtocol": "follow"}},
		{"origin_host", map[string]any{"followRequestDomain": false, "host": "origin.example.com"}},
		{"origin_host", map[string]any{"followRequestDomain": true, "host": ""}},
		{"ip_acl", map[string]any{"enabled": true, "type": "blacklist", "values": []any{"1.2.3.4", "10.0.0.0/8"}}},
		{"ip_acl", map[string]any{"enabled": false, "type": "blacklist", "values": []any{}}},
		{"tls_version", map[string]any{"versions": []any{"1.2", "1.3"}}},
		{"tls_version", map[string]any{"versions": []any{"1"}}},
		{"http2", map[string]any{"enabled": true}},
		{"http2", map[string]any{"enabled": false}},
		{"cache_rules", map[string]any{"rules": []any{
			map[string]any{"type": "directory", "value": "/static/", "enabled": true, "seconds": float64(3600), "respectOrigin": false},
			map[string]any{"type": "exact", "value": "/no-cache.json", "enabled": false, "seconds": float64(0), "respectOrigin": false},
			map[string]any{"type": "file_suffix", "value": "jpg", "enabled": true, "seconds": float64(0), "respectOrigin": true},
		}}},
	}
	for _, tc := range cases {
		t.Run(tc.module, func(t *testing.T) {
			local := jsonRoundTrip(tc.local)
			version := cloneMap(baseVersion())
			if err := applyModule(tc.module, local, version); err != nil {
				t.Fatalf("applyModule: %v", err)
			}
			cloud, err := readModule(tc.module, version)
			if err != nil {
				t.Fatalf("readModule: %v", err)
			}
			cloud = jsonRoundTrip(cloud)
			if diff := configDiff(local, cloud); len(diff) != 0 {
				t.Fatalf("回读与本地载荷不一致，会被 cdnsell 判成失败: %v\nlocal=%v\ncloud=%v", diff, local, cloud)
			}
		})
	}
}

// 每次合并都必须保留别的模块写进去的东西（版本是整份下发的）。
func TestApplyModuleKeepsOtherFields(t *testing.T) {
	version := cloneMap(baseVersion())
	if err := applyModule("basic_origin", map[string]any{
		"accelerateRegion": "mainland", "originType": "ip", "originHost": "5.6.7.8", "originProtocol": "http",
	}, version); err != nil {
		t.Fatalf("applyModule: %v", err)
	}
	if text(version, "edgeLogic") == "" {
		t.Fatal("合并 basic_origin 时不能丢掉 edgeLogic")
	}
	if got := stringsOf(version["hostnames"]); len(got) != 1 || got[0] != "a.example.com" {
		t.Fatalf("合并时不能丢掉加速域名: %v", got)
	}
}

func TestApplyModuleRejectsUnrepresentable(t *testing.T) {
	cases := []struct {
		name   string
		module string
		local  map[string]any
		want   error
	}{
		{"白名单 ACL 无法取反", "ip_acl", map[string]any{"enabled": true, "type": "whitelist", "values": []any{"1.2.3.4"}}, provider.ErrCapabilityNotOpen},
		{"关闭时带名单会丢数据", "ip_acl", map[string]any{"enabled": false, "type": "blacklist", "values": []any{"1.2.3.4"}}, ErrInvalidArgument},
		{"TLS 跳档无法回读", "tls_version", map[string]any{"versions": []any{"1.1", "1.3"}}, ErrInvalidArgument},
		{"global 区域网宿没有", "basic_origin", map[string]any{"accelerateRegion": "global", "originType": "ip", "originHost": "1.2.3.4", "originProtocol": "http"}, ErrInvalidArgument},
		{"IP 回源填了域名", "basic_origin", map[string]any{"originType": "ip", "originHost": "origin.example.com", "originProtocol": "http"}, ErrInvalidArgument},
		{"关闭缓存却填了秒数", "cache_rules", map[string]any{"rules": []any{
			map[string]any{"type": "exact", "value": "/a", "enabled": false, "seconds": float64(60), "respectOrigin": false},
		}}, ErrInvalidArgument},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			version := cloneMap(baseVersion())
			err := applyModule(tc.module, tc.local, version)
			if !errors.Is(err, tc.want) {
				t.Fatalf("期望 %v，实际 %v", tc.want, err)
			}
		})
	}
}

func TestUnsupportedModulesAreExplicit(t *testing.T) {
	// 网宿侧无法精确往返的模块必须显式报能力未开放，不许"写一半再让回读失败"。
	for _, module := range []string{"error_page", "referer", "ua_acl", "request_auth", "url_block",
		"http_headers", "force_redirect", "advanced_origin", "performance", "content_logs",
		"query_params", "status_code_cache"} {
		if supportedModule(module) {
			t.Fatalf("%s 不应被标记为已支持", module)
		}
		version := cloneMap(baseVersion())
		if err := applyModule(module, map[string]any{}, version); !errors.Is(err, provider.ErrCapabilityNotOpen) {
			t.Fatalf("applyModule(%s) 必须返回 ErrCapabilityNotOpen: %v", module, err)
		}
		if _, err := readModule(module, version); !errors.Is(err, provider.ErrCapabilityNotOpen) {
			t.Fatalf("readModule(%s) 必须返回 ErrCapabilityNotOpen: %v", module, err)
		}
	}
}

func TestCacheRulesEdgeLogicShape(t *testing.T) {
	version := cloneMap(baseVersion())
	err := applyModule("cache_rules", map[string]any{"rules": []any{
		map[string]any{"type": "directory", "value": "/static/", "enabled": true, "seconds": float64(7200), "respectOrigin": false},
	}}, version)
	if err != nil {
		t.Fatalf("applyModule: %v", err)
	}
	logic := text(version, "edgeLogic")
	for _, want := range []string{"location ^~ /static/ {", "proxy_cache_valid 200 206 7200s;", "origin_pass ddyidc_origin;", "location / {"} {
		if !strings.Contains(logic, want) {
			t.Fatalf("边缘逻辑缺少 %q:\n%s", want, logic)
		}
	}
}
