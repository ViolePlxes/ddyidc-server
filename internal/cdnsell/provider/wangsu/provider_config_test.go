package wangsu

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"ddyidc/internal/cdnsell/provider"
)

// 下发配置必须走「读最新版本 → 合并 → 建新版本 → 验证 → 部署」，不能原地改。
func TestSetDomainConfigCreatesNewVersionAndDeploys(t *testing.T) {
	var posted string
	f := newFakeWangsu(t)
	f.handle("GET /cdn/properties/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"name":"x","legacyType":"webpro","versions":2,"versionInProduction":1,"latestVersion":2}`)
	})
	f.handle("GET /cdn/properties/{id}/versions/{version}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("version") != "2" {
			t.Errorf("合并必须基于最新版本 2，实际 %s", r.PathValue("version"))
		}
		writeJSON(w, 200, `{"version":2,"configs":{"syntaxVersion":1,"hostnames":["a.example.com"],`+
			`"edgeLogic":"location / {\n\torigin_pass ddyidc_origin;\n}",`+
			`"origins":[{"name":"ddyidc_origin","servers":["1.2.3.4"],"supportedProtocol":"http","hostHeader":"a.example.com"}],`+
			`"maxConnections":0,"peerSelectionAlgorithm":"round_robin"}}`)
	})
	f.handle("POST /cdn/properties/{id}/versions", func(w http.ResponseWriter, r *http.Request) {
		posted = readBody(t, r)
		writeLocation(w, 201, "https://open.chinanetcenter.com/cdn/properties/p1/versions/3")
	})
	f.handle("POST /cdn/validations", func(w http.ResponseWriter, r *http.Request) {
		if body := readBody(t, r); !strings.Contains(body, `"version":3`) {
			t.Errorf("验证必须针对新版本 3: %s", body)
		}
		writeLocation(w, 201, "https://open.chinanetcenter.com/cdn/validations/VID3")
	})
	f.handle("GET /cdn/validations/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"propertyId":"p1","version":3,"status":"succeeded"}`)
	})
	f.handle("POST /cdn/deploymentTasks", func(w http.ResponseWriter, r *http.Request) {
		body := readBody(t, r)
		if !strings.Contains(body, `"deploy_property"`) || !strings.Contains(body, `"version":"3"`) {
			t.Errorf("部署请求必须部署新版本 3: %s", body)
		}
		writeLocation(w, 201, "https://open.chinanetcenter.com/cdn/deploymentTasks/TID3")
	})
	server := f.start()
	defer server.Close()

	err := testClient(t, server.URL).SetDomainConfig(context.Background(), testAccount(), "p1", "origin_host", map[string]any{
		"followRequestDomain": false,
		"host":                "origin.example.com",
	})
	if err != nil {
		t.Fatalf("SetDomainConfig: %v", err)
	}
	// 版本体只带白名单字段：只读字段（maxConnections/peerSelectionAlgorithm）不许回传。
	for _, forbidden := range []string{"maxConnections", "peerSelectionAlgorithm"} {
		if strings.Contains(posted, forbidden) {
			t.Fatalf("新版本请求体不应包含只读字段 %s: %s", forbidden, posted)
		}
	}
	if !strings.Contains(posted, `"hostHeader":"origin.example.com"`) {
		t.Fatalf("回源 Host 没有写进新版本: %s", posted)
	}
	if !strings.Contains(posted, `"hostnames":["a.example.com"]`) || !strings.Contains(posted, `"edgeLogic"`) {
		t.Fatalf("合并必须保留加速域名与边缘逻辑: %s", posted)
	}
}

// 回读必须命中最新版本（部署要 30s，worker 只等 2s，读生产版本会读到旧配置）。
func TestGetDomainConfigReadsLatestVersion(t *testing.T) {
	f := newFakeWangsu(t)
	f.handle("GET /cdn/properties/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"name":"x","legacyType":"webpro","versions":4,"versionInProduction":3,"latestVersion":4}`)
	})
	f.handle("GET /cdn/properties/{id}/versions/{version}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("version") != "4" {
			t.Errorf("回读必须读最新版本 4，实际 %s", r.PathValue("version"))
		}
		writeJSON(w, 200, `{"version":4,"configs":{"hostnames":["a.example.com"],"tlsMinVersion":"1.2","tlsMaxVersion":"1.3"}}`)
	})
	server := f.start()
	defer server.Close()

	out, err := testClient(t, server.URL).GetDomainConfig(context.Background(), testAccount(), "p1", "tls_version")
	if err != nil {
		t.Fatalf("GetDomainConfig: %v", err)
	}
	versions, ok := out["versions"].([]any)
	if !ok || len(versions) != 2 || versions[0] != "1.2" || versions[1] != "1.3" {
		t.Fatalf("TLS 版本回读不正确: %v", out)
	}
}

func TestGetDomainConfigUnsupportedModule(t *testing.T) {
	_, err := testClient(t, "https://127.0.0.1:1").GetDomainConfig(context.Background(), testAccount(), "p1", "referer")
	if !errors.Is(err, provider.ErrCapabilityNotOpen) {
		t.Fatalf("未映射模块必须显式返回能力未开放: %v", err)
	}
	err = testClient(t, "https://127.0.0.1:1").SetDomainConfig(context.Background(), testAccount(), "p1", "referer", map[string]any{})
	if !errors.Is(err, provider.ErrCapabilityNotOpen) {
		t.Fatalf("未映射模块下发必须显式返回能力未开放: %v", err)
	}
}

func TestSetDomainConfigRejectsUnrepresentableInput(t *testing.T) {
	f := newFakeWangsu(t)
	f.handle("GET /cdn/properties/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"name":"x","legacyType":"webpro","versions":1,"latestVersion":1}`)
	})
	f.handle("GET /cdn/properties/{id}/versions/{version}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"version":1,"configs":{"hostnames":["a.example.com"],`+
			`"origins":[{"name":"ddyidc_origin","servers":["1.2.3.4"],"supportedProtocol":"http"}]}}`)
	})
	server := f.start()
	defer server.Close()

	err := testClient(t, server.URL).SetDomainConfig(context.Background(), testAccount(), "p1", "ip_acl", map[string]any{
		"enabled": true, "type": "whitelist", "values": []any{"1.2.3.4"},
	})
	if !errors.Is(err, provider.ErrCapabilityNotOpen) {
		t.Fatalf("白名单 ACL 无法表达，必须显式拒绝: %v", err)
	}
	if n := f.countCall("POST /cdn/properties/p1/versions"); n != 0 {
		t.Fatalf("被拒绝的配置不许建版本，实际 %d 次", n)
	}
}
