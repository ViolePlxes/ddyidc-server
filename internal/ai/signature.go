package ai

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// 上游 OpenAPI 鉴权：CNC-HMAC-SHA256（AK/SK），算法名与拼接顺序由上游文档固定。
//
// 真机实测（2026-12-03，见 provider_real_test.go），不要"优化"掉：
//  1. GET 必须**不带** body，签名用空串哈希；带 "{}" 会直接 462 签名错误。
//     只有 GET/HEAD 把 QueryString 纳入签名，且必须与 URL 完全一致（含顺序）。
//  2. POST/PUT/DELETE 带不带 body 都能过鉴权；写操作统一补 "{}"，便于服务端解析。
//  3. 必须带 x-cnc-auth-method: AKSK，否则走 BASIC 模式返回 433。
//  4. 时间戳与服务端相差超过 5 分钟直接失败，服务器需 NTP。
//  5. 成功响应码真机是 200（文档示例写 "0"），两种都要认。
const (
	signAlgorithm   = "CNC-HMAC-SHA256"
	authMethodAKSK  = "AKSK"
	signedHeaders   = "content-type;host"
	contentTypeJSON = "application/json;charset=utf-8"
)

// Signer 生成 CNC 签名头。零值不可用，必须用 NewSigner 构造。
type Signer struct {
	AccessKey string
	SecretKey string
	Now       func() time.Time
}

func NewSigner(accessKey, secretKey string) *Signer {
	return &Signer{AccessKey: accessKey, SecretKey: secretKey, Now: time.Now}
}

type signedRequest struct {
	Headers          map[string]string
	CanonicalRequest string
	StringToSign     string
	Signature        string
}

// Sign 计算签名。query 必须与最终 URL 的 RawQuery 完全一致；method 为 POST 时
// query 只参与 URL，不进入 CanonicalRequest。
func (s *Signer) Sign(method, host, uri, query string, body []byte) (signedRequest, error) {
	if s == nil || strings.TrimSpace(s.AccessKey) == "" || strings.TrimSpace(s.SecretKey) == "" {
		return signedRequest{}, fmt.Errorf("ai: 上游 AK/SK 未配置")
	}
	clock := s.Now
	if clock == nil {
		clock = time.Now
	}
	timestamp := strconv.FormatInt(clock().Unix(), 10)
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return signedRequest{}, fmt.Errorf("ai: 上游 host 为空")
	}
	// 只有 GET/HEAD 把 QueryString 纳入签名；其余方法实测必须为空串。
	canonicalQuery := ""
	if strings.EqualFold(method, http.MethodGet) || strings.EqualFold(method, http.MethodHead) {
		canonicalQuery = query
	}
	canonicalHeaders := "content-type:" + contentTypeJSON + "\nhost:" + host + "\n"
	hashedPayload := sha256Hex(body)
	canonicalRequest := strings.Join([]string{
		strings.ToUpper(method), uri, canonicalQuery, canonicalHeaders, signedHeaders, hashedPayload,
	}, "\n")
	stringToSign := strings.Join([]string{signAlgorithm, timestamp, sha256Hex([]byte(canonicalRequest))}, "\n")
	mac := hmac.New(sha256.New, []byte(s.SecretKey))
	mac.Write([]byte(stringToSign))
	signature := hex.EncodeToString(mac.Sum(nil))
	authorization := fmt.Sprintf("%s Credential=%s, SignedHeaders=%s, Signature=%s",
		signAlgorithm, s.AccessKey, signedHeaders, signature)
	return signedRequest{
		Headers: map[string]string{
			"x-cnc-accessKey":   s.AccessKey,
			"x-cnc-timestamp":   timestamp,
			"x-cnc-auth-method": authMethodAKSK,
			"Authorization":     authorization,
			"content-type":      contentTypeJSON,
		},
		CanonicalRequest: canonicalRequest,
		StringToSign:     stringToSign,
		Signature:        signature,
	}, nil
}

func sha256Hex(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}
