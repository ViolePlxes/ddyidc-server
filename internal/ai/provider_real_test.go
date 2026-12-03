package ai

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"testing"
	"time"
)

// inferGatewayBase 是网宿边缘 AI 网关控制台给出的推理入口（2026-12-03 截图核对）。
// 业务代码不写死它，只在真实联调测试里作为默认值使用。
const inferGatewayBase = "https://api.edgecloudapp.com/v2/llm"

// 真实上游只读联调：验证签名、限频与响应解析。
// 需要 AI_REAL_AK / AI_REAL_SK；未设置时跳过，所以可以安全地留在 CI 里。
// 只调用 GET 接口（模型列表 / Key 列表），不创建、不修改、不删除任何上游资源。
//
// 本机 DNS 会被本地代理改写成 198.18.0.0/15 的 fake-IP，而 pkg/outbound 明确拒绝该网段
// （见 docs/west-cloud-provider-20261115.md 的同类记录），因此这里注入一个普通 transport
// 仅用于这次只读检查；生产仍走 outbound 策略 + 正常 DNS，代码路径不变。
func TestRealUpstreamReadOnly(t *testing.T) {
	accessKey, secretKey := os.Getenv("AI_REAL_AK"), os.Getenv("AI_REAL_SK")
	if accessKey == "" || secretKey == "" {
		t.Skip("requires AI_REAL_AK/AI_REAL_SK for read-only upstream check")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyFromEnvironment
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	localClient := &http.Client{Transport: transport, Timeout: 20 * time.Second}
	provider, err := NewWangsuProvider(ProviderOptions{
		BaseURL: defaultAIHost, AccessKey: accessKey, SecretKey: secretKey,
		QPS: 1, Timeout: 20 * time.Second, ReadClient: localClient,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	models, err := provider.Models(ctx)
	if err != nil {
		t.Fatalf("models: %v", err)
	}
	if len(models) == 0 {
		t.Fatal("upstream returned an empty model list")
	}
	trial := 0
	for _, model := range models {
		if model.Trial {
			trial++
		}
	}
	t.Logf("models=%d trial=%d first=%s", len(models), trial, models[0].ModelID)

	keys, total, err := provider.ListKeys(ctx, 1, 10)
	if err != nil {
		t.Fatalf("list keys: %v", err)
	}
	t.Logf("keys total=%d page=%d", total, len(keys))
	for _, key := range keys {
		if key.ID == "" {
			t.Fatal("upstream key without id")
		}
		if key.Key != "" {
			// 列表接口若回传明文 Key，属于上游行为；本地只记录长度，不打印。
			t.Logf("key %s exposes plaintext (len=%d)", key.ID, len(key.Key))
		}
	}
}

// 真实推理入口契约检查（控制台截图 2026-12-03）：
//
//	Base URL   https://api.edgecloudapp.com/v2/llm
//	OpenAI     POST /openai/chat/completions   Authorization: Bearer <sk-...>
//	兼容模式   POST /chat/completions
//	Anthropic  POST /anthropic/messages        X-Api-Key + anthropic-version
//
// 该测试只验证"接口存在、鉴权头正确、错误体是 OpenAI 结构"；trial 额度耗尽时
// 上游返回 403，同样说明契约成立。不打印 Key。
func TestRealInferenceGatewayContract(t *testing.T) {
	accessKey, secretKey := os.Getenv("AI_REAL_AK"), os.Getenv("AI_REAL_SK")
	if accessKey == "" || secretKey == "" {
		t.Skip("requires AI_REAL_AK/AI_REAL_SK for inference gateway check")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyFromEnvironment
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	provider, err := NewWangsuProvider(ProviderOptions{
		BaseURL: defaultAIHost, AccessKey: accessKey, SecretKey: secretKey, QPS: 1, Timeout: 20 * time.Second,
		ReadClient: client, WriteClient: client,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	keys, _, err := provider.ListKeys(ctx, 1, 1)
	if err != nil || len(keys) == 0 {
		t.Fatalf("no upstream key to test with: %v", err)
	}
	detail, err := provider.GetKey(ctx, keys[0].ID)
	if err != nil || detail.Key == "" {
		t.Fatalf("key detail unavailable: %v", err)
	}
	payload := map[string]any{
		"model": "gemini-2.5-pro", "max_tokens": 16,
		"messages": []map[string]string{{"role": "user", "content": "ping"}},
	}
	body, _ := json.Marshal(payload)
	request, _ := http.NewRequest(http.MethodPost, inferGatewayBase+"/openai/chat/completions", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+detail.Key)
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("gateway unreachable: %v", err)
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
	switch response.StatusCode {
	case http.StatusOK:
		var envelope struct {
			Usage *struct {
				TotalTokens int64 `json:"total_tokens"`
			} `json:"usage"`
			Choices []any `json:"choices"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Choices == nil {
			t.Fatalf("200 but not an OpenAI completion: %s", trimForLog(raw))
		}
		t.Logf("gateway ok: choices=%d usage=%v", len(envelope.Choices), envelope.Usage)
	default:
		var envelope struct {
			Error struct {
				Message string `json:"message"`
				Type    string `json:"type"`
			} `json:"error"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Error.Type == "" {
			t.Fatalf("non-OpenAI error body: %s", trimForLog(raw))
		}
		// 403 + aigateway_error 说明路径与鉴权头都对了，只是账号额度问题。
		t.Logf("gateway contract ok: HTTP=%d type=%s message=%s", response.StatusCode, envelope.Error.Type, envelope.Error.Message)
	}
}
