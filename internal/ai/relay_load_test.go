package ai

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// 转发层压测（本机 loopback）：
//   - 直连上游 vs 经 Relay 转发，各 100 并发流式请求；
//   - 校验每路流都完整收到 20 个 data 块 + [DONE]，没有串流/截断；
//   - 统计首字节（TTFT）分位，验证转发层额外延迟 p95 < 30ms（任务书 12.3）。
//
// 默认跳过，显式开启：AI_LOAD_TEST=1 go test ./internal/ai -run TestRelayLoad -v
func TestRelayLoad(t *testing.T) {
	if os.Getenv("AI_LOAD_TEST") != "1" {
		t.Skip("set AI_LOAD_TEST=1 to run the loopback load test")
	}
	const (
		chunks   = 20
		payload  = `{"model":"m","stream":true,"messages":[{"role":"user","content":"ping"}]}`
		chunkGap = time.Millisecond
	)
	workers := 100
	if raw := os.Getenv("AI_LOAD_STREAMS"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 && parsed <= 2000 {
			workers = parsed
		}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for index := 0; index < chunks; index++ {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			time.Sleep(chunkGap)
		}
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":20,\"total_tokens\":23}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	allowLoopback(t, upstream.URL)

	relay := NewRelay()
	relayServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		flusher, _ := w.(http.Flusher)
		_, _ = relay.Forward(r.Context(), w, flusher, RelayRequest{
			BaseURL: upstream.URL, Path: "/v1/chat/completions", UpstreamKey: "tk_load",
			AuthHeader: "Authorization", AuthPrefix: "Bearer ", Body: body, Stream: true,
		})
	}))
	defer relayServer.Close()

	direct := measureStreams(t, upstream.URL, workers, chunks, payload)
	forwarded := measureStreams(t, relayServer.URL, workers, chunks, payload)

	directP95 := percentile(direct, 0.95)
	relayP95 := percentile(forwarded, 0.95)
	overhead := relayP95 - directP95
	t.Logf("direct TTFT p50=%dms p95=%dms", percentile(direct, 0.50), directP95)
	t.Logf("relay  TTFT p50=%dms p95=%dms", percentile(forwarded, 0.50), relayP95)
	t.Logf("relay overhead p95 = %dms (target < 30ms), streams=%d x chunks=%d", overhead, workers, chunks)
	if overhead >= 30 {
		t.Fatalf("relay p95 overhead too high: %dms", overhead)
	}
}

// measureStreams 并发跑 n 路流式请求，返回每路首字节耗时；任一路不完整即失败。
func measureStreams(t *testing.T, base string, n, chunks int, payload string) []time.Duration {
	t.Helper()
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{MaxConnsPerHost: n * 2}}
	results := make([]time.Duration, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for index := 0; index < n; index++ {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			<-start
			started := time.Now()
			req, _ := http.NewRequest(http.MethodPost, base+"/v1/chat/completions", bytes.NewReader([]byte(payload)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer tk_load")
			resp, err := client.Do(req)
			if err != nil {
				errs[slot] = err
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				errs[slot] = fmt.Errorf("status %d", resp.StatusCode)
				return
			}
			scanner := bufio.NewScanner(resp.Body)
			scanner.Buffer(make([]byte, 0, 4096), 1<<20)
			first := true
			dataLines := 0
			sawDone := false
			for scanner.Scan() {
				line := scanner.Text()
				if first {
					results[slot] = time.Since(started)
					first = false
				}
				if strings.HasPrefix(line, "data:") {
					dataLines++
					if strings.Contains(line, "[DONE]") {
						sawDone = true
					}
				}
			}
			if err := scanner.Err(); err != nil {
				errs[slot] = err
				return
			}
			if dataLines != chunks+2 || !sawDone {
				errs[slot] = fmt.Errorf("incomplete stream: data lines=%d done=%v", dataLines, sawDone)
			}
		}(index)
	}
	close(start)
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatalf("stream failed: %v", err)
		}
	}
	return results
}

func percentile(values []time.Duration, percent float64) int64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]time.Duration(nil), values...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	index := int(float64(len(sorted)-1) * percent)
	return sorted[index].Milliseconds()
}
