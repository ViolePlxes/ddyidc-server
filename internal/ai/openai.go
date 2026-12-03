package ai

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"ddyidc/internal/shared/logger"
	"github.com/zeromicro/go-zero/core/logx"
)

// OpenAI 兼容入口：/v1/chat/completions、/v1/embeddings、/v1/models。
// 请求/响应面向客户，错误结构按 OpenAI 规范，任何情况下都不透传上游原文。

const maxProxyBody = 4 << 20

func (h *Handler) v1Models(w http.ResponseWriter, r *http.Request) {
	token, ok := bearerToken(r)
	if !ok {
		writeOpenAIError(w, newError(http.StatusUnauthorized, ErrKeyInvalid, "缺少 API Key"))
		return
	}
	if _, _, err := h.service.accountFromToken(r.Context(), token); err != nil {
		writeOpenAIError(w, err)
		return
	}
	settings, err := h.service.LoadSettings(r.Context())
	if err != nil {
		writeOpenAIError(w, err)
		return
	}
	mapping := settings.modelMap()
	if len(mapping) == 0 {
		writeOpenAIError(w, unavailable(ErrNotConfigured, "模型清单尚未配置，请联系管理员"))
		return
	}
	names := make([]string, 0, len(mapping))
	for public := range mapping {
		names = append(names, public)
	}
	data := make([]map[string]any, 0, len(names))
	for _, name := range names {
		data = append(data, map[string]any{"id": name, "object": "model", "owned_by": "ddyidc"})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func (h *Handler) v1Chat(w http.ResponseWriter, r *http.Request) {
	h.relayRequest(w, r, false)
}

func (h *Handler) v1Embeddings(w http.ResponseWriter, r *http.Request) {
	h.relayRequest(w, r, true)
}

// relayRequest 是转发主流程：鉴权 → 额度预检 → 模型映射 → 透传 → 记账。
func (h *Handler) relayRequest(w http.ResponseWriter, r *http.Request, embeddings bool) {
	token, ok := bearerToken(r)
	if !ok {
		writeOpenAIError(w, newError(http.StatusUnauthorized, ErrKeyInvalid, "缺少 API Key"))
		return
	}
	body, ok := readProxyBody(w, r)
	if !ok {
		return
	}
	// request_id 由服务端生成：客户端自带的 X-Request-Id 只进日志，
	// 否则可以复用同一个 id 触发唯一索引而跳过计费。
	req, err := h.service.AuthorizeProxy(r.Context(), token, requestIP(r), "", body)
	if err != nil {
		writeOpenAIError(w, err)
		return
	}
	if embeddings {
		req.Stream = false
	}
	upstreamKey, err := h.service.upstreamKeyValue(req.Key)
	if err != nil {
		writeOpenAIError(w, err)
		return
	}
	upstreamBody, err := rewriteModel(req.Body, req.UpstreamModel)
	if err != nil {
		writeOpenAIError(w, err)
		return
	}
	path := req.Settings.InferPath
	if embeddings {
		path = req.Settings.EmbeddingsPath
	}
	flusher, _ := w.(http.Flusher)
	started := time.Now()
	response, relayErr := h.service.relay.Forward(r.Context(), w, flusher, RelayRequest{
		BaseURL: req.Settings.InferBaseURL, Path: path, UpstreamKey: upstreamKey,
		AuthHeader: req.Settings.InferAuthHeader, AuthPrefix: req.Settings.InferAuthPrefix,
		Body: upstreamBody, Stream: req.Stream, IdleTimeoutMS: req.Settings.StreamIdleTimeoutMS,
	})
	h.settleAndReport(w, r, req, response, relayErr, started)
}

// readProxyBody 读取并限制请求体大小；超限/读取失败时已经写好响应。
func readProxyBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxProxyBody+1))
	if err != nil {
		writeOpenAIError(w, newError(http.StatusBadRequest, ErrInvalidParam, "请求体读取失败"))
		return nil, false
	}
	if len(body) > maxProxyBody {
		writeOpenAIError(w, newError(http.StatusRequestEntityTooLarge, ErrInvalidParam, "请求体超过 4MB 限制"))
		return nil, false
	}
	return body, true
}

// settleAndReport 记账并把转发结果写回客户端；流式已输出时只留日志。
func (h *Handler) settleAndReport(w http.ResponseWriter, r *http.Request, req ProxyRequest,
	response RelayResponse, relayErr error, started time.Time) {
	usage := response.Usage
	if usage.Source == UsageFromNone || usage.Empty() {
		usage = estimateUsage(req.Body, response.CompletionChars)
	}
	status := response.StatusCode
	if relayErr != nil {
		status = StatusOf(relayErr)
	}
	if status == 0 {
		status = http.StatusOK
	}
	// 记账失败不影响已经返回的内容，但必须留下可追踪日志。
	if _, settleErr := h.service.Settle(r.Context(), req, usage, status, response.FirstByteMS,
		int(time.Since(started).Milliseconds())); settleErr != nil {
		logger.Error("ai usage settle failed", logx.Field("requestId", req.RequestID), logx.Field("uid", req.Key.UID))
	}
	if relayErr == nil {
		return
	}
	apiErr := AsAPIError(relayErr)
	if response.Streamed {
		// SSE 已经开始输出，只能在日志里留痕，不能再写错误体。
		logger.Error("ai stream aborted", logx.Field("requestId", req.RequestID), logx.Field("code", apiErr.Code))
		return
	}
	writeOpenAIError(w, relayErr)
}

func bearerToken(r *http.Request) (string, bool) {
	head := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(strings.ToLower(head), "bearer ") {
		return "", false
	}
	token := strings.TrimSpace(head[7:])
	return token, token != ""
}

// rewriteModel 把客户模型名替换成上游模型 ID，其余字段原样保留。
func rewriteModel(body []byte, upstreamModel string) ([]byte, error) {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, newError(http.StatusBadRequest, ErrInvalidParam, "请求体不是合法 JSON")
	}
	encoded, err := json.Marshal(upstreamModel)
	if err != nil {
		return nil, err
	}
	payload["model"] = encoded
	return json.Marshal(payload)
}

func requestIP(r *http.Request) string {
	if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
		parts := strings.Split(forwarded, ",")
		if ip := strings.TrimSpace(parts[0]); ip != "" {
			return ip
		}
	}
	if real := strings.TrimSpace(r.Header.Get("X-Real-Ip")); real != "" {
		return real
	}
	return parseClientIP(r.RemoteAddr)
}

// writeOpenAIError 输出 OpenAI 风格错误体。
func writeOpenAIError(w http.ResponseWriter, err error) {
	apiErr := AsAPIError(err)
	kind := "api_error"
	switch apiErr.Status {
	case http.StatusUnauthorized:
		kind = "authentication_error"
	case http.StatusForbidden:
		kind = "permission_error"
	case http.StatusTooManyRequests:
		kind = "rate_limit_error"
	case http.StatusBadRequest, http.StatusNotFound, http.StatusRequestEntityTooLarge:
		kind = "invalid_request_error"
	}
	writeJSON(w, apiErr.Status, map[string]any{"error": map[string]any{
		"message": apiErr.Message, "type": kind, "code": apiErr.Code, "param": nil,
	}})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
