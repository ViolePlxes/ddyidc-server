package wangsu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"ddyidc/internal/cdnsell/provider"
)

// 网宿单账号限频 300 次 / 5 分钟（全账号共享，任务书 6.4）。
// 进程内令牌桶按 1/s + burst 10 留余量：宁可慢，也不撞 435/446 触发账号级限流。
const (
	defaultBaseURL   = "https://open.chinanetcenter.com"
	defaultTimeout   = 30 * time.Second
	defaultQPS       = 1
	defaultBurst     = 10
	defaultAttempts  = 3
	defaultRetryBase = 300 * time.Millisecond
	maxRetryDelay    = 5 * time.Second
	maxResponseBytes = 8 << 20

	// versionCacheTTL：任务书 6.4 要求同一模块 5 分钟内不重复回读。
	versionCacheTTL = 5 * time.Minute
	// 上游任务都是异步的：验证约 20s、部署约 30s（2026-12-08 实测）。
	validatePollInterval = 3 * time.Second
	validateWaitLimit    = 90 * time.Second
	deployPollInterval   = 3 * time.Second
	deployWaitLimit      = 150 * time.Second
)

// Client 是网宿 CDN Pro Provider。命名与 ksyun.Client 对齐：
// type Client struct{} + func New() *Client，由 Service 按上游账号选择实现。
type Client struct {
	baseURL   *url.URL
	http      *http.Client
	limiter   *rate.Limiter
	now       func() time.Time
	attempts  int
	retryBase time.Duration

	cache *versionCache

	// 调度域名（客户 CNAME 目标）是账号级资源，变化极少，缓存一分钟省调用。
	edgeMu   sync.Mutex
	edgeName string
	edgeAt   time.Time
}

func defaultBaseURLValue() *url.URL {
	parsed, err := url.Parse(defaultBaseURL)
	if err != nil || parsed.Host == "" {
		// 编译期常量的兜底分支：解析失败只可能是常量被改坏，退化到最小可用地址而不是 panic。
		return &url.URL{Scheme: "https", Host: "open.chinanetcenter.com"}
	}
	return parsed
}

// Options 是 Provider 的可选配置（任务书 8.1 的 CdnSell.Wangsu 段）。零值 = 生产默认。
// [wangsu] AK/SK 不在这里：密钥只能来自上游账号表（加密入库），绝不允许写进配置文件。
type Options struct {
	BaseURL string
	Timeout time.Duration
	QPS     float64
	Burst   int
}

// NewWithOptions 按配置构造 Provider；BaseURL 非法时返回错误（配置错误必须显式暴露）。
func NewWithOptions(opt Options) (*Client, error) {
	base := defaultBaseURLValue()
	if raw := strings.TrimSpace(opt.BaseURL); raw != "" {
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
			return nil, fmt.Errorf("%w：上游 Base URL 必须是 http(s) 地址", ErrUpstreamConfig)
		}
		base = parsed
	}
	timeout := defaultTimeout
	if opt.Timeout > 0 {
		timeout = opt.Timeout
	}
	qps := float64(defaultQPS)
	if opt.QPS > 0 {
		qps = opt.QPS
	}
	burst := defaultBurst
	if opt.Burst > 0 {
		burst = opt.Burst
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 8
	transport.ResponseHeaderTimeout = 20 * time.Second
	transport.MaxResponseHeaderBytes = 1 << 20
	return &Client{
		baseURL:   base,
		http:      &http.Client{Timeout: timeout, Transport: transport},
		limiter:   rate.NewLimiter(rate.Limit(qps), burst),
		now:       time.Now,
		attempts:  defaultAttempts,
		retryBase: defaultRetryBase,
		cache:     newVersionCache(versionCacheTTL, time.Now),
	}, nil
}

// New 构造生产默认配置的 Provider：生产域名 + 30s 超时 + 1/s 限频。
// 空 Options 只用到编译期常量，不会失败。
func New() *Client {
	client, _ := NewWithOptions(Options{})
	return client
}

// callRequest 是一次上游调用的描述，签名/限频/重试/解码都由 call 统一处理。
type callRequest struct {
	method string
	path   string
	query  url.Values
	body   any
	out    any
	// headers 非空时回传响应头：新建类接口（建项目/建版本/建部署任务/建证书/验证任务）
	// 都是 201 + Location，响应体为空，ID 只能从 Location 里取。
	headers *http.Header
	// at 非空时用这个时间戳签名。上传证书必须用它：私钥加密用的时间戳
	// 必须和 x-cnc-timestamp 完全一致，否则上游返回 400 InvalidKey。
	at *time.Time
	// extra 是额外下发的请求头（不参与签名）。上传证书必须带 Date，
	// 上游是用 Date 的值派生私钥加密密钥的（见 certificate.go）。
	extra map[string]string
}

// call 统一处理：请求体补齐、query 与签名分离、令牌桶、重试、错误映射、JSON 解码。
func (c *Client) call(ctx context.Context, account provider.Account, req callRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(account.AccessKey) == "" || strings.TrimSpace(account.SecretKey) == "" {
		return fmt.Errorf("%w：上游账号 AK/SK 未配置", ErrUpstreamConfig)
	}
	payload, err := requestBody(req.method, req.body)
	if err != nil {
		return err
	}
	rawQuery := ""
	if len(req.query) > 0 {
		rawQuery = req.query.Encode()
	}
	target := *c.baseURL
	target.Path = strings.TrimSuffix(c.baseURL.Path, "/") + req.path
	target.RawQuery = rawQuery
	// 参与签名的 query 与 URL 上的 query 刻意分开：POST 系列签名固定空串，
	// 参数仍然照常放 URL（留作上游日志/调试），这样才不会 462。
	signedQuery := canonicalQuery(req.method, req.query)

	attempts := c.attempts
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if attempt > 1 {
			if waitErr := c.backoff(ctx, attempt); waitErr != nil {
				return waitErr
			}
		}
		if waitErr := c.limiter.Wait(ctx); waitErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("%w：上游调用排队失败", ErrUpstreamUnavailable)
		}
		status, header, raw, sendErr := c.send(ctx, account, req.method, target, signedQuery, payload, req.at, req.extra)
		if sendErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			lastErr = sendErr
			// 网络错误无法确认上游是否已处理，只对幂等请求重试。
			if isIdempotent(req.method) {
				continue
			}
			return lastErr
		}
		if status >= 200 && status < 300 {
			if req.headers != nil {
				*req.headers = header
			}
			return decodeBody(raw, req.out)
		}
		lastErr = mapHTTPError(status, raw)
		if !shouldRetry(status, req.method) {
			return lastErr
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("%w：上游调用失败", ErrUpstreamUnavailable)
	}
	return lastErr
}

func (c *Client) send(ctx context.Context, account provider.Account, method string, target url.URL, signedQuery string, payload []byte, at *time.Time, extra map[string]string) (int, http.Header, []byte, error) {
	clock := c.now
	if clock == nil {
		clock = time.Now
	}
	timestamp := clock()
	if at != nil {
		// 上传证书时调用方会钉住时间戳：私钥加密用的就是它。
		timestamp = *at
	}
	signed, err := signRequest(signInput{
		Method:      method,
		Host:        target.Host,
		URI:         target.Path,
		Query:       signedQuery,
		Body:        payload,
		ContentType: contentTypeJSON,
		Timestamp:   timestamp,
		AccessKey:   account.AccessKey,
		SecretKey:   account.SecretKey,
	})
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%w：%s", ErrUpstreamConfig, err.Error())
	}
	var reader io.Reader
	if len(payload) > 0 {
		reader = bytes.NewReader(payload)
	}
	request, err := http.NewRequestWithContext(ctx, method, target.String(), reader)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%w：上游请求构造失败", ErrUpstreamConfig)
	}
	for key, value := range signed.Headers {
		request.Header.Set(key, value)
	}
	request.Header.Set("Accept", "application/json")
	for key, value := range extra {
		request.Header.Set(key, value)
	}
	response, err := c.http.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, nil, ctx.Err()
		}
		return 0, nil, nil, fmt.Errorf("%w：上游网络不可达", ErrUpstreamUnavailable)
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, nil, ctx.Err()
		}
		return 0, nil, nil, fmt.Errorf("%w：上游响应读取失败", ErrUpstreamUnavailable)
	}
	if len(raw) > maxResponseBytes {
		return 0, nil, nil, fmt.Errorf("%w：上游响应超过大小上限", ErrUpstreamUnavailable)
	}
	return response.StatusCode, response.Header, raw, nil
}

// locationID 从 201 响应的 Location 头里取最后一段（项目ID/版本/任务ID）。
func locationID(header http.Header) string {
	value := strings.TrimSpace(header.Get("Location"))
	if value == "" {
		return ""
	}
	value = strings.TrimSuffix(value, "/")
	if idx := strings.LastIndexByte(value, '/'); idx >= 0 {
		value = value[idx+1:]
	}
	return value
}

// backoff 指数退避，尊重 ctx；attempt 从 2 开始。
func (c *Client) backoff(ctx context.Context, attempt int) error {
	base := c.retryBase
	if base <= 0 {
		base = defaultRetryBase
	}
	delay := base << uint(attempt-2)
	if delay > maxRetryDelay || delay <= 0 {
		delay = maxRetryDelay
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// requestBody 生成实际发送的 body：
//   - [wangsu] 坑2：POST/PUT/PATCH/DELETE 的 body 不能为空，最少传 {}，否则 400；
//   - [wangsu] GET/HEAD 不允许带 body，带 "{}" 会让签名与上游解析对不上（实测 462）。
func requestBody(method string, body any) ([]byte, error) {
	switch method {
	case http.MethodGet, http.MethodHead:
		if body != nil {
			return nil, fmt.Errorf("%w：GET 请求不允许携带 body", ErrInvalidArgument)
		}
		return nil, nil
	}
	if body == nil {
		return []byte("{}"), nil
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("%w：请求体无法序列化", ErrInvalidArgument)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return []byte("{}"), nil
	}
	return raw, nil
}

func decodeBody(raw []byte, out any) error {
	if out == nil {
		return nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		// 声明要解析却拿到空响应，说明结果不可信，按上游异常处理而不是"当作成功"。
		return fmt.Errorf("%w：上游返回空响应", ErrUpstreamUnavailable)
	}
	if err := json.Unmarshal(trimmed, out); err != nil {
		return fmt.Errorf("%w：上游响应无法解析", ErrUpstreamUnavailable)
	}
	return nil
}

func isIdempotent(method string) bool {
	return method == http.MethodGet || method == http.MethodHead
}

// shouldRetry 频次类错误任何方法都可重试（请求未被处理）；
// 5xx/网络错误只对幂等请求重试，避免重复建项目、重复部署。
func shouldRetry(status int, method string) bool {
	if isThrottled(status) {
		return true
	}
	return status >= 500 && isIdempotent(method)
}
