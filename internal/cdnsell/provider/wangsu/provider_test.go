package wangsu

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"ddyidc/internal/cdnsell/provider"
)

func testAccount() provider.Account {
	return provider.Account{AccessKey: testAK, SecretKey: testSK, APIKey: "test-api-key"}
}

func TestTestConnectionAgainstStub(t *testing.T) {
	server := httptestServer(t, func(f *fakeWangsu) {
		f.handle("GET /cdn/properties", func(w http.ResponseWriter, r *http.Request) {
			if got := r.URL.Query().Get("limit"); got != "1" {
				t.Errorf("连通性探测必须只取 1 条(limit=1)，实际 %q", got)
			}
			writeJSON(w, 200, `{"count":0,"properties":[]}`)
		})
	})
	defer server.Close()

	if err := testClient(t, server.URL).TestConnection(context.Background(), testAccount()); err != nil {
		t.Fatalf("连通性测试应当通过: %v", err)
	}
}

func TestTestConnectionMapsPermissionDenied(t *testing.T) {
	server := httptestServer(t, func(f *fakeWangsu) {
		f.handle("GET /cdn/properties", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 432, `{"code":"WPLUS_ApiPrivilegeError","message":"the account used is not authenticated using this api"}`)
		})
	})
	defer server.Close()

	err := testClient(t, server.URL).TestConnection(context.Background(), testAccount())
	if !errors.Is(err, provider.ErrCapabilityNotOpen) {
		t.Fatalf("432 必须映射成能力未开放: %v", err)
	}
}

func TestTestConnectionRequiresCredentials(t *testing.T) {
	err := testClient(t, "https://127.0.0.1:1").TestConnection(context.Background(), provider.Account{})
	if !errors.Is(err, ErrUpstreamConfig) {
		t.Fatalf("缺少凭据必须返回配置错误: %v", err)
	}
}

func TestListPropertiesValidatesLimit(t *testing.T) {
	client := testClient(t, "https://127.0.0.1:1")
	for _, limit := range []int{0, -1, 201} {
		if _, err := client.listProperties(context.Background(), testAccount(), limit); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("limit=%d 应当被拒绝: %v", limit, err)
		}
	}
}

// GetDomain 必须一字不差返回 9 个 key，status 只能落白名单（任务书 3.0-A）。
func TestGetDomainReturnsNineKeys(t *testing.T) {
	server := httptestServer(t, func(f *fakeWangsu) {
		f.handle("GET /cdn/properties/{id}", func(w http.ResponseWriter, r *http.Request) {
			if r.PathValue("id") != "p1" {
				t.Errorf("项目 ID 不对: %s", r.PathValue("id"))
			}
			writeJSON(w, 200, `{"name":"ddyidc-a-example-com","legacyType":"webpro","versions":2,"versionInProduction":2,"latestVersion":2}`)
		})
		f.handle("GET /cdn/properties/{id}/versions/{version}", func(w http.ResponseWriter, r *http.Request) {
			if r.PathValue("version") != "2" {
				t.Errorf("应当读生产版本 2，实际 %s", r.PathValue("version"))
			}
			writeJSON(w, 200, `{"version":2,"configs":{"hostnames":["a.example.com"],"hasBeian":true,`+
				`"origins":[{"name":"o","servers":["1.2.3.4:8080,443"],"supportedProtocol":"both","hostHeader":"a.example.com"}]}}`)
		})
		f.handle("GET /cdn/edgeHostnames", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{"count":1,"edgeHostnames":[{"edgeHostname":"ufnmmi2t8ukfaf.qtlcdn.com","status":"active"}]}`)
		})
	})
	defer server.Close()

	info, err := testClient(t, server.URL).GetDomain(context.Background(), testAccount(), "p1")
	if err != nil {
		t.Fatalf("GetDomain: %v", err)
	}
	want := map[string]string{
		"domain": "a.example.com", "serviceNo": "p1", "cname": "ufnmmi2t8ukfaf.qtlcdn.com",
		"status": statusOnline, "businessType": "web", "region": "mainland",
		"originType": "ip", "originProtocol": "follow", "originHost": "1.2.3.4",
	}
	if len(info) != len(want) {
		t.Fatalf("必须正好返回 9 个 key，实际 %d 个: %v", len(info), info)
	}
	for key, expected := range want {
		actual, ok := info[key]
		if !ok {
			t.Fatalf("缺少 key %q", key)
		}
		if actual != expected {
			t.Fatalf("key %q = %v，期望 %v", key, actual, expected)
		}
	}
}

func TestGetDomainNotFound(t *testing.T) {
	server := httptestServer(t, func(f *fakeWangsu) {
		f.handle("GET /cdn/properties/{id}", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 404, `{"code":"InvalidPropertyId","message":"The specified property ID does not exist."}`)
		})
	})
	defer server.Close()

	_, err := testClient(t, server.URL).GetDomain(context.Background(), testAccount(), "gone")
	if !errors.Is(err, provider.ErrDomainNotFound) {
		t.Fatalf("项目不存在必须返回 ErrDomainNotFound: %v", err)
	}
	if _, err = testClient(t, server.URL).GetDomain(context.Background(), testAccount(), ""); !errors.Is(err, provider.ErrDomainNotFound) {
		t.Fatalf("空 serviceNo 必须返回 ErrDomainNotFound: %v", err)
	}
}

// 部署进行中 → creating（绝不能是 offline，否则 worker 会把域名直接标成 active）。
func TestGetDomainStatusCreatingWhileDeploying(t *testing.T) {
	server := httptestServer(t, func(f *fakeWangsu) {
		f.handle("GET /cdn/properties/{id}", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{"name":"x","legacyType":"webpro","versions":1,"latestVersion":1}`)
		})
		f.handle("GET /cdn/properties/{id}/versions/{version}", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{"version":1,"configs":{"hostnames":["a.example.com"]}}`)
		})
		f.handle("GET /cdn/deploymentTasks", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("propertyId") != "p1" || r.URL.Query().Get("target") != "production" {
				t.Errorf("部署任务查询条件不对: %s", r.URL.RawQuery)
			}
			writeJSON(w, 200, `{"count":1,"deploy":[{"id":"t1","status":"in progress"}]}`)
		})
		f.handle("GET /cdn/edgeHostnames", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{"count":0,"edgeHostnames":[]}`)
		})
	})
	defer server.Close()

	info, err := testClient(t, server.URL).GetDomain(context.Background(), testAccount(), "p1")
	if err != nil {
		t.Fatalf("GetDomain: %v", err)
	}
	if info["status"] != statusCreating {
		t.Fatalf("部署中状态必须是 creating，实际 %v", info["status"])
	}
}

// 卸载完成 → offline（这是删除链路的前置条件）。
func TestGetDomainStatusOfflineAfterUndeploy(t *testing.T) {
	server := httptestServer(t, func(f *fakeWangsu) {
		f.handle("GET /cdn/properties/{id}", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{"name":"x","legacyType":"webpro","versions":1,"latestVersion":1}`)
		})
		f.handle("GET /cdn/properties/{id}/versions/{version}", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{"version":1,"configs":{"hostnames":["a.example.com"]}}`)
		})
		f.handle("GET /cdn/deploymentTasks", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{"count":1,"deploy":[{"id":"t1","status":"succeeded"}]}`)
		})
		f.handle("GET /cdn/deploymentTasks/{id}", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{"id":"t1","status":"succeeded","actions":[{"action":"remove_property","propertyId":"p1","version":"1"}]}`)
		})
		f.handle("GET /cdn/edgeHostnames", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{"count":0,"edgeHostnames":[]}`)
		})
	})
	defer server.Close()

	info, err := testClient(t, server.URL).GetDomain(context.Background(), testAccount(), "p1")
	if err != nil {
		t.Fatalf("GetDomain: %v", err)
	}
	if info["status"] != statusOffline {
		t.Fatalf("卸载完成后状态必须是 offline，实际 %v", info["status"])
	}
}

// AddDomain：建项目 → 提交验证 → 等验证 → 触发部署 → 立刻返回项目 ID。
func TestAddDomainFlow(t *testing.T) {
	created := make(chan string, 1)
	server := httptestServer(t, func(f *fakeWangsu) {
		f.handle("GET /cdn/properties", func(w http.ResponseWriter, r *http.Request) {
			if search := r.URL.Query().Get("search"); search != "^ddyidc-a-example-com" {
				t.Errorf("同名查重必须以 ^ 锚定项目名，实际 %q", search)
			}
			writeJSON(w, 200, `{"count":0,"properties":[]}`)
		})
		f.handle("GET /cdn/hostnames/{hostname}", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{"hostname":"a.example.com","propertyInProduction":null,"propertyInStaging":null}`)
		})
		f.handle("POST /cdn/properties", func(w http.ResponseWriter, r *http.Request) {
			created <- readBody(t, r)
			writeLocation(w, 201, "https://open.chinanetcenter.com/cdn/properties/PID1")
		})
		f.handle("POST /cdn/validations", func(w http.ResponseWriter, r *http.Request) {
			writeLocation(w, 201, "https://open.chinanetcenter.com/cdn/validations/VID1")
		})
		f.handle("GET /cdn/validations/{id}", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{"propertyId":"PID1","version":1,"status":"succeeded"}`)
		})
		f.handle("POST /cdn/deploymentTasks", func(w http.ResponseWriter, r *http.Request) {
			body := readBody(t, r)
			for _, want := range []string{`"deploy_property"`, `"propertyId":"PID1"`, `"target":"production"`, `"version":"1"`} {
				if !strings.Contains(body, want) {
					t.Errorf("部署请求缺少 %s: %s", want, body)
				}
			}
			writeLocation(w, 201, "https://open.chinanetcenter.com/cdn/deploymentTasks/TID1")
		})
	})
	defer server.Close()

	id, err := testClient(t, server.URL).AddDomain(context.Background(), testAccount(), provider.DomainInput{
		Domain: "A.Example.com", BusinessType: "web", Region: "mainland",
		OriginType: "ip", OriginHost: "1.2.3.4", OriginProtocol: "https",
	})
	if err != nil {
		t.Fatalf("AddDomain: %v", err)
	}
	if id != "PID1" {
		t.Fatalf("必须返回项目 ID，实际 %q", id)
	}
	body := <-created
	for _, want := range []string{
		`"name":"ddyidc-a-example-com"`, `"legacyType":"webpro"`,
		`"hostnames":["a.example.com"]`, `"servers":["1.2.3.4"]`,
		`"supportedProtocol":"https"`, `"hasBeian":true`, `"beianContentType":24`,
		`origin_pass ddyidc_origin`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("建项目请求缺少 %s:\n%s", want, body)
		}
	}
}

// 同名项目已存在（上次其实建成功了）→ 直接复用，不再重复建。
func TestAddDomainReusesExistingProperty(t *testing.T) {
	f := newFakeWangsu(t)
	f.handle("GET /cdn/properties", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"count":1,"properties":[{"id":"PID1","name":"ddyidc-a-example-com"}]}`)
	})
	server := f.start()
	defer server.Close()

	id, err := testClient(t, server.URL).AddDomain(context.Background(), testAccount(), provider.DomainInput{
		Domain: "a.example.com", OriginType: "domain", OriginHost: "origin.example.com",
	})
	if err != nil {
		t.Fatalf("AddDomain: %v", err)
	}
	if id != "PID1" {
		t.Fatalf("必须复用已存在的项目，实际 %q", id)
	}
	if n := f.countCall("POST /cdn/properties"); n != 0 {
		t.Fatalf("已经存在同名项目时不许再建，实际调用 %d 次", n)
	}
}

func TestAddDomainRejectsHostnameInUse(t *testing.T) {
	server := httptestServer(t, func(f *fakeWangsu) {
		f.handle("GET /cdn/properties", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{"count":0,"properties":[]}`)
		})
		f.handle("GET /cdn/hostnames/{hostname}", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{"hostname":"a.example.com","propertyInProduction":{"propertyId":"OTHER","version":1}}`)
		})
	})
	defer server.Close()

	_, err := testClient(t, server.URL).AddDomain(context.Background(), testAccount(), provider.DomainInput{
		Domain: "a.example.com", OriginType: "domain", OriginHost: "origin.example.com",
	})
	if !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("域名被占用必须拒绝: %v", err)
	}
}

// RemoveDomain：先卸载（409 PropertyInUse 的前置动作），再删项目。
func TestRemoveDomainUndeploysThenDeletes(t *testing.T) {
	f := newFakeWangsu(t)
	f.handle("GET /cdn/properties/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"name":"x","legacyType":"webpro","versions":3,"versionInProduction":3,"latestVersion":3}`)
	})
	f.handle("POST /cdn/deploymentTasks", func(w http.ResponseWriter, r *http.Request) {
		body := readBody(t, r)
		if !strings.Contains(body, `"remove_property"`) || !strings.Contains(body, `"version":"3"`) {
			t.Errorf("卸载请求不正确: %s", body)
		}
		writeLocation(w, 201, "https://open.chinanetcenter.com/cdn/deploymentTasks/TID9")
	})
	f.handle("GET /cdn/deploymentTasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"id":"TID9","status":"succeeded","actions":[{"action":"remove_property","propertyId":"p1"}]}`)
	})
	f.handle("DELETE /cdn/properties/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})
	server := f.start()
	defer server.Close()

	if err := testClient(t, server.URL).RemoveDomain(context.Background(), testAccount(), "p1"); err != nil {
		t.Fatalf("RemoveDomain: %v", err)
	}
	want := []string{
		"GET /cdn/properties/p1",
		"GET /cdn/deploymentTasks", // 提交前先确认没有在跑的部署任务
		"POST /cdn/deploymentTasks",
		"GET /cdn/deploymentTasks/TID9",
		"DELETE /cdn/properties/p1",
	}
	got := f.recorded()
	if strings.Join(got, " | ") != strings.Join(want, " | ") {
		t.Fatalf("调用顺序不对:\n got: %v\nwant: %v", got, want)
	}
}

func TestRemoveDomainAlreadyGone(t *testing.T) {
	server := httptestServer(t, func(f *fakeWangsu) {
		f.handle("GET /cdn/properties/{id}", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 404, `{"code":"InvalidPropertyId"}`)
		})
	})
	defer server.Close()

	if err := testClient(t, server.URL).RemoveDomain(context.Background(), testAccount(), "gone"); err != nil {
		t.Fatalf("上游已不存在时删除必须幂等成功: %v", err)
	}
}

// 停用 = 卸载生产环境（网宿没有启停按钮），停用后 GetDomain 才会是 offline。
func TestSetDomainEnabledUndeploysAndRedeploys(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		deploy  propertyDetail
		action  string
	}{
		{"停用", false, propertyDetail{Versions: 2, LatestVersion: 2, VersionInProduction: 2}, "remove_property"},
		{"启用", true, propertyDetail{Versions: 2, LatestVersion: 2}, "deploy_property"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeWangsu(t)
			detail := tc.deploy
			f.handle("GET /cdn/properties/{id}", func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write(mustJSON(detail))
			})
			f.handle("POST /cdn/deploymentTasks", func(w http.ResponseWriter, r *http.Request) {
				body := readBody(t, r)
				if !strings.Contains(body, `"`+tc.action+`"`) {
					t.Errorf("部署动作不对: %s", body)
				}
				writeLocation(w, 201, "https://open.chinanetcenter.com/cdn/deploymentTasks/TID5")
			})
			f.handle("GET /cdn/deploymentTasks/{id}", func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, 200, `{"id":"TID5","status":"succeeded"}`)
			})
			server := f.start()
			defer server.Close()

			if err := testClient(t, server.URL).SetDomainEnabled(context.Background(), testAccount(), "p1", tc.enabled); err != nil {
				t.Fatalf("SetDomainEnabled: %v", err)
			}
			if n := f.countCall("POST /cdn/deploymentTasks"); n != 1 {
				t.Fatalf("应当只提交 1 次部署任务，实际 %d", n)
			}
		})
	}
}

func TestSetDomainEnabledIsIdempotent(t *testing.T) {
	f := newFakeWangsu(t)
	f.handle("GET /cdn/properties/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"name":"x","legacyType":"webpro","versions":1,"versionInProduction":1,"latestVersion":1}`)
	})
	server := f.start()
	defer server.Close()

	client := testClient(t, server.URL)
	if err := client.SetDomainEnabled(context.Background(), testAccount(), "p1", true); err != nil {
		t.Fatalf("已经在线时启用必须幂等成功: %v", err)
	}
	if n := f.countCall("POST /cdn/deploymentTasks"); n != 0 {
		t.Fatalf("已经在线时不许重复部署，实际 %d 次", n)
	}
}

// 尚未交付/天然不支持的能力必须显式返回 ErrCapabilityNotOpen，绝不伪造成功（任务书 3 节、硬约束 7）。
func TestCapabilitiesAreNotSimulated(t *testing.T) {
	client := New()
	account := testAccount()
	ctx := context.Background()

	cases := map[string]func() error{
		"GetResourcePackages": func() error { _, err := client.GetResourcePackages(ctx, account); return err },
		"GetLogs": func() error {
			_, err := client.GetLogs(ctx, account, "p1", time.Unix(1767225600, 0), time.Unix(1767229200, 0))
			return err
		},
		"CheckIP": func() error { _, err := client.CheckIP(ctx, account, "1.1.1.1"); return err },
	}
	for name, run := range cases {
		err := run()
		if !errors.Is(err, provider.ErrCapabilityNotOpen) {
			t.Fatalf("%s 未实现时必须返回 ErrCapabilityNotOpen，实际 %v", name, err)
		}
		if errors.Is(err, provider.ErrDomainNotFound) {
			t.Fatalf("%s 不许用 ErrDomainNotFound 冒充能力未开放", name)
		}
	}
}
