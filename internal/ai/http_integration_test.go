package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	schemamode "ddyidc/internal/shared/schema"
	"ddyidc/internal/shared/testenv"
	"ddyidc/pkg/auth"
	"github.com/zeromicro/go-zero/rest"
)

// fakeParser 只做角色与用户 ID 的映射，避免 HTTP 层测试依赖 Redis 会话与平台账号表。
type fakeParser struct{}

func (fakeParser) ParseAccessTokenFor(_ context.Context, kind auth.SessionKind, token string) (*auth.Claims, error) {
	parts := strings.SplitN(token, "-", 2)
	if len(parts) != 2 {
		return nil, errors.New("bad token")
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || id <= 0 {
		return nil, errors.New("bad id")
	}
	switch kind {
	case auth.SessionUser:
		if parts[0] != "customer" {
			return nil, errors.New("role mismatch")
		}
	case auth.SessionAdmin:
		if parts[0] != "admin" {
			return nil, errors.New("role mismatch")
		}
	}
	return &auth.Claims{UserID: id, Username: token, Role: parts[0]}, nil
}

// HTTP 层集成测试：真实 go-zero 路由 + 真实 MySQL，验证鉴权、路径参数、
// envelope 结构与跨客户隔离；跳过条件与 TestAIModuleDatabase 相同。
func TestAIHTTPLayerMySQL(t *testing.T) {
	if os.Getenv("FOUNDATION_MYSQL_SOCKET") == "" {
		t.Skip("requires FOUNDATION_MYSQL_SOCKET isolated database")
	}
	db := testenv.MySQL(t)
	ctx := context.Background()
	if err := db.Exec("CREATE DATABASE IF NOT EXISTS `system` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci").Error; err != nil {
		t.Fatal(err)
	}
	schemamode.EnableMigrations()
	provider := newFakeProvider()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.Local)
	service := NewService(db, Options{
		Key:      []byte("0123456789abcdef0123456789abcdef"),
		Quota:    NewDBQuotaCounter(db),
		Now:      func() time.Time { return now },
		Provider: func(Settings) (Provider, error) { return provider, nil },
	})
	if err := service.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	resetAIState(t, db)
	enabled := true
	ak, sk := "AK-HTTP", "SK-HTTP"
	inferBaseURL := ""
	if _, err := service.SaveSettings(ctx, SettingsPatch{
		Enabled: &enabled, AK: &ak, SK: &sk, InferBaseURL: &inferBaseURL,
		ModelMap: json.RawMessage(`{"gpt-4o-mini":"model_001"}`),
	}); err != nil {
		t.Fatal(err)
	}
	plan, err := service.SavePlan(ctx, 1, "127.0.0.1", PlanInput{
		Name: "HTTP 测试套餐", MonthlyTokens: 1000, Price: Yuan(100), OverPricePer1K: 10_000,
		ModelScope: json.RawMessage(`["model_001"]`),
	})
	if err != nil {
		t.Fatal(err)
	}

	port := freePort(t)
	conf := rest.RestConf{Host: "127.0.0.1", Port: port, Timeout: 10_000}
	conf.Name = "ai-http-test"
	conf.Middlewares = rest.MiddlewaresConf{}
	server := rest.MustNewServer(conf)
	handler := &Handler{service: service, jwt: fakeParser{}}
	handler.register(server)
	go server.Start()
	t.Cleanup(server.Stop)
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	waitForHTTP(t, base, port)

	// 1) 管理端开通客户
	status, body := callJSON(t, http.MethodPost, base+"/admin/v1/ai/accounts", "admin-1", map[string]any{
		"uid": 4001, "planId": plan.ID,
	})
	if status != http.StatusOK {
		t.Fatalf("open account: %d %v", status, body)
	}
	data, _ := body["data"].(map[string]any)
	keyResult, _ := data["key"].(map[string]any)
	plaintext, _ := keyResult["plaintext"].(string)
	if !strings.HasPrefix(plaintext, keyPrefixLiteral) {
		t.Fatalf("plaintext missing: %v", keyResult)
	}

	// 2) 客户读取/创建/停用 Key
	status, body = callJSON(t, http.MethodGet, base+"/api/v1/ai/keys", "customer-4001", nil)
	if status != http.StatusOK {
		t.Fatalf("list keys: %d %v", status, body)
	}
	keys, _ := body["data"].([]any)
	if len(keys) != 1 {
		t.Fatalf("keys: %v", keys)
	}
	status, body = callJSON(t, http.MethodPost, base+"/api/v1/ai/keys", "customer-4001", map[string]any{"name": "second"})
	if status != http.StatusOK {
		t.Fatalf("create key: %d %v", status, body)
	}
	second, _ := body["data"].(map[string]any)
	secondKey, _ := second["key"].(map[string]any)
	secondID, _ := secondKey["id"].(string)
	if _, ok := second["plaintext"].(string); !ok {
		t.Fatal("create key must return one-time plaintext")
	}
	status, body = callJSON(t, http.MethodPut, base+"/api/v1/ai/keys/"+secondID, "customer-4001", map[string]any{"status": 0})
	if status != http.StatusOK {
		t.Fatalf("disable key: %d %v", status, body)
	}
	disabled, _ := body["data"].(map[string]any)
	if value, _ := disabled["status"].(float64); value != 0 {
		t.Fatalf("key status: %v", disabled["status"])
	}

	// 3) 跨客户隔离
	status, body = callJSON(t, http.MethodGet, base+"/api/v1/ai/keys", "customer-9999", nil)
	if status != http.StatusOK {
		t.Fatalf("foreign list: %d %v", status, body)
	}
	if foreign, _ := body["data"].([]any); len(foreign) != 0 {
		t.Fatalf("cross-customer leak: %v", foreign)
	}
	status, _ = callJSON(t, http.MethodPut, base+"/api/v1/ai/keys/"+secondID, "customer-9999", map[string]any{"name": "hijack"})
	if status != http.StatusNotFound {
		t.Fatalf("cross-customer update must be 404, got %d", status)
	}
	status, _ = callJSON(t, http.MethodGet, base+"/admin/v1/ai/accounts", "customer-4001", nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("customer token on admin route must be 401, got %d", status)
	}

	// 4) 管理端设置：AK/SK 只回掩码
	status, body = callJSON(t, http.MethodPut, base+"/admin/v1/ai/settings", "admin-1", map[string]any{"markup": "1.5000"})
	if status != http.StatusOK {
		t.Fatalf("save settings: %d %v", status, body)
	}
	settings, _ := body["data"].(map[string]any)
	if masked, _ := settings["akMasked"].(string); !strings.HasPrefix(masked, "****") {
		t.Fatalf("ak must be masked: %v", settings)
	}
	if markup, _ := settings["markup"].(string); markup != "1.5000" {
		t.Fatalf("markup: %v", markup)
	}
	if _, leaked := settings["ak"]; leaked {
		t.Fatal("plaintext AK leaked in settings response")
	}

	// 5) OpenAI 兼容入口：模型列表可用；推理未配置 → 503，且错误结构是 OpenAI 形状
	status, body = callJSON(t, http.MethodGet, base+"/v1/models", plaintext, nil)
	if status != http.StatusOK {
		t.Fatalf("v1 models: %d %v", status, body)
	}
	models, _ := body["data"].([]any)
	if len(models) != 1 {
		t.Fatalf("models: %v", models)
	}
	status, body = callJSON(t, http.MethodPost, base+"/v1/chat/completions", plaintext, map[string]any{
		"model": "gpt-4o-mini", "messages": []map[string]string{{"role": "user", "content": "ping"}},
	})
	if status != http.StatusServiceUnavailable {
		t.Fatalf("chat without infer url: %d %v", status, body)
	}
	errBody, _ := body["error"].(map[string]any)
	if code, _ := errBody["code"].(string); code != ErrNotConfigured {
		t.Fatalf("error code: %v", errBody)
	}

	// 6) 对账
	status, body = callJSON(t, http.MethodPost, base+"/admin/v1/ai/reconcile", "admin-1", nil)
	if status != http.StatusOK {
		t.Fatalf("reconcile: %d %v", status, body)
	}
	reconcile, _ := body["data"].(map[string]any)
	if value, _ := reconcile["status"].(string); value != "ok" {
		t.Fatalf("reconcile status: %v", reconcile)
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func waitForHTTP(t *testing.T, url string, port int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 200*time.Millisecond)
		if err == nil {
			conn.Close()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("http server did not start: %s", url)
}

func callJSON(t *testing.T, method, url, token string, payload any) (int, map[string]any) {
	t.Helper()
	var reader io.Reader
	if payload != nil {
		encoded, _ := json.Marshal(payload)
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := (&http.Client{Timeout: 5 * time.Second}).Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	body := map[string]any{}
	_ = json.Unmarshal(raw, &body)
	return response.StatusCode, body
}
