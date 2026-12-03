package ai

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeUpstream 校验签名头并返回脚本化响应。
func fakeUpstream(t *testing.T, handler func(w http.ResponseWriter, r *http.Request, body map[string]any)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	signer := NewSigner("AKIDTEST", "SKTESTSECRET")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		want, err := signer.Sign(r.Method, strings.TrimPrefix(r.Host, "http://"), r.URL.Path, r.URL.RawQuery, raw)
		if err != nil {
			t.Errorf("sign: %v", err)
		}
		if got := r.Header.Get("Authorization"); got != want.Headers["Authorization"] {
			t.Errorf("authorization mismatch:\n got %s\nwant %s", got, want.Headers["Authorization"])
		}
		if r.Header.Get("x-cnc-auth-method") != "AKSK" {
			t.Error("missing AKSK header")
		}
		var body map[string]any
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &body)
		}
		handler(w, r, body)
	}))
	t.Cleanup(server.Close)
	return server, &calls
}

func newTestProvider(t *testing.T, baseURL string) *WangsuProvider {
	t.Helper()
	allowLoopback(t, baseURL)
	provider, err := NewWangsuProvider(ProviderOptions{
		BaseURL: baseURL, AccessKey: "AKIDTEST", SecretKey: "SKTESTSECRET", QPS: 100, Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

func TestProviderCreateKeySendsExpectedFields(t *testing.T) {
	var seen map[string]any
	server, calls := fakeUpstream(t, func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		seen = body
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"message":"success","data":{"id":"api-11095"}}`))
	})
	provider := newTestProvider(t, server.URL)
	expires := time.Date(2027, 12, 31, 0, 0, 0, 0, time.UTC)
	enabled := true
	id, err := provider.CreateKey(newTestContext(t), KeySpec{
		Name: "ddy-u10086-k8f2c", ExpiresAt: &expires, IPAllowlist: []string{"1.2.3.4/32"},
		Enabled: &enabled, LLMID: "lj56zx99",
	})
	if err != nil {
		t.Fatal(err)
	}
	if id != "api-11095" {
		t.Fatalf("id: %s", id)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls: %d", calls.Load())
	}
	if seen["name"] != "ddy-u10086-k8f2c" || seen["expiresAt"] != "2027-12-31T00:00:00Z" || seen["llmId"] != "lj56zx99" {
		t.Fatalf("payload: %+v", seen)
	}
	if list, ok := seen["ipAllowlist"].([]any); !ok || len(list) != 1 {
		t.Fatalf("ip allowlist: %+v", seen["ipAllowlist"])
	}
}

func TestProviderGetKeyReturnsPlaintext(t *testing.T) {
	server, _ := fakeUpstream(t, func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		if r.URL.Path != "/api/v2/ai/keys/api-1" {
			t.Errorf("path: %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"code":"0","message":"success","data":{"id":"api-1","key":"tk_abcdefg","enabled":true}}`))
	})
	provider := newTestProvider(t, server.URL)
	key, err := provider.GetKey(newTestContext(t), "api-1")
	if err != nil {
		t.Fatal(err)
	}
	if key.Key != "tk_abcdefg" || key.ID != "api-1" {
		t.Fatalf("detail: %+v", key)
	}
}

func TestProviderConflictMapsToConflict(t *testing.T) {
	server, _ := fakeUpstream(t, func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":35711301,"message":"KEY name is exist"}`))
	})
	provider := newTestProvider(t, server.URL)
	expires := time.Now().Add(24 * time.Hour)
	_, err := provider.CreateKey(newTestContext(t), KeySpec{Name: "dup", ExpiresAt: &expires})
	if err == nil {
		t.Fatal("expected conflict")
	}
	mapped := mapProviderError(err, "上游 Key 创建失败")
	if StatusOf(mapped) != http.StatusConflict {
		t.Fatalf("status: %d", StatusOf(mapped))
	}
}

func TestProviderRetriesOnlyRetryable(t *testing.T) {
	var attempts atomic.Int32
	server, _ := fakeUpstream(t, func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		if attempts.Add(1) < 3 {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"code":35719999,"message":"Internal server error"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"message":"success","data":{"total":0,"list":[]}}`))
	})
	provider := newTestProvider(t, server.URL)
	if _, err := provider.Models(newTestContext(t)); err != nil {
		t.Fatalf("retry should succeed: %v", err)
	}
	if attempts.Load() != 3 {
		t.Fatalf("attempts: %d", attempts.Load())
	}
}

func TestProviderDoesNotRetryClientError(t *testing.T) {
	var attempts atomic.Int32
	server, _ := fakeUpstream(t, func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		attempts.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":35719901,"message":"missing parameter"}`))
	})
	provider := newTestProvider(t, server.URL)
	if _, err := provider.Models(newTestContext(t)); err == nil {
		t.Fatal("expected error")
	}
	if attempts.Load() != 1 {
		t.Fatalf("client errors must not retry: %d", attempts.Load())
	}
}

func TestProviderListKeysSendsPagingQuery(t *testing.T) {
	server, _ := fakeUpstream(t, func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		if r.URL.RawQuery != "page=2&pageSize=100" {
			t.Errorf("query: %s", r.URL.RawQuery)
		}
		// 真机实测：GET 带 body 会 462，必须为空。
		if r.ContentLength > 0 {
			t.Errorf("GET must not carry a body, got content-length %d", r.ContentLength)
		}
		_, _ = w.Write([]byte(`{"code":200,"message":"success","data":{"total":1,"list":[{"id":"api-9","name":"ddy-u1-kdeadbeef","enabled":true}]}}`))
	})
	provider := newTestProvider(t, server.URL)
	rows, total, err := provider.ListKeys(newTestContext(t), 2, 100)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(rows) != 1 || rows[0].ID != "api-9" {
		t.Fatalf("rows: %+v total=%d", rows, total)
	}
}
