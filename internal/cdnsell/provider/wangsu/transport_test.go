package wangsu

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"ddyidc/internal/cdnsell/provider"
)

const (
	testAK = "AKIDTEST"
	testSK = "SKTESTSECRET"
)

var testClock = func() time.Time { return time.Unix(1767225600, 0).UTC() }

func testClient(t *testing.T, baseURL string) *Client {
	t.Helper()
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Host == "" {
		t.Fatalf("测试用 base url 无效: %s", baseURL)
	}
	return &Client{
		baseURL:   parsed,
		http:      &http.Client{Timeout: 5 * time.Second},
		limiter:   rate.NewLimiter(rate.Inf, 1), // 测试里不排队
		now:       testClock,
		attempts:  3,
		retryBase: time.Millisecond,
		cache:     newVersionCache(time.Minute, testClock),
	}
}

// signedRequestGuard 在服务端复算签名：只要客户端签名与"实际发出的方法/路径/query/body/头"
// 有任何一处不一致，这里必然对不上。
func signedRequestGuard(t *testing.T, next http.HandlerFunc) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("读取请求体失败: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if got := r.Header.Get("content-type"); got != contentTypeJSON {
			t.Errorf("content-type 必须是 %q，实际 %q", contentTypeJSON, got)
		}
		if got := r.Header.Get("x-cnc-auth-method"); got != authMethodAKSK {
			t.Errorf("缺少 AKSK 鉴权方式头: %q", got)
		}
		stamp, err := strconv.ParseInt(r.Header.Get("x-cnc-timestamp"), 10, 64)
		if err != nil {
			t.Errorf("时间戳头无效: %q", r.Header.Get("x-cnc-timestamp"))
			w.WriteHeader(http.StatusForbidden)
			return
		}
		expected, err := signRequest(signInput{
			Method:      r.Method,
			Host:        r.Host,
			URI:         r.URL.Path,
			Query:       canonicalQuery(r.Method, r.URL.Query()),
			Body:        body,
			ContentType: contentTypeJSON,
			Timestamp:   time.Unix(stamp, 0).UTC(),
			AccessKey:   testAK,
			SecretKey:   testSK,
		})
		if err != nil {
			t.Errorf("服务端复算签名失败: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if got := r.Header.Get("Authorization"); got != expected.Headers["Authorization"] {
			t.Errorf("签名不一致:\n got: %s\nwant: %s", got, expected.Headers["Authorization"])
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		next(w, r)
	}
}

func TestCallSendsSignedRequest(t *testing.T) {
	var hits int32
	server := httptest.NewServer(signedRequestGuard(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if r.Method != http.MethodGet || r.URL.Path != pathProperties {
			t.Errorf("请求不符合预期: %s %s", r.Method, r.URL.Path)
		}
		if got := r.URL.Query().Get("limit"); got != "20" {
			t.Errorf("limit 参数丢失: %q", got)
		}
		_, _ = w.Write([]byte(`{"count":2,"properties":[{"id":"p1","name":"cs"}]}`))
	}))
	defer server.Close()

	var out propertyList
	err := testClient(t, server.URL).call(context.Background(), provider.Account{AccessKey: testAK, SecretKey: testSK}, callRequest{
		method: http.MethodGet,
		path:   pathProperties,
		query:  url.Values{"limit": {"20"}},
		out:    &out,
	})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if out.Count != 2 || len(out.Properties) != 1 || out.Properties[0].ID != "p1" {
		t.Fatalf("响应解析不对: %+v", out)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("应当只发 1 次请求，实际 %d", got)
	}
}

// [wangsu] 坑2：POST body 不能为空，最少传 {}。
func TestCallPostBodyDefaultsToEmptyJSON(t *testing.T) {
	server := httptest.NewServer(signedRequestGuard(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if string(body) != "{}" {
			t.Errorf("POST 空 body 必须补成 {}，实际 %q", string(body))
		}
		_, _ = w.Write([]byte(`{"id":"p1"}`))
	}))
	defer server.Close()

	var out struct {
		ID string `json:"id"`
	}
	if err := testClient(t, server.URL).call(context.Background(), provider.Account{AccessKey: testAK, SecretKey: testSK}, callRequest{
		method: http.MethodPost,
		path:   pathProperties,
		out:    &out,
	}); err != nil {
		t.Fatalf("call: %v", err)
	}
	if out.ID != "p1" {
		t.Fatalf("响应解析不对: %+v", out)
	}
}

// query 照常放 URL，但非 GET 不纳入签名（守卫用 canonicalQuery 复算即可验证）。
func TestCallPostKeepsQueryInURLButOutOfSignature(t *testing.T) {
	server := httptest.NewServer(signedRequestGuard(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.RawQuery; got != "a=1" {
			t.Errorf("URL 上的 query 应当保留: %q", got)
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	if err := testClient(t, server.URL).call(context.Background(), provider.Account{AccessKey: testAK, SecretKey: testSK}, callRequest{
		method: http.MethodPost,
		path:   pathProperties,
		query:  url.Values{"a": {"1"}},
		out:    &struct{}{},
	}); err != nil {
		t.Fatalf("call: %v", err)
	}
}

func TestCallMapsUpstreamErrorCodes(t *testing.T) {
	cases := []struct {
		name   string
		status int
		code   string
		want   error
	}{
		{"路径不存在", 431, "WPLUS_MatchApiNone", ErrUpstreamConfig},
		{"账号无接口权限", 432, "WPLUS_ApiPrivilegeError", provider.ErrCapabilityNotOpen},
		{"未开程序化访问", 433, "WPLUS_NoProgrammaticAccess", ErrUpstreamConfig},
		{"签名算错", 462, "WPLUS_AuthorizationError", ErrUpstreamConfig},
		{"鉴权失败", 401, "WPLUS_InvalidHTTPAuthHeader", ErrUpstreamConfig},
		{"参数错", 400, "InvalidPurgeTarget", ErrInvalidArgument},
		{"资源不存在", 404, "NotFound", ErrUpstreamNotFound},
		{"上游故障", 503, "WPLUS_SystemError", ErrUpstreamUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				// message 里故意塞一句上游原文，验证它不会出现在错误串里。
				_, _ = w.Write([]byte(`{"code":"` + tc.code + `","message":"the account used is not authenticated using this api"}`))
			}))
			defer server.Close()
			err := testClient(t, server.URL).call(context.Background(), provider.Account{AccessKey: testAK, SecretKey: testSK}, callRequest{
				method: http.MethodGet, path: pathProperties, out: &propertyList{},
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("错误分类不对: %v（期望 %v）", err, tc.want)
			}
			if err == nil {
				t.Fatal("必须返回错误")
			}
			if strings.Contains(err.Error(), "authenticated") {
				t.Fatalf("错误串泄漏了上游 message 原文: %s", err.Error())
			}
			if tc.code != "" && !strings.Contains(err.Error(), sanitizeCode(tc.code)) {
				t.Fatalf("错误串应带上错误码 %s: %s", tc.code, err.Error())
			}
		})
	}
}

func TestCallRetriesIdempotentOnServerError(t *testing.T) {
	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits, 1) < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":"WPLUS_SystemError"}`))
			return
		}
		_, _ = w.Write([]byte(`{"count":0,"properties":[]}`))
	}))
	defer server.Close()

	var out propertyList
	if err := testClient(t, server.URL).call(context.Background(), provider.Account{AccessKey: testAK, SecretKey: testSK}, callRequest{
		method: http.MethodGet, path: pathProperties, out: &out,
	}); err != nil {
		t.Fatalf("重试后应当成功: %v", err)
	}
	if got := atomic.LoadInt32(&hits); got != 3 {
		t.Fatalf("应当重试到第 3 次，实际 %d", got)
	}
}

// 写操作遇到 5xx 不重试：上游可能已经建了资源，重复重放会重复建。
func TestCallDoesNotRetryWriteOnServerError(t *testing.T) {
	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"code":"WPLUS_SystemError"}`))
	}))
	defer server.Close()

	err := testClient(t, server.URL).call(context.Background(), provider.Account{AccessKey: testAK, SecretKey: testSK}, callRequest{
		method: http.MethodPost, path: pathProperties, out: &struct{}{},
	})
	if !errors.Is(err, ErrUpstreamUnavailable) {
		t.Fatalf("错误分类不对: %v", err)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("写操作 5xx 不许重试，实际发了 %d 次", got)
	}
}

// 限频错误说明请求未被处理，写操作也可以重试。
func TestCallRetriesWriteOnThrottle(t *testing.T) {
	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits, 1) == 1 {
			w.WriteHeader(429)
			_, _ = w.Write([]byte(`{"code":"WPLUS_AccountTooFrequence"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	if err := testClient(t, server.URL).call(context.Background(), provider.Account{AccessKey: testAK, SecretKey: testSK}, callRequest{
		method: http.MethodPost, path: pathProperties, out: &struct{}{},
	}); err != nil {
		t.Fatalf("限频后重试应当成功: %v", err)
	}
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Fatalf("应当重试 1 次，实际 %d 次", got)
	}
}

func TestCallRequiresCredentials(t *testing.T) {
	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
	}))
	defer server.Close()

	err := testClient(t, server.URL).call(context.Background(), provider.Account{}, callRequest{
		method: http.MethodGet, path: pathProperties, out: &propertyList{},
	})
	if !errors.Is(err, ErrUpstreamConfig) {
		t.Fatalf("缺少凭据必须返回配置错误: %v", err)
	}
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Fatalf("缺少凭据时不许发请求，实际发了 %d 次", got)
	}
}

func TestCallRespectsCanceledContext(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := testClient(t, server.URL).call(ctx, provider.Account{AccessKey: testAK, SecretKey: testSK}, callRequest{
		method: http.MethodGet, path: pathProperties, out: &propertyList{},
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("ctx 已取消必须直接返回: %v", err)
	}
}

func TestCallRejectsGetBody(t *testing.T) {
	if _, err := requestBody(http.MethodGet, map[string]any{"a": 1}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("GET 带 body 必须报参数错误: %v", err)
	}
	if body, err := requestBody(http.MethodGet, nil); err != nil || len(body) != 0 {
		t.Fatalf("GET 必须不带 body: %q %v", body, err)
	}
	if body, err := requestBody(http.MethodDelete, nil); err != nil || string(body) != "{}" {
		t.Fatalf("DELETE 空 body 必须补 {}: %q %v", body, err)
	}
}

func TestCallEmptyResponseIsNotSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	err := testClient(t, server.URL).call(context.Background(), provider.Account{AccessKey: testAK, SecretKey: testSK}, callRequest{
		method: http.MethodGet, path: pathProperties, out: &propertyList{},
	})
	if !errors.Is(err, ErrUpstreamUnavailable) {
		t.Fatalf("声明要解析却拿到空响应，必须报上游异常: %v", err)
	}
}

func TestNewProductionDefaults(t *testing.T) {
	client := New()
	if client.baseURL.Host != "open.chinanetcenter.com" || client.baseURL.Scheme != "https" {
		t.Fatalf("默认 Base URL 不正确: %s", client.baseURL.String())
	}
	if client.attempts != defaultAttempts {
		t.Fatalf("默认重试次数不正确: %d", client.attempts)
	}
	// 限频 1/s、burst 10：单账号 300 次 / 5 分钟（任务书 6.4）。
	if got := client.limiter.Burst(); got != defaultBurst {
		t.Fatalf("令牌桶 burst 不正确: %d", got)
	}
	if got := client.limiter.Limit(); got != rate.Limit(defaultQPS) {
		t.Fatalf("令牌桶速率不正确: %v", got)
	}
}
