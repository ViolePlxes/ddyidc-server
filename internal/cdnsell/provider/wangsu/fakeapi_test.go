package wangsu

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// httptestServer 起一个带验签的假上游，setup 里按需挂路由。
func httptestServer(t *testing.T, setup func(f *fakeWangsu)) *httptest.Server {
	t.Helper()
	fake := newFakeWangsu(t)
	setup(fake)
	return fake.start()
}

func mustJSON(value any) []byte {
	raw, err := json.Marshal(value)
	if err != nil {
		return []byte("{}")
	}
	return raw
}

// fakeWangsu 是一个可控的网宿 API 假服务：
// 记录调用顺序（断言"有没有发对请求"），并允许每个用例挂自己的路由。
type fakeWangsu struct {
	t          *testing.T
	mu         sync.Mutex
	calls      []string
	mux        *http.ServeMux
	registered map[string]bool
}

func newFakeWangsu(t *testing.T) *fakeWangsu {
	t.Helper()
	return &fakeWangsu{t: t, mux: http.NewServeMux(), registered: make(map[string]bool)}
}

func (f *fakeWangsu) handle(pattern string, handler http.HandlerFunc) {
	f.registered[pattern] = true
	f.mux.HandleFunc(pattern, handler)
}

func (f *fakeWangsu) start() *httptest.Server {
	f.t.Helper()
	// 每个写操作前都会先查一次部署任务列表（上游同一项目只允许一个部署任务），
	// 默认返回"没有任务"，需要的用例自己覆盖。
	if !f.registered["GET /cdn/deploymentTasks"] {
		f.mux.HandleFunc("GET /cdn/deploymentTasks", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{"count":0,"deploy":[]}`)
		})
	}
	recorder := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
		f.mux.ServeHTTP(w, r)
	})
	// 每个请求都先验签：客户端签名、content-type、请求体任何一处不一致都会在这里暴露。
	return httptest.NewServer(signedRequestGuard(f.t, recorder))
}

func (f *fakeWangsu) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.calls))
	copy(out, f.calls)
	return out
}

func (f *fakeWangsu) countCall(want string) int {
	total := 0
	for _, call := range f.recorded() {
		if call == want {
			total++
		}
	}
	return total
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json;charset=utf-8")
	w.WriteHeader(status)
	if body != "" {
		_, _ = io.WriteString(w, body)
	}
}

func writeLocation(w http.ResponseWriter, status int, location string) {
	w.Header().Set("Location", location)
	w.WriteHeader(status)
}

func readBody(t *testing.T, r *http.Request) string {
	t.Helper()
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatalf("读取请求体失败: %v", err)
	}
	return string(raw)
}
