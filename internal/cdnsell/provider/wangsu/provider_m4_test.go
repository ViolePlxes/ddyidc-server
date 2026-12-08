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

func TestSubmitRefreshUsesRightFields(t *testing.T) {
	cases := []struct {
		kind     string
		path     string
		url      string
		contains []string
		absent   []string
	}{
		{"url_refresh", "/cdn/purges", "https://a.example.com/x.js", []string{`"fileUrls":["https://a.example.com/x.js"]`, `"action":"invalidate"`, `"target":"production"`}, []string{`"dirUrls"`}},
		{"dir_refresh", "/cdn/purges", "https://a.example.com/static/", []string{`"dirUrls":["https://a.example.com/static/"]`}, []string{`"fileUrls"`}},
		{"url_purge", "/cdn/prefetches", "https://a.example.com/x.js", []string{`"fileList":[{"url":"https://a.example.com/x.js"}]`}, []string{`"fileUrls"`, `"dirUrls"`}},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			var got string
			f := newFakeWangsu(t)
			f.handle("POST "+tc.path, func(w http.ResponseWriter, r *http.Request) {
				got = readBody(t, r)
				writeLocation(w, 201, "https://open.chinanetcenter.com"+tc.path+"/TID1")
			})
			server := f.start()
			defer server.Close()

			id, err := testClient(t, server.URL).SubmitRefresh(context.Background(), testAccount(), tc.kind, []string{tc.url, " "})
			if err != nil {
				t.Fatalf("SubmitRefresh: %v", err)
			}
			if id != "TID1" {
				t.Fatalf("必须返回上游任务 ID，实际 %q", id)
			}
			for _, want := range tc.contains {
				if !strings.Contains(got, want) {
					t.Fatalf("刷新请求缺少 %s: %s", want, got)
				}
			}
			for _, banned := range tc.absent {
				if strings.Contains(got, banned) {
					t.Fatalf("刷新请求不该出现 %s: %s", banned, got)
				}
			}
		})
	}
}

func TestSubmitRefreshRejectsUnknownKind(t *testing.T) {
	_, err := testClient(t, "https://127.0.0.1:1").SubmitRefresh(context.Background(), testAccount(), "file", []string{"https://a.example.com/x.js"})
	if !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("未知刷新类型必须拒绝: %v", err)
	}
	_, err = testClient(t, "https://127.0.0.1:1").SubmitRefresh(context.Background(), testAccount(), "url_refresh", nil)
	if !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("空 URL 必须拒绝: %v", err)
	}
}

// 上游状态必须翻译成 p2_worker 认得的 success/failed/progressing。
func TestGetRefreshProgressTranslatesStatus(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		status string
	}{
		{"全部成功", `{"status":"finished","successRate":100}`, "success"},
		{"部分失败", `{"status":"finished","successRate":75}`, "failed"},
		{"进行中", `{"status":"inprogress","successRate":30}`, "progressing"},
		{"等待中", `{"status":"waiting","successRate":0}`, "progressing"},
		{"失败", `{"status":"failed","successRate":0}`, "failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptestServer(t, func(f *fakeWangsu) {
				f.handle("GET /cdn/purges/{id}", func(w http.ResponseWriter, r *http.Request) {
					writeJSON(w, 200, tc.body)
				})
			})
			defer server.Close()

			out, err := testClient(t, server.URL).GetRefreshProgress(context.Background(), testAccount(), "TID1")
			if err != nil {
				t.Fatalf("GetRefreshProgress: %v", err)
			}
			if out["status"] != tc.status {
				t.Fatalf("状态翻译不对: got %v want %v", out["status"], tc.status)
			}
			if out["taskId"] != "TID1" {
				t.Fatalf("taskId 丢了: %v", out)
			}
		})
	}
}

// purge 查不到就按预取再查一次（两套接口 ID 不互通）。
func TestGetRefreshProgressFallsBackToPrefetch(t *testing.T) {
	server := httptestServer(t, func(f *fakeWangsu) {
		f.handle("GET /cdn/purges/{id}", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 404, `{"code":"InvalidPurgeTaskId"}`)
		})
		f.handle("GET /cdn/prefetches/{id}", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{"status":"finished","successRate":100}`)
		})
	})
	defer server.Close()

	out, err := testClient(t, server.URL).GetRefreshProgress(context.Background(), testAccount(), "PID1")
	if err != nil {
		t.Fatalf("GetRefreshProgress: %v", err)
	}
	if out["status"] != "success" {
		t.Fatalf("预取完成必须是 success: %v", out)
	}
}

// 用量：报表只按域名过滤，返回 MB 需要换算成字节，缺窗口要补零。
func TestGetUsageConvertsAndFillsWindows(t *testing.T) {
	var query string
	server := httptestServer(t, func(f *fakeWangsu) {
		f.handle("POST /cdn/report/vol", func(w http.ResponseWriter, r *http.Request) {
			query = r.URL.RawQuery
			if body := readBody(t, r); !strings.Contains(body, `"hostnames":["a.example.com"]`) {
				t.Errorf("必须按域名过滤: %s", body)
			}
			// 少一个 08:20 的窗口，验证我们会补零
			writeJSON(w, 200, `{"dataName":"edge response volume","dataUnit":"megabytes","dataSeries":[`+
				`{"timestamp":"2026-12-08T08:10:00Z","data":0},`+
				`{"timestamp":"2026-12-08T08:15:00Z","data":0.5},`+
				`{"timestamp":"2026-12-08T08:25:00Z","data":0.25}]}`)
		})
	})
	defer server.Close()

	start := time.Date(2026, 12, 8, 8, 10, 0, 0, time.UTC)
	end := time.Date(2026, 12, 8, 8, 30, 0, 0, time.UTC)
	points, err := testClient(t, server.URL).GetUsage(context.Background(), testAccount(), provider.Domain{
		ServiceNo: "p1", Hostname: "a.example.com",
	}, start, end)
	if err != nil {
		t.Fatalf("GetUsage: %v", err)
	}
	if !strings.Contains(query, "type=fiveminutes") {
		t.Fatalf("粒度参数不对（坑4只允许 fiveminutes/hourly/daily/monthly）: %s", query)
	}
	if len(points) != 4 {
		t.Fatalf("30 分钟应当有 4 个 5 分钟窗口，实际 %d", len(points))
	}
	want := []int64{0, 524288, 0, 262144}
	for i, point := range points {
		if point.Bytes != want[i] {
			t.Fatalf("第 %d 个窗口字节数不对: got %d want %d", i, point.Bytes, want[i])
		}
		if !point.End.Equal(point.Start.Add(5 * time.Minute)) {
			t.Fatalf("窗口长度必须是 5 分钟: %v", point)
		}
	}
}

func TestGetUsageRejectsUnknownUnitAndEmptyHostname(t *testing.T) {
	server := httptestServer(t, func(f *fakeWangsu) {
		f.handle("POST /cdn/report/vol", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{"dataUnit":"gigabits","dataSeries":[]}`)
		})
	})
	defer server.Close()

	client := testClient(t, server.URL)
	start := time.Date(2026, 12, 8, 8, 10, 0, 0, time.UTC)
	if _, err := client.GetUsage(context.Background(), testAccount(), provider.Domain{ServiceNo: "p1"}, start, start.Add(30*time.Minute)); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("缺域名必须拒绝: %v", err)
	}
	if _, err := client.GetUsage(context.Background(), testAccount(), provider.Domain{ServiceNo: "p1", Hostname: "a.example.com"}, start, start.Add(30*time.Minute)); !errors.Is(err, ErrUpstreamUnavailable) {
		t.Fatalf("认不出的单位必须报错，不能按 1 处理: %v", err)
	}
}

// 证书：先上传（或复用）→ 部署证书 → 建新版本绑定 → 部署项目。
func TestDeployCertificateFlow(t *testing.T) {
	f := newFakeWangsu(t)
	f.handle("GET /cdn/certificates", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"count":0,"certificates":[]}`)
	})
	f.handle("POST /cdn/certificates", func(w http.ResponseWriter, r *http.Request) {
		body := readBody(t, r)
		if !strings.Contains(body, `"newVersion"`) || !strings.Contains(body, "BEGIN CERTIFICATE") {
			t.Errorf("证书上传请求体不正确: %s", body)
		}
		// [wangsu] 私钥必须加密后上传，明文 PEM 绝不能出现在请求体里。
		if strings.Contains(body, "BEGIN PRIVATE KEY") {
			t.Errorf("私钥不许明文上传: %s", body)
		}
		writeLocation(w, 201, "https://open.chinanetcenter.com/cdn/certificates/CERT1")
	})
	f.handle("POST /cdn/deploymentTasks", func(w http.ResponseWriter, r *http.Request) {
		body := readBody(t, r)
		switch {
		case strings.Contains(body, `"deploy_cert"`):
			writeLocation(w, 201, "https://open.chinanetcenter.com/cdn/deploymentTasks/CERTTASK")
		case strings.Contains(body, `"deploy_property"`):
			writeLocation(w, 201, "https://open.chinanetcenter.com/cdn/deploymentTasks/PROJTASK")
		default:
			t.Errorf("未知部署动作: %s", body)
			w.WriteHeader(400)
		}
	})
	f.handle("GET /cdn/deploymentTasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"id":"`+r.PathValue("id")+`","status":"succeeded"}`)
	})
	f.handle("GET /cdn/properties/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"name":"x","legacyType":"webpro","versions":1,"latestVersion":1,"versionInProduction":1}`)
	})
	f.handle("GET /cdn/properties/{id}/versions/{version}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"version":1,"configs":{"syntaxVersion":1,"hostnames":["a.example.com"],`+
			`"edgeLogic":"location / {\n\torigin_pass ddyidc_origin;\n}",`+
			`"origins":[{"name":"ddyidc_origin","servers":["1.2.3.4"]}]}}`)
	})
	f.handle("POST /cdn/properties/{id}/versions", func(w http.ResponseWriter, r *http.Request) {
		body := readBody(t, r)
		if !strings.Contains(body, `"tlsCertificateId":"CERT1"`) {
			t.Errorf("新版本没有绑定证书: %s", body)
		}
		writeLocation(w, 201, "https://open.chinanetcenter.com/cdn/properties/p1/versions/2")
	})
	f.handle("POST /cdn/validations", func(w http.ResponseWriter, r *http.Request) {
		writeLocation(w, 201, "https://open.chinanetcenter.com/cdn/validations/VID2")
	})
	f.handle("GET /cdn/validations/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"propertyId":"p1","version":2,"status":"succeeded"}`)
	})
	server := f.start()
	defer server.Close()

	err := testClient(t, server.URL).DeployCertificate(context.Background(), testAccount(), "p1",
		"-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----",
		"-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----")
	if err != nil {
		t.Fatalf("DeployCertificate: %v", err)
	}
	if n := f.countCall("POST /cdn/certificates"); n != 1 {
		t.Fatalf("应当上传 1 次证书，实际 %d", n)
	}
}

// 同一张证书重复部署时按名字复用，不再新建。
func TestDeployCertificateReusesExisting(t *testing.T) {
	certPEM := "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----"
	name := certificateName(certPEM)
	f := newFakeWangsu(t)
	f.handle("GET /cdn/certificates", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"count":1,"certificates":[{"certificateId":"CERT9","name":"`+name+`","latestVersion":3}]}`)
	})
	f.handle("POST /cdn/deploymentTasks", func(w http.ResponseWriter, r *http.Request) {
		writeLocation(w, 201, "https://open.chinanetcenter.com/cdn/deploymentTasks/T1")
	})
	f.handle("GET /cdn/deploymentTasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"status":"succeeded"}`)
	})
	f.handle("GET /cdn/properties/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"name":"x","legacyType":"webpro","versions":1,"latestVersion":1}`)
	})
	f.handle("GET /cdn/properties/{id}/versions/{version}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"version":1,"configs":{"syntaxVersion":1,"hostnames":["a.example.com"],"edgeLogic":"location / { origin_pass o; }","origins":[{"name":"o","servers":["1.2.3.4"]}]}}`)
	})
	f.handle("POST /cdn/properties/{id}/versions", func(w http.ResponseWriter, r *http.Request) {
		writeLocation(w, 201, "https://open.chinanetcenter.com/cdn/properties/p1/versions/2")
	})
	f.handle("POST /cdn/validations", func(w http.ResponseWriter, r *http.Request) {
		writeLocation(w, 201, "https://open.chinanetcenter.com/cdn/validations/V")
	})
	f.handle("GET /cdn/validations/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"status":"succeeded"}`)
	})
	server := f.start()
	defer server.Close()

	if err := testClient(t, server.URL).DeployCertificate(context.Background(), testAccount(), "p1", certPEM, "KEY"); err != nil {
		t.Fatalf("DeployCertificate: %v", err)
	}
	if n := f.countCall("POST /cdn/certificates"); n != 0 {
		t.Fatalf("同名证书必须复用，不许重复上传，实际调用 %d 次", n)
	}
}

// 证书上传接口未开通（432）时必须显式报能力未开放，不能假装成功。
func TestDeployCertificatePrivilegeClosed(t *testing.T) {
	server := httptestServer(t, func(f *fakeWangsu) {
		f.handle("GET /cdn/certificates", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{"count":0,"certificates":[]}`)
		})
		f.handle("POST /cdn/certificates", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 432, `{"code":"WPLUS_ApiPrivilegeError","message":"the account used is not authenticated using this api"}`)
		})
	})
	defer server.Close()

	err := testClient(t, server.URL).DeployCertificate(context.Background(), testAccount(), "p1", "CERT", "KEY")
	if !errors.Is(err, provider.ErrCapabilityNotOpen) {
		t.Fatalf("432 必须映射成能力未开放: %v", err)
	}
}
