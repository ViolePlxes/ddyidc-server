package ai

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseUsageFromSSELine(t *testing.T) {
	line := []byte("data: {\"id\":\"x\",\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":7,\"total_tokens\":18}}\n")
	usage, ok := parseUsageFromSSELine(line)
	if !ok || usage.TotalTokens != 18 || usage.PromptTokens != 11 || usage.Source != UsageFromUpstream {
		t.Fatalf("unexpected usage: %+v ok=%v", usage, ok)
	}
	if _, ok := parseUsageFromSSELine([]byte("data: [DONE]\n")); ok {
		t.Fatal("DONE must not be treated as usage")
	}
	if _, ok := parseUsageFromSSELine([]byte("event: message\n")); ok {
		t.Fatal("non-data line parsed")
	}
}

func TestParseUsageFromJSONAndEstimate(t *testing.T) {
	body := []byte(`{"choices":[{"message":{"content":"你好世界"}}],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}`)
	usage := parseUsageFromJSON(body)
	if usage.TotalTokens != 8 || usage.Source != UsageFromUpstream {
		t.Fatalf("unexpected usage: %+v", usage)
	}
	if chars := completionCharsFromJSON(body); chars != 4 {
		t.Fatalf("completion chars: %d", chars)
	}
	estimated := estimateUsage([]byte(`{"messages":[{"role":"user","content":"12345678"}]}`), 40)
	if estimated.Source != UsageFromEstimated || estimated.TotalTokens == 0 {
		t.Fatalf("estimate failed: %+v", estimated)
	}
	if empty := parseUsageFromJSON([]byte(`{"choices":[]}`)); empty.Source != UsageFromNone {
		t.Fatal("missing usage must be marked none")
	}
}

func TestDeltaCharsFromSSELine(t *testing.T) {
	line := []byte("data: {\"choices\":[{\"delta\":{\"content\":\"abc\"}}]}\n")
	if got := deltaCharsFromSSELine(line); got != 3 {
		t.Fatalf("delta chars: %d", got)
	}
	if got := deltaCharsFromSSELine([]byte("data: [DONE]\n")); got != 0 {
		t.Fatalf("done chars: %d", got)
	}
}

// 流式透传必须逐块写出、捕获 usage，并且不从上游拷贝错误头。
func TestRelayStreamsSSE(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer tk_test" {
			t.Errorf("upstream auth: %q", got)
		}
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("upstream path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2,\"total_tokens\":5}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()
	allowLoopback(t, upstream.URL)

	relay := NewRelay()
	recorder := httptest.NewRecorder()
	resp, err := relay.Forward(newTestContext(t), recorder, recorder, RelayRequest{
		BaseURL: upstream.URL, Path: "/v1/chat/completions", UpstreamKey: "tk_test",
		AuthHeader: "Authorization", AuthPrefix: "Bearer ", Body: []byte(`{"model":"m","stream":true}`), Stream: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Streamed {
		t.Fatal("expected streamed response")
	}
	if resp.Usage.TotalTokens != 5 {
		t.Fatalf("usage: %+v", resp.Usage)
	}
	if !strings.Contains(recorder.Body.String(), "data: [DONE]") {
		t.Fatalf("stream body missing: %s", recorder.Body.String())
	}
	if got := recorder.Header().Get("X-Accel-Buffering"); got != "no" {
		t.Fatal("missing anti-buffering header")
	}
}

func TestRelayRequiresInferURL(t *testing.T) {
	relay := NewRelay()
	_, err := relay.Forward(newTestContext(t), httptest.NewRecorder(), nil, RelayRequest{Stream: true})
	if err == nil || AsAPIError(err).Code != ErrNotConfigured {
		t.Fatalf("expected configuration error, got %v", err)
	}
}

func TestRelayUpstreamErrorIsNotLeaked(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"message":"internal secret detail 42"}`))
	}))
	defer upstream.Close()
	allowLoopback(t, upstream.URL)
	relay := NewRelay()
	recorder := httptest.NewRecorder()
	_, err := relay.Forward(newTestContext(t), recorder, nil, RelayRequest{
		BaseURL: upstream.URL, Path: "/v1/chat/completions", Body: []byte(`{}`),
	})
	apiErr := AsAPIError(err)
	if apiErr == nil || apiErr.Status != http.StatusBadGateway {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(apiErr.Message, "secret") {
		t.Fatal("upstream body leaked to client message")
	}
}
