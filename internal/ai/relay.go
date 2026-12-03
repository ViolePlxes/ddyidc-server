package ai

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"ddyidc/pkg/outbound"
)

// Relay 负责把客户请求按 OpenAI 兼容协议转发到上游推理入口。
//
// 推理入口域名、鉴权头与流式格式在 TASKBOOK 6.5 尚未取得书面答复，因此全部
// 配置化：
//   - InferBaseURL 为空时直接返回 503 AI_RELAY_1001（显式说明，不伪装成功）
//   - InferAuthHeader / InferAuthPrefix 决定上游 Key 的携带方式
//   - 流式响应按 SSE 原样透传，不整体缓冲；仅旁路解析 usage 与增量字符数
type Relay struct {
	streamClient *http.Client
}

// relayTransport 保留平台的出站目标校验（IP/端口/私网拦截），但去掉连接池上限：
// SSE 是一条连接占用整个生成时长，MaxConnsPerHost=16 会把并发压成排队。
type relayTransport struct{ base *http.Transport }

func (t relayTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := outbound.ValidateURL(r.URL.String()); err != nil {
		return nil, err
	}
	return t.base.RoundTrip(r)
}

func NewRelay() *Relay {
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy = nil // 环境代理不得绕过出站校验
	base.DialContext = outbound.DialContext
	base.MaxConnsPerHost = 0 // 0 = 不限制，流式并发不受池上限约束
	base.MaxIdleConns = 1024
	base.MaxIdleConnsPerHost = 128
	base.ResponseHeaderTimeout = 15 * time.Second
	base.MaxResponseHeaderBytes = 1 << 20
	base.IdleConnTimeout = 90 * time.Second
	client := &http.Client{
		Transport: relayTransport{base: base},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			// 推理请求不允许重定向，避免 Key 被带到第三方地址。
			return errors.New("ai: 上游重定向被拒绝")
		},
	}
	return &Relay{streamClient: client}
}

// RelayRequest 是转发所需的全部配置与请求体。
type RelayRequest struct {
	BaseURL       string
	Path          string
	UpstreamKey   string
	AuthHeader    string
	AuthPrefix    string
	Body          []byte
	Stream        bool
	IdleTimeoutMS int
}

// RelayResponse 描述一次转发的可观测结果。
type RelayResponse struct {
	StatusCode      int
	ContentType     string
	Usage           Usage
	FirstByteMS     int
	DurationMS      int
	CompletionChars int
	Streamed        bool
}

// Usage 是计费需要的 token 事实；Source 标明来自上游还是本地估算。
type Usage struct {
	PromptTokens     int64
	CompletionTokens int64
	TotalTokens      int64
	Source           string
}

func (u Usage) Empty() bool {
	return u.PromptTokens == 0 && u.CompletionTokens == 0 && u.TotalTokens == 0
}

// Forward 把请求转发到上游，并把响应逐块写给 w（流式）或整体读回（非流式）。
func (r *Relay) Forward(ctx context.Context, w http.ResponseWriter, flusher http.Flusher, req RelayRequest) (RelayResponse, error) {
	response := RelayResponse{}
	upstreamRequest, idle, err := buildRelayRequest(ctx, req)
	if err != nil {
		return response, err
	}
	// 空闲超时用派生 ctx 实现：超时即取消请求，读循环自然退出。
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	upstreamRequest = upstreamRequest.WithContext(requestCtx)
	watchdog := time.AfterFunc(idle, cancel)
	defer watchdog.Stop()

	started := time.Now()
	httpResponse, err := r.streamClient.Do(upstreamRequest)
	if err != nil {
		return response, relayNetworkError(err)
	}
	defer httpResponse.Body.Close()
	response.StatusCode = httpResponse.StatusCode
	response.ContentType = httpResponse.Header.Get("Content-Type")
	response.FirstByteMS = int(time.Since(started).Milliseconds())
	if httpResponse.StatusCode >= 400 {
		return response, relayUpstreamError(httpResponse)
	}

	if req.Stream && strings.Contains(strings.ToLower(response.ContentType), "text/event-stream") && w != nil {
		response.Streamed = true
		usage, chars, streamErr := r.copyStream(requestCtx, w, flusher, httpResponse.Body)
		response.Usage = usage
		response.CompletionChars = chars
		response.DurationMS = int(time.Since(started).Milliseconds())
		return response, streamErr
	}
	return r.bufferResponse(w, flusher, httpResponse, started, response)
}

// buildRelayRequest 校验入口地址并构造上游请求（含 Key 携带方式）。
func buildRelayRequest(ctx context.Context, req RelayRequest) (*http.Request, time.Duration, error) {
	if strings.TrimSpace(req.BaseURL) == "" {
		return nil, 0, unavailable(ErrNotConfigured, "推理入口尚未配置，请联系管理员")
	}
	target, err := joinRelayURL(req.BaseURL, req.Path)
	if err != nil {
		return nil, 0, unavailable(ErrNotConfigured, "推理入口地址无效")
	}
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(string(req.Body)))
	if err != nil {
		return nil, 0, newError(http.StatusInternalServerError, ErrInternal, "请求构造失败")
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Accept", "text/event-stream, application/json")
	if req.UpstreamKey != "" {
		header := req.AuthHeader
		if header == "" {
			header = "Authorization"
		}
		httpRequest.Header.Set(header, req.AuthPrefix+req.UpstreamKey)
	}
	idle := req.IdleTimeoutMS
	if idle <= 0 {
		idle = 60_000
	}
	return httpRequest, time.Duration(idle) * time.Millisecond, nil
}

// relayNetworkError 把网络错误归一，客户端断开与上游失败分开表达。
func relayNetworkError(err error) error {
	if errors.Is(err, context.Canceled) {
		return wrapError(499, ErrStreamBroken, "客户端已断开", err)
	}
	return wrapError(504, ErrUpstreamTimeout, "上游推理服务响应超时，请稍后重试", err)
}

// relayUpstreamError 读取有限的上游错误体用于日志，返回不含原文的错误。
func relayUpstreamError(httpResponse *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(httpResponse.Body, 4096))
	return wrapError(mapUpstreamStatus(httpResponse.StatusCode), ErrUpstreamFailed,
		"上游推理服务返回错误", errors.New(trimForLog(raw)))
}

// bufferResponse 处理非流式响应：整体读取但限制大小，解析 usage 后写回客户端。
func (r *Relay) bufferResponse(w http.ResponseWriter, flusher http.Flusher, httpResponse *http.Response,
	started time.Time, response RelayResponse) (RelayResponse, error) {
	raw, err := io.ReadAll(io.LimitReader(httpResponse.Body, 8<<20))
	response.DurationMS = int(time.Since(started).Milliseconds())
	if err != nil {
		return response, wrapError(502, ErrUpstreamFailed, "上游响应读取失败", err)
	}
	response.Usage = parseUsageFromJSON(raw)
	response.CompletionChars = completionCharsFromJSON(raw)
	if w != nil {
		w.Header().Set("Content-Type", firstNonEmpty(response.ContentType, "application/json"))
		w.WriteHeader(httpResponse.StatusCode)
		_, _ = w.Write(raw)
		if flusher != nil {
			flusher.Flush()
		}
	}
	return response, nil
}

// copyStream 逐行透传 SSE，并旁路解析 usage 与增量内容字符数。
// 不做任何整体缓冲，首字节立即刷出。
func (r *Relay) copyStream(ctx context.Context, w http.ResponseWriter, flusher http.Flusher,
	body io.Reader) (Usage, int, error) {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if flusher != nil {
		flusher.Flush()
	}
	usage := Usage{Source: UsageFromNone}
	completionChars := 0
	reader := bufio.NewReaderSize(body, 32<<10)
	for {
		if err := ctx.Err(); err != nil {
			return usage, completionChars, wrapError(499, ErrStreamBroken, "流式响应中断", err)
		}
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			if _, werr := w.Write(line); werr != nil {
				return usage, completionChars, wrapError(499, ErrStreamBroken, "客户端写入失败", werr)
			}
			if flusher != nil {
				flusher.Flush()
			}
			if parsed, ok := parseUsageFromSSELine(line); ok {
				usage = parsed
			}
			completionChars += deltaCharsFromSSELine(line)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return usage, completionChars, nil
			}
			return usage, completionChars, wrapError(502, ErrStreamBroken, "上游流式响应中断", err)
		}
	}
}

// parseUsageFromSSELine 解析 `data: {...}` 里的 usage 字段。
func parseUsageFromSSELine(line []byte) (Usage, bool) {
	payload, ok := ssePayload(line)
	if !ok || payload == "[DONE]" {
		return Usage{}, false
	}
	var envelope struct {
		Usage *struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
			TotalTokens      int64 `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal([]byte(payload), &envelope); err != nil || envelope.Usage == nil {
		return Usage{}, false
	}
	return normalizeUsage(envelope.Usage.PromptTokens, envelope.Usage.CompletionTokens, envelope.Usage.TotalTokens, UsageFromUpstream), true
}

// deltaCharsFromSSELine 统计流式增量正文的字符数，用于上游不回传 usage 时估算。
func deltaCharsFromSSELine(line []byte) int {
	payload, ok := ssePayload(line)
	if !ok || payload == "[DONE]" {
		return 0
	}
	var chunk struct {
		Choices []struct {
			Delta struct {
				Content string `json:"content"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
		return 0
	}
	total := 0
	for _, choice := range chunk.Choices {
		total += len([]rune(choice.Delta.Content))
	}
	return total
}

func ssePayload(line []byte) (string, bool) {
	text := strings.TrimSpace(string(line))
	if !strings.HasPrefix(text, "data:") {
		return "", false
	}
	return strings.TrimSpace(strings.TrimPrefix(text, "data:")), true
}

func parseUsageFromJSON(raw []byte) Usage {
	var envelope struct {
		Usage *struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
			TotalTokens      int64 `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Usage == nil {
		return Usage{Source: UsageFromNone}
	}
	return normalizeUsage(envelope.Usage.PromptTokens, envelope.Usage.CompletionTokens, envelope.Usage.TotalTokens, UsageFromUpstream)
}

// completionCharsFromJSON 取非流式响应正文的字符数。
func completionCharsFromJSON(raw []byte) int {
	var envelope struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return 0
	}
	total := 0
	for _, choice := range envelope.Choices {
		total += len([]rune(choice.Message.Content))
	}
	return total
}

func normalizeUsage(prompt, completion, total int64, source string) Usage {
	if total == 0 {
		total = prompt + completion
	}
	if total == 0 {
		return Usage{Source: UsageFromNone}
	}
	return Usage{PromptTokens: prompt, CompletionTokens: completion, TotalTokens: total, Source: source}
}

// estimateUsage 在上游不回传 usage 时按字符数粗估：约 4 字符 ≈ 1 token。
// 结果标记为 estimated，账单里可据此区分，不冒充上游计量。
func estimateUsage(requestBody []byte, completionChars int) Usage {
	prompt := int64(len([]rune(string(requestBody)))/4) + 1
	completion := int64(completionChars/4) + 1
	return normalizeUsage(prompt, completion, 0, UsageFromEstimated)
}

func joinRelayURL(base, path string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errors.New("invalid relay base url")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", errors.New("invalid relay scheme")
	}
	if path == "" {
		path = "/v1/chat/completions"
	}
	u.Path = strings.TrimSuffix(u.Path, "/") + path
	u.RawQuery = ""
	return u.String(), nil
}

func mapUpstreamStatus(status int) int {
	switch {
	case status == http.StatusTooManyRequests:
		return http.StatusTooManyRequests
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return http.StatusBadGateway
	case status >= 500:
		return http.StatusBadGateway
	default:
		return http.StatusBadRequest
	}
}

func trimForLog(raw []byte) string {
	const max = 400
	text := strings.TrimSpace(string(raw))
	if len(text) > max {
		return text[:max]
	}
	return text
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func atoiOr(raw string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return fallback
	}
	return n
}
