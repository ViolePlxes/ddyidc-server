package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"ddyidc/pkg/outbound"
)

// 网宿边缘 AI 网关 Provider。路径与字段名只允许出现在本文件与 relay.go。
// 文档：wangsu-api-docs/docs/49937..49957.md（2026-11 实测）。
const (
	pathModels    = "/api/v2/ai/models"
	pathKeys      = "/api/v2/ai/keys"
	pathQuotas    = "/api/v2/ai/quotas"
	pathLLMs      = "/api/v2/ai/llms"
	defaultAIHost = "https://open.chinanetcenter.com"
)

type ProviderOptions struct {
	BaseURL     string
	AccessKey   string
	SecretKey   string
	QPS         int
	Timeout     time.Duration
	ReadClient  *http.Client
	WriteClient *http.Client
	Now         func() time.Time
}

type WangsuProvider struct {
	base        *url.URL
	signer      *Signer
	limiter     *upstreamLimiter
	readClient  *http.Client
	writeClient *http.Client
}

// NewUpstreamProvider 是业务层唯一可见的构造入口，避免上层依赖具体的上游实现名。
func NewUpstreamProvider(opt ProviderOptions) (Provider, error) { return NewWangsuProvider(opt) }

func NewWangsuProvider(opt ProviderOptions) (*WangsuProvider, error) {
	base := strings.TrimSpace(opt.BaseURL)
	if base == "" {
		base = defaultAIHost
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("ai: 上游 base url 无效")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, fmt.Errorf("ai: 上游 base url 必须是 http(s)")
	}
	timeout := opt.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	p := &WangsuProvider{
		base:        u,
		signer:      NewSigner(opt.AccessKey, opt.SecretKey),
		limiter:     newUpstreamLimiter(opt.QPS, opt.Now),
		readClient:  opt.ReadClient,
		writeClient: opt.WriteClient,
	}
	if p.readClient == nil {
		p.readClient = outbound.NewClient(timeout)
	}
	if p.writeClient == nil {
		// 创建类调用不得在连接复用时重放，避免重复建 Key / 限额。
		p.writeClient = outbound.NewSingleAttemptClient(timeout)
	}
	p.signer.Now = opt.Now
	if p.signer.Now == nil {
		p.signer.Now = time.Now
	}
	return p, nil
}

func (p *WangsuProvider) Models(ctx context.Context) ([]ModelOption, error) {
	var payload struct {
		Total int           `json:"total"`
		List  []ModelOption `json:"list"`
	}
	if err := p.call(ctx, http.MethodGet, pathModels, "", nil, &payload); err != nil {
		return nil, err
	}
	return payload.List, nil
}

func (p *WangsuProvider) CreateKey(ctx context.Context, spec KeySpec) (string, error) {
	body, err := keyBody(spec, true)
	if err != nil {
		return "", err
	}
	var payload struct {
		ID string `json:"id"`
	}
	if err = p.call(ctx, http.MethodPost, pathKeys, "", body, &payload); err != nil {
		return "", err
	}
	if payload.ID == "" {
		return "", &ProviderError{HTTPStatus: 502, Code: "EMPTY_ID", Message: "上游未返回 Key ID"}
	}
	return payload.ID, nil
}

func (p *WangsuProvider) GetKey(ctx context.Context, keyID string) (UpstreamKey, error) {
	var payload struct {
		ID          string   `json:"id"`
		Name        string   `json:"name"`
		Key         string   `json:"key"`
		GroupID     string   `json:"groupId"`
		ExpiresAt   string   `json:"expiresAt"`
		Enabled     bool     `json:"enabled"`
		IPAllowlist []string `json:"ipAllowlist"`
		LLMID       string   `json:"llmId"`
	}
	if err := p.call(ctx, http.MethodGet, pathKeys+"/"+url.PathEscape(keyID), "", nil, &payload); err != nil {
		return UpstreamKey{}, err
	}
	return UpstreamKey{
		ID: payload.ID, Name: payload.Name, Key: payload.Key, GroupID: payload.GroupID,
		ExpiresAt: payload.ExpiresAt, Enabled: payload.Enabled, IPAllowlist: payload.IPAllowlist, LLMID: payload.LLMID,
	}, nil
}

func (p *WangsuProvider) ListKeys(ctx context.Context, page, pageSize int) ([]UpstreamKey, int, error) {
	query := pageQuery(page, pageSize)
	var payload struct {
		Total int `json:"total"`
		List  []struct {
			ID          string   `json:"id"`
			Name        string   `json:"name"`
			Key         string   `json:"key"`
			GroupID     string   `json:"groupId"`
			ExpiresAt   string   `json:"expiresAt"`
			Enabled     bool     `json:"enabled"`
			IPAllowlist []string `json:"ipAllowlist"`
			LLMID       string   `json:"llmId"`
		} `json:"list"`
	}
	if err := p.call(ctx, http.MethodGet, pathKeys, query, nil, &payload); err != nil {
		return nil, 0, err
	}
	rows := make([]UpstreamKey, 0, len(payload.List))
	for _, item := range payload.List {
		rows = append(rows, UpstreamKey{ID: item.ID, Name: item.Name, Key: item.Key, GroupID: item.GroupID,
			ExpiresAt: item.ExpiresAt, Enabled: item.Enabled, IPAllowlist: item.IPAllowlist, LLMID: item.LLMID})
	}
	return rows, payload.Total, nil
}

func (p *WangsuProvider) UpdateKey(ctx context.Context, keyID string, spec KeySpec) error {
	body, err := keyBody(spec, false)
	if err != nil {
		return err
	}
	return p.call(ctx, http.MethodPut, pathKeys+"/"+url.PathEscape(keyID), "", body, nil)
}

func (p *WangsuProvider) DeleteKey(ctx context.Context, keyID string) error {
	return p.call(ctx, http.MethodDelete, pathKeys+"/"+url.PathEscape(keyID), "", nil, nil)
}

func (p *WangsuProvider) CreateLLM(ctx context.Context, spec LLMSpec) (string, error) {
	if strings.TrimSpace(spec.Name) == "" {
		return "", fmt.Errorf("ai: LLM 名称不能为空")
	}
	body, _ := json.Marshal(map[string]any{"name": spec.Name, "modelIds": spec.ModelIDs})
	var payload struct {
		ID string `json:"id"`
	}
	if err := p.call(ctx, http.MethodPost, pathLLMs, "", body, &payload); err != nil {
		return "", err
	}
	return payload.ID, nil
}

func (p *WangsuProvider) ListLLMs(ctx context.Context) ([]UpstreamLLM, error) {
	var payload struct {
		Total int `json:"total"`
		List  []struct {
			ID       string   `json:"id"`
			Name     string   `json:"name"`
			ModelIDs []string `json:"modelIds"`
		} `json:"list"`
	}
	if err := p.call(ctx, http.MethodGet, pathLLMs, "", nil, &payload); err != nil {
		return nil, err
	}
	rows := make([]UpstreamLLM, 0, len(payload.List))
	for _, item := range payload.List {
		rows = append(rows, UpstreamLLM{ID: item.ID, Name: item.Name, ModelIDs: item.ModelIDs})
	}
	return rows, nil
}

func (p *WangsuProvider) DeleteLLM(ctx context.Context, llmID string) error {
	return p.call(ctx, http.MethodDelete, pathLLMs+"/"+url.PathEscape(llmID), "", nil, nil)
}

func (p *WangsuProvider) CreateQuota(ctx context.Context, spec QuotaSpec) (string, error) {
	if len(spec.Rules) == 0 {
		return "", fmt.Errorf("ai: 限额规则不能为空")
	}
	body, _ := json.Marshal(map[string]any{"type": spec.Type, "targetId": spec.TargetID, "rules": spec.Rules})
	var payload struct {
		ID string `json:"id"`
	}
	if err := p.call(ctx, http.MethodPost, pathQuotas, "", body, &payload); err != nil {
		return "", err
	}
	return payload.ID, nil
}

func (p *WangsuProvider) UpdateQuota(ctx context.Context, quotaID string, rules []QuotaRule) error {
	body, _ := json.Marshal(map[string]any{"rules": rules})
	return p.call(ctx, http.MethodPut, pathQuotas+"/"+url.PathEscape(quotaID), "", body, nil)
}

func (p *WangsuProvider) ListQuotas(ctx context.Context, page, pageSize int) ([]UpstreamQuota, int, error) {
	var payload struct {
		Total int `json:"total"`
		List  []struct {
			ID       string      `json:"id"`
			Type     string      `json:"type"`
			TargetID string      `json:"targetId"`
			Rules    []QuotaRule `json:"rules"`
		} `json:"list"`
	}
	if err := p.call(ctx, http.MethodGet, pathQuotas, pageQuery(page, pageSize), nil, &payload); err != nil {
		return nil, 0, err
	}
	rows := make([]UpstreamQuota, 0, len(payload.List))
	for _, item := range payload.List {
		rows = append(rows, UpstreamQuota{ID: item.ID, Type: item.Type, TargetID: item.TargetID, Rules: item.Rules})
	}
	return rows, payload.Total, nil
}

func (p *WangsuProvider) DeleteQuota(ctx context.Context, quotaID string) error {
	return p.call(ctx, http.MethodDelete, pathQuotas+"/"+url.PathEscape(quotaID), "", nil, nil)
}

func pageQuery(page, pageSize int) string {
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 100
	}
	return "page=" + strconv.Itoa(page) + "&pageSize=" + strconv.Itoa(pageSize)
}

func keyBody(spec KeySpec, creating bool) ([]byte, error) {
	if strings.TrimSpace(spec.Name) == "" {
		return nil, fmt.Errorf("ai: Key 名称不能为空")
	}
	body := map[string]any{"name": strings.TrimSpace(spec.Name)}
	if spec.ExpiresAt != nil {
		body["expiresAt"] = spec.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z")
	} else if creating {
		return nil, fmt.Errorf("ai: 创建 Key 必须给出过期时间")
	}
	if spec.GroupID != "" {
		body["groupId"] = spec.GroupID
	}
	if spec.IPAllowlist != nil {
		body["ipAllowlist"] = spec.IPAllowlist
	}
	if spec.Enabled != nil {
		body["enabled"] = *spec.Enabled
	}
	if spec.LLMID != "" {
		body["llmId"] = spec.LLMID
	}
	return json.Marshal(body)
}

// call 统一处理签名、限速、重试与外壳解析。返回值写入 out（可为 nil）。
func (p *WangsuProvider) call(ctx context.Context, method, path, query string, body []byte, out any) error {
	// 实测（2026-12-03 真机验证）：
	//   - GET 必须不带 body，带 "{}" 会 462；签名用空串哈希；
	//   - POST/PUT/DELETE 带不带 body 都能通过鉴权，写操作统一补 "{}" 便于服务端解析。
	if len(body) == 0 && (method == http.MethodPost || method == http.MethodPut) {
		body = []byte("{}")
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			delay := time.Duration(200*(1<<uint(attempt-1))) * time.Millisecond
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return wrapError(504, ErrUpstreamTimeout, "上游请求超时", ctx.Err())
			case <-timer.C:
			}
		}
		if err := p.limiter.wait(ctx); err != nil {
			return err
		}
		payload, err := p.do(ctx, method, path, query, body)
		p.limiter.observe(err)
		if err == nil {
			if out == nil || len(payload) == 0 || string(payload) == "null" {
				return nil
			}
			if err = json.Unmarshal(payload, out); err != nil {
				return &ProviderError{HTTPStatus: 502, Code: "BAD_PAYLOAD", Message: "上游返回结构无法解析", cause: err}
			}
			return nil
		}
		lastErr = err
		if !retryable(err) {
			return err
		}
	}
	return lastErr
}

func retryable(err error) bool {
	var pe *ProviderError
	if errors.As(err, &pe) {
		return pe.Retryable
	}
	return false
}

func (p *WangsuProvider) do(ctx context.Context, method, path, query string, body []byte) (json.RawMessage, error) {
	target := *p.base
	target.Path = strings.TrimSuffix(p.base.Path, "/") + path
	target.RawQuery = query
	signed, err := p.signer.Sign(method, target.Host, target.Path, query, body)
	if err != nil {
		return nil, &ProviderError{HTTPStatus: 500, Code: "SIGN_FAILED", Message: "上游签名失败", cause: err}
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), bodyReader(body))
	if err != nil {
		return nil, &ProviderError{HTTPStatus: 500, Code: "REQUEST_BUILD", Message: "上游请求构造失败", cause: err}
	}
	for k, v := range signed.Headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Accept", "application/json")
	client := p.readClient
	if method != http.MethodGet {
		client = p.writeClient
	}
	resp, err := client.Do(req)
	if err != nil {
		var pe *ProviderError
		if errors.As(err, &pe) {
			return nil, pe
		}
		return nil, &ProviderError{HTTPStatus: 502, Code: "UPSTREAM_NETWORK", Message: "上游网络不可达", Retryable: true, cause: err}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, &ProviderError{HTTPStatus: 502, Code: "UPSTREAM_READ", Message: "上游响应读取失败", Retryable: true, cause: err}
	}
	var envelope upstreamEnvelope
	_ = json.Unmarshal(raw, &envelope)
	code := envelope.code()
	if resp.StatusCode >= 400 {
		pe := &ProviderError{HTTPStatus: resp.StatusCode, Code: code, Message: "上游返回错误", Retryable: resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests}
		if code == "" {
			pe.Code = "HTTP_" + strconv.Itoa(resp.StatusCode)
		}
		return nil, pe
	}
	if code != "" && !isSuccessCode(code) {
		return nil, &ProviderError{HTTPStatus: 502, Code: code, Message: envelope.Message, Retryable: false}
	}
	return envelope.Data, nil
}

// isSuccessCode 兼容上游两种成功码：文档示例是 "0"/"success"，真机返回 200。
func isSuccessCode(code string) bool {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "0", "200", "success":
		return true
	default:
		return false
	}
}

// bodyReader 让空 body 变成真正的 nil（GET 不带 body 才不会 462）。
func bodyReader(body []byte) io.Reader {
	if len(body) == 0 {
		return nil
	}
	return bytes.NewReader(body)
}
