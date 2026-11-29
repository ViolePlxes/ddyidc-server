// Package kkidc implements the reseller contract for 快快云 (kkidc) 弹性云服务器.
//
// The vendor protocol is documented at https://opendocs.kuaikuaicloud.com/web/#/15
// and differs from every other adapter in this tree in three ways:
//
//   - the request body is JSON, the credential travels in an `Identity` header and
//     the signature is md5 over the ASCII-sorted business parameters;
//   - passwords are AES-256-ECB encrypted with the account's 安全密钥, then
//     base64 encoded and url encoded;
//   - identifiers are strings (`kk-…`), not decimal integers;
//   - the account has no sandbox, so every write endpoint charges real money.
//
// Scope and honesty rules for this module:
//
//   - Every endpoint used here is taken from the vendor documentation or from the
//     vendor's own 魔方 plugin (`kky_ecs v1.3.3`). Nothing is guessed; the few
//     endpoints that only exist in the plugin are marked as such.
//   - The vendor publishes no balance endpoint and no callback, so
//     BalanceProvider is not implemented and webhooks are refused instead of
//     accepting unverifiable payloads.
//   - Capability bits are only true for actions this adapter actually performs.
package kkidc

import (
	"context"
	"crypto/aes"
	"crypto/md5" // vendor protocol signature, not password storage.
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"ddyidc/pkg/outbound"
)

// DefaultBaseURL is the only published endpoint; the vendor states plainly that
// no sandbox exists, so the production host is also the test target.
const DefaultBaseURL = "https://ecs-agent-api.kkidc.com"

// callInterval paces one account. Catalogue import fans out over sixteen lines
// and every price is a separate call, so the module keeps a modest spacing.
const callInterval = 200 * time.Millisecond

// requestBudget bounds one call. Procurement and instance actions use their own
// budgets because a charged write must not be abandoned mid-flight.
const requestBudget = 30 * time.Second

// maxBody bounds one upstream response.
const maxBody = 4 << 20

var (
	// ErrCredentials means the account is not configured; no request is sent.
	ErrCredentials = errors.New("服务配置尚未完成，请联系客服")
	// ErrConnection means the request did not produce a usable answer.
	ErrConnection = errors.New("服务连接失败，请稍后重试")
)

// Failure is a well-formed upstream rejection (`code != 200`). It keeps the
// numeric code and the vendor's message so the caller can classify it, but the
// message is never forwarded to a customer or persisted verbatim.
type Failure struct {
	Code int
	Msg  string
}

func (e *Failure) Error() string {
	return "服务拒绝了请求（错误码 " + strconv.Itoa(e.Code) + "）"
}

// StatusError means the endpoint answered with a non-200 HTTP status.
type StatusError struct{ Status int }

func (e *StatusError) Error() string { return "服务返回异常状态" }

// Response is the documented envelope. `msg` and `message` are both in use
// across endpoints, so both keys are read.
type Response struct {
	Code int
	Msg  string
	Data json.RawMessage
}

// Client performs signed JSON calls for one account.
type Client struct {
	BaseURL string
	// Key is the 访问密钥, sent as the Identity header.
	Key string
	// Secret is the 安全密钥, appended to the signature string.
	Secret string
	HTTP   *http.Client
	Now    func() time.Time
	// MinInterval paces calls for one account. Zero disables pacing.
	MinInterval time.Duration

	mu   sync.Mutex
	last time.Time
}

// newClient builds a production client. Charged writes must never be replayed by
// a transparent redirect or a silent connection reuse.
func newClient(key, secret string) *Client {
	h := outbound.NewSingleAttemptClient(35 * time.Second)
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return errors.New("redirect refused") }
	return &Client{BaseURL: DefaultBaseURL, Key: key, Secret: secret, HTTP: h, Now: time.Now}
}

func (c *Client) now() time.Time {
	if c.Now == nil {
		return time.Now()
	}
	return c.Now()
}

// Sign builds the documented signature:
//
//  1. take every business parameter except sign/sign_type, skipping empty and
//     numeric-zero values;
//  2. sort the names in ASCII order;
//  3. join them as k=v with "&" and append "&key=<安全密钥>";
//  4. md5 the whole string and hex-encode it in lower case.
//
// The vendor's own Go demo skips numeric zero, and the live endpoint accepts the
// same rule, so zero values are omitted from the request body as well.
func Sign(params map[string]string, secret string) string {
	keys := make([]string, 0, len(params))
	for name, value := range params {
		if name == "sign" || name == "sign_type" {
			continue
		}
		if value == "" {
			continue
		}
		keys = append(keys, name)
	}
	sort.Strings(keys)
	var b strings.Builder
	for index, name := range keys {
		if index > 0 {
			b.WriteByte('&')
		}
		b.WriteString(name)
		b.WriteByte('=')
		b.WriteString(params[name])
	}
	b.WriteString("&key=")
	b.WriteString(secret)
	sum := md5.Sum([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// putString stores a trimmed value and drops empty ones, matching the vendor's
// "empty values do not participate in the signature" rule.
func putString(params map[string]string, name, value string) {
	if value = strings.TrimSpace(value); value != "" {
		params[name] = value
	}
}

// putInt stores a number and drops zero, matching the vendor's zero rule.
func putInt(params map[string]string, name string, value int) {
	if value != 0 {
		params[name] = strconv.Itoa(value)
	}
}

func (c *Client) pace(ctx context.Context) error {
	if c.MinInterval <= 0 {
		return nil
	}
	c.mu.Lock()
	now := time.Now()
	slot := c.last.Add(c.MinInterval)
	if slot.Before(now) {
		slot = now
	}
	c.last = slot
	c.mu.Unlock()
	if wait := time.Until(slot); wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
	return nil
}

// numericParams are the documented integer parameters. The vendor type-checks
// them: a quoted number is rejected outright (a string "1" for sign_type answers
// "签名类型不能为空！"), while free-form fields such as system_disk_data must stay
// JSON text. The string form still feeds the signature, which is what the vendor's
// own PHP/Go demos concatenate.
var numericParams = map[string]bool{
	"sign_type":            true,
	"line_id":              true,
	"cpu_model_id":         true,
	"net_type_id":          true,
	"bill_method":          true,
	"cpu_num":              true,
	"memory":               true,
	"bandwidth":            true,
	"protect":              true,
	"months":               true,
	"buy_num":              true,
	"mirror_type":          true,
	"install_type":         true,
	"type":                 true,
	"operate":              true,
	"net_type":             true,
	"allocate_vpc_ip":      true,
	"allocate_intranet_ip": true,
	"vpc_id":               true,
	"vpc_subnet_id":        true,
	"include_sell_out":     true,
	"product_type":         true,
	"available_zone_id":    true,
	"cpu":                  true,
}

func isInteger(value string) bool {
	if value == "" {
		return false
	}
	for index, r := range value {
		if r == '-' && index == 0 {
			continue
		}
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// encodeBody renders the signed parameters as the documented JSON shape: integer
// parameters as JSON numbers, everything else as JSON strings. Keys are sorted so
// a captured request can be replayed byte for byte.
func encodeBody(params map[string]string) ([]byte, error) {
	keys := make([]string, 0, len(params))
	for name := range params {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteByte('{')
	for index, name := range keys {
		if index > 0 {
			b.WriteByte(',')
		}
		key, err := json.Marshal(name)
		if err != nil {
			return nil, errors.New("请求参数无法序列化")
		}
		b.Write(key)
		b.WriteByte(':')
		value := params[name]
		if numericParams[name] && isInteger(value) {
			b.WriteString(value)
			continue
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, errors.New("请求参数无法序列化")
		}
		b.Write(encoded)
	}
	b.WriteByte('}')
	return []byte(b.String()), nil
}

// Call signs the business parameters, adds the public parameters and executes one
// POST. The caller sends the parameters at most once: a transport failure is an
// unknown outcome, never a retry token.
func (c *Client) Call(ctx context.Context, path string, params map[string]string) (*Response, error) {
	if strings.TrimSpace(c.Key) == "" || c.Secret == "" {
		return nil, ErrCredentials
	}
	if !validPath(path) {
		return nil, errors.New("服务接口地址无效")
	}
	body := make(map[string]string, len(params)+3)
	for name, value := range params {
		if name == "sign" || name == "sign_type" || name == "request_time" {
			return nil, errors.New("公共参数不可覆盖")
		}
		putString(body, name, value)
	}
	body["request_time"] = c.now().Format("2006-01-02 15:04:05")
	body["sign_type"] = "1"
	body["sign"] = Sign(body, c.Secret)
	raw, err := encodeBody(body)
	if err != nil {
		return nil, err
	}
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if base == "" {
		base = DefaultBaseURL
	}
	if err := c.pace(ctx); err != nil {
		return nil, ErrConnection
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, strings.NewReader(string(raw)))
	if err != nil {
		return nil, ErrConnection
	}
	request.Header.Set("Content-Type", "application/json; charset=utf-8")
	request.Header.Set("Identity", c.Key)
	return c.Do(request)
}

// Do executes a prepared request and decodes the standard envelope.
func (c *Client) Do(request *http.Request) (*Response, error) {
	client := c.HTTP
	if client == nil {
		client = newClient("", "").HTTP
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, ErrConnection
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxBody+1))
	if err != nil || len(raw) > maxBody {
		return nil, ErrConnection
	}
	if response.StatusCode != http.StatusOK {
		return nil, &StatusError{Status: response.StatusCode}
	}
	return decode(raw)
}

// decode parses one envelope. A non-200 code becomes a Failure that keeps the
// vendor message; a malformed body becomes ErrConnection.
func decode(raw []byte) (*Response, error) {
	var wire struct {
		Code    json.Number     `json:"code"`
		Msg     json.RawMessage `json:"msg"`
		Message json.RawMessage `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &wire) != nil {
		return nil, ErrConnection
	}
	code, err := strconv.Atoi(string(wire.Code))
	if err != nil {
		return nil, ErrConnection
	}
	out := &Response{Code: code, Data: wire.Data}
	out.Msg = firstJSONString(wire.Msg, wire.Message)
	if code != 200 {
		return nil, &Failure{Code: code, Msg: out.Msg}
	}
	if len(out.Data) == 0 {
		out.Data = json.RawMessage(`null`)
	}
	return out, nil
}

func firstJSONString(values ...json.RawMessage) string {
	for _, value := range values {
		if len(value) == 0 || string(value) == "null" {
			continue
		}
		var text string
		if json.Unmarshal(value, &text) == nil {
			if trimmed := strings.TrimSpace(text); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

// validPath rejects absolute or traversing paths before they are appended to the
// fixed base URL.
func validPath(path string) bool {
	return strings.HasPrefix(path, "/api/") && !strings.Contains(path, "..") && !strings.HasPrefix(path, "//")
}

// EncryptSecret applies the documented sensitive-field transform:
// AES-256-ECB(安全密钥) -> base64 -> urlencode.
func EncryptSecret(plain, secret string) (string, error) {
	block, err := aes.NewCipher([]byte(secret))
	if err != nil {
		return "", errors.New("安全密钥必须是 32 位字符，无法加密密码")
	}
	data := []byte(plain)
	padding := block.BlockSize() - len(data)%block.BlockSize()
	for i := 0; i < padding; i++ {
		data = append(data, byte(padding))
	}
	encrypted := make([]byte, len(data))
	for start := 0; start < len(data); start += block.BlockSize() {
		block.Encrypt(encrypted[start:start+block.BlockSize()], data[start:start+block.BlockSize()])
	}
	return url.QueryEscape(base64.StdEncoding.EncodeToString(encrypted)), nil
}

// DecryptSecret reverses EncryptSecret. The vendor returns instance passwords in
// exactly this shape, which is why the module can show a readable password.
func DecryptSecret(ciphertext, secret string) (string, error) {
	decoded, err := url.QueryUnescape(strings.TrimSpace(ciphertext))
	if err != nil {
		return "", errors.New("密码密文无法识别，请联系客服重置密码")
	}
	raw, err := base64.StdEncoding.DecodeString(decoded)
	if err != nil || len(raw) == 0 || len(raw)%aes.BlockSize != 0 {
		return "", errors.New("密码密文无法识别，请联系客服重置密码")
	}
	block, err := aes.NewCipher([]byte(secret))
	if err != nil {
		return "", errors.New("安全密钥必须是 32 位字符，无法解密密码")
	}
	plain := make([]byte, len(raw))
	for start := 0; start < len(raw); start += block.BlockSize() {
		block.Decrypt(plain[start:start+block.BlockSize()], raw[start:start+block.BlockSize()])
	}
	padding := int(plain[len(plain)-1])
	if padding <= 0 || padding > aes.BlockSize || padding > len(plain) {
		return "", errors.New("密码密文无法识别，请联系客服重置密码")
	}
	return string(plain[:len(plain)-padding]), nil
}

// ValidPassword enforces the vendor password policy before a charged write:
// 8-30 characters, at least three of upper case, lower case, digit and the
// documented special set.
func ValidPassword(password string) error {
	if len(password) < 8 || len(password) > 30 {
		return errors.New("密码长度必须为 8 到 30 个字符")
	}
	var upper, lower, digit, special bool
	const allowedSpecial = "!@#%^*_+-=[]{},./?"
	for _, r := range password {
		switch {
		case r >= 'A' && r <= 'Z':
			upper = true
		case r >= 'a' && r <= 'z':
			lower = true
		case r >= '0' && r <= '9':
			digit = true
		case strings.ContainsRune(allowedSpecial, r):
			special = true
		default:
			return fmt.Errorf("密码包含不支持的字符：%c", r)
		}
	}
	kinds := 0
	for _, ok := range []bool{upper, lower, digit, special} {
		if ok {
			kinds++
		}
	}
	if kinds < 3 {
		return errors.New("密码必须包含大写字母、小写字母、数字和特殊字符中的任意三种")
	}
	return nil
}

// normalizeBase accepts either the host or the documented API root because
// administrators commonly paste "https://ecs-agent-api.kkidc.com".
func normalizeBase(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultBaseURL, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" {
		return "", errors.New("接口地址必须是 https 地址")
	}
	return parsed.Scheme + "://" + parsed.Host, nil
}

// client returns the configured client or a configuration error. A supplier row
// without credentials is never used to dial upstream.
func (p *Provider) client() (*Client, error) {
	if p.api != nil {
		return p.api, nil
	}
	return nil, ErrCredentials
}

func (p *Provider) baseContext() context.Context {
	if p.instanceContext != nil {
		return p.instanceContext
	}
	return context.Background()
}

func (p *Provider) withTimeout() (context.Context, context.CancelFunc) {
	return context.WithTimeout(p.baseContext(), requestBudget)
}

// call performs one business call and decodes the data object into out.
func (p *Provider) call(ctx context.Context, path string, params map[string]string, out any) error {
	client, err := p.client()
	if err != nil {
		return err
	}
	response, err := client.Call(ctx, path, params)
	if err != nil {
		return translate(err)
	}
	if out == nil {
		return nil
	}
	if len(response.Data) == 0 || string(response.Data) == "null" {
		return errors.New("服务未返回数据，请稍后重试")
	}
	if err := json.Unmarshal(response.Data, out); err != nil {
		return errors.New("服务返回数据异常，请稍后重试")
	}
	return nil
}

// callRaw keeps the transport error intact so procurement can tell a vendor
// refusal from an unknown outcome.
func (p *Provider) callRaw(ctx context.Context, path string, params map[string]string) (*Response, error) {
	client, err := p.client()
	if err != nil {
		return nil, err
	}
	return client.Call(ctx, path, params)
}
