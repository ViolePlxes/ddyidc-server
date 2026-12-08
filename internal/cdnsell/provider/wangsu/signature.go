package wangsu

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 网宿 CDN Pro OpenAPI 鉴权：CNC-HMAC-SHA256（AK/SK）。
// 拼接顺序由上游文档固定（docId 32360），不要"优化"结构，改一个字节就 462。
//
// 实测结论（ops/wangsu_aksk.py 2026-12-05 真机跑通 + 文档样例：
// 规范串 SHA256 = 990b65d70886cbf13eef1a6bffdb695b53ea74e7ab150d77efc64acc464443e0）：
//  1. GET/HEAD 的 QueryString 参与签名，且必须是「解码后」的字符串；
//  2. POST/PUT/PATCH/DELETE 的 QueryString 固定为空串，带 query 参与签名会 462；
//  3. content-type 必须与实际发送的头部完全一致，否则服务端按另一份规范串校验；
//  4. 时间戳与服务端相差超过 5 分钟直接失败，宿主机必须开 NTP。
const (
	signAlgorithm   = "CNC-HMAC-SHA256"
	authMethodAKSK  = "AKSK"
	signedHeaders   = "content-type;host"
	contentTypeJSON = "application/json;charset=utf-8"
)

// signInput 是一次签名所需的全部输入。时间戳由注入的时钟给出，
// 单元测试才能产出可复现的黄金向量。
type signInput struct {
	Method      string
	Host        string
	URI         string
	Query       string
	Body        []byte
	ContentType string
	Timestamp   time.Time
	AccessKey   string
	SecretKey   string
}

type signedRequest struct {
	Headers          map[string]string
	CanonicalRequest string
	StringToSign     string
	Signature        string
}

// signRequest 按文档四段式算签名：
//
//	CanonicalRequest = METHOD \n URI \n Query \n "content-type:<ct>\nhost:<host>\n" \n SignedHeaders \n sha256hex(body)
//	StringToSign     = "CNC-HMAC-SHA256" \n timestamp \n sha256hex(CanonicalRequest)
//	Signature        = hex(HMAC-SHA256(SK, StringToSign))
func signRequest(in signInput) (signedRequest, error) {
	ak := strings.TrimSpace(in.AccessKey)
	sk := strings.TrimSpace(in.SecretKey)
	// 凭据缺失必须失败关闭，绝不发未签名的请求出去试。
	if ak == "" || sk == "" {
		return signedRequest{}, fmt.Errorf("上游账号 AK/SK 未配置")
	}
	if !strings.HasPrefix(in.URI, "/") {
		return signedRequest{}, fmt.Errorf("上游请求路径必须以 / 开头")
	}
	host := strings.ToLower(strings.TrimSpace(in.Host))
	if host == "" {
		return signedRequest{}, fmt.Errorf("上游请求 host 为空")
	}
	method := strings.ToUpper(strings.TrimSpace(in.Method))
	if method == "" {
		return signedRequest{}, fmt.Errorf("上游请求方法为空")
	}
	contentType := in.ContentType
	if strings.TrimSpace(contentType) == "" {
		contentType = contentTypeJSON
	}
	timestamp := strconv.FormatInt(in.Timestamp.Unix(), 10)
	// [wangsu] content-type 与 host 统一转小写、去首尾空格，按 key:value\n 拼接，
	// 且 content-type 必须与真实发送值一致（文档公共参数说明）。
	canonicalHeaders := "content-type:" + strings.ToLower(strings.TrimSpace(contentType)) + "\n" +
		"host:" + host + "\n"
	canonicalRequest := strings.Join([]string{
		method,
		in.URI,
		in.Query,
		canonicalHeaders,
		signedHeaders,
		sha256Hex(in.Body),
	}, "\n")
	stringToSign := strings.Join([]string{signAlgorithm, timestamp, sha256Hex([]byte(canonicalRequest))}, "\n")
	mac := hmac.New(sha256.New, []byte(sk))
	mac.Write([]byte(stringToSign))
	signature := hex.EncodeToString(mac.Sum(nil))
	authorization := fmt.Sprintf("%s Credential=%s, SignedHeaders=%s, Signature=%s",
		signAlgorithm, ak, signedHeaders, signature)
	return signedRequest{
		Headers: map[string]string{
			"x-cnc-accessKey":   ak,
			"x-cnc-timestamp":   timestamp,
			"x-cnc-auth-method": authMethodAKSK,
			"Authorization":     authorization,
			"content-type":      contentType,
		},
		CanonicalRequest: canonicalRequest,
		StringToSign:     stringToSign,
		Signature:        signature,
	}, nil
}

// canonicalQuery 生成参与签名的 query：仅 GET/HEAD 纳入，其余方法固定空串。
// [wangsu] 文档要求用「解码后」的字符串，因此这里按 key 升序拼原文；
// URL 上发送的是 url.Values.Encode() 的转义形式，两者对普通参数完全一致。
func canonicalQuery(method string, values url.Values) string {
	if !strings.EqualFold(method, http.MethodGet) && !strings.EqualFold(method, http.MethodHead) {
		return ""
	}
	if len(values) == 0 {
		return ""
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		items := values[key]
		if len(items) == 0 {
			parts = append(parts, key+"=")
			continue
		}
		for _, item := range items {
			parts = append(parts, key+"="+item)
		}
	}
	return strings.Join(parts, "&")
}

func sha256Hex(payload []byte) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}
