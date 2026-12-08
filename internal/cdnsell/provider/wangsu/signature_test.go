package wangsu

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// 黄金向量来自两处正交来源，改动签名拼接顺序必须让本文件红：
//  1. 网宿文档 docId 32360 的完整样例（规范串与其中间哈希是权威值）；
//  2. ops/wangsu_aksk.py 独立实现（真机跑通）算出的最终签名。
//
// 文档样例里 SecretKey 写的是占位值 "test"，文档给出的 Signature 与任何真实 SK
// 都不对应，因此最终签名用 Python 参考实现固化；规范串与哈希则与文档逐字节比对。
func TestSignatureDocumentedVector(t *testing.T) {
	signed, err := signRequest(signInput{
		Method:      http.MethodGet,
		Host:        "open-its.chinanetcenter.com",
		URI:         "/api/aksk/test",
		Query:       "test=test&a=a",
		Body:        nil,
		ContentType: "application/json",
		Timestamp:   time.Unix(1631239486, 0).UTC(),
		AccessKey:   "qiVc3ieau1BlosMghhauAHnBcjd2ceqcCC4Z",
		SecretKey:   "test",
	})
	if err != nil {
		t.Fatalf("signRequest: %v", err)
	}
	// 文档 §1「根据以上规则，示例中得到的规范请求串如下」逐字节比对。
	const wantCanonical = "GET\n" +
		"/api/aksk/test\n" +
		"test=test&a=a\n" +
		"content-type:application/json\n" +
		"host:open-its.chinanetcenter.com\n" +
		"\n" +
		"content-type;host\n" +
		"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if signed.CanonicalRequest != wantCanonical {
		t.Fatalf("规范请求串不一致:\n got: %q\nwant: %q", signed.CanonicalRequest, wantCanonical)
	}
	// 文档 §2 给出的 HashedCanonicalRequest。
	const wantHashedCanonical = "990b65d70886cbf13eef1a6bffdb695b53ea74e7ab150d77efc64acc464443e0"
	if got := sha256Hex([]byte(signed.CanonicalRequest)); got != wantHashedCanonical {
		t.Fatalf("规范串哈希不一致: got %s want %s", got, wantHashedCanonical)
	}
	// 文档 §2 的待签名字符串。
	const wantStringToSign = "CNC-HMAC-SHA256\n1631239486\n" + wantHashedCanonical
	if signed.StringToSign != wantStringToSign {
		t.Fatalf("待签名字符串不一致:\n got: %q\nwant: %q", signed.StringToSign, wantStringToSign)
	}
	// 最终签名由独立 Python 实现算出。
	const wantSignature = "5b73ebca11a738be44caa52179af87b4dccac4035fa363ebda4b8328eca3d21f"
	if signed.Signature != wantSignature {
		t.Fatalf("签名不一致: got %s want %s", signed.Signature, wantSignature)
	}
	const wantAuthorization = "CNC-HMAC-SHA256 Credential=qiVc3ieau1BlosMghhauAHnBcjd2ceqcCC4Z, " +
		"SignedHeaders=content-type;host, Signature=" + wantSignature
	if signed.Headers["Authorization"] != wantAuthorization {
		t.Fatalf("Authorization 不一致: %s", signed.Headers["Authorization"])
	}
}

func TestSignatureGoldenGetWithQuery(t *testing.T) {
	signed, err := signRequest(signInput{
		Method:    http.MethodGet,
		Host:      "open.chinanetcenter.com",
		URI:       pathProperties,
		Query:     canonicalQuery(http.MethodGet, url.Values{"limit": {"1"}}),
		Timestamp: time.Unix(1767225600, 0).UTC(),
		AccessKey: "AKIDTEST",
		SecretKey: "SKTESTSECRET",
	})
	if err != nil {
		t.Fatalf("signRequest: %v", err)
	}
	const want = "ead3d80fbe69e49f41eb1a831a718e3d524a54202a1e9dc96d35a334f5727288"
	if signed.Signature != want {
		t.Fatalf("GET 签名不一致: got %s want %s", signed.Signature, want)
	}
	// 默认 content-type 必须与真实发送值一致，且进入规范串的小写形式。
	if signed.Headers["content-type"] != contentTypeJSON {
		t.Fatalf("content-type 头不一致: %s", signed.Headers["content-type"])
	}
	if !strings.Contains(signed.CanonicalRequest, "content-type:"+contentTypeJSON+"\n") {
		t.Fatalf("规范串 content-type 行不一致: %q", signed.CanonicalRequest)
	}
}

func TestSignatureGoldenPostWithBody(t *testing.T) {
	body := []byte(`{"name":"t1-1","description":"tenant:1|domain:example.com"}`)
	signed, err := signRequest(signInput{
		Method:    http.MethodPost,
		Host:      "open.chinanetcenter.com",
		URI:       pathProperties,
		Query:     canonicalQuery(http.MethodPost, url.Values{"a": {"1"}}),
		Body:      body,
		Timestamp: time.Unix(1767225600, 0).UTC(),
		AccessKey: "AKIDTEST",
		SecretKey: "SKTESTSECRET",
	})
	if err != nil {
		t.Fatalf("signRequest: %v", err)
	}
	const want = "a1fcf7957d2014dc3cd7a165456d30a7674dec45a007ab91cbf854d9d2df19e2"
	if signed.Signature != want {
		t.Fatalf("POST 签名不一致: got %s want %s", signed.Signature, want)
	}
	if strings.Contains(signed.CanonicalRequest, "a=1") {
		t.Fatalf("POST 的规范串不许出现 query: %q", signed.CanonicalRequest)
	}
	if !strings.Contains(signed.CanonicalRequest, sha256Hex(body)) {
		t.Fatalf("POST 的规范串未包含 body 哈希")
	}
}

// GET 的 query 必须参与签名，且按 key 升序、值用解码后的原文。
func TestSignatureGetQueryParticipates(t *testing.T) {
	values := url.Values{"search": {"example.com"}, "limit": {"20"}}
	if got := canonicalQuery(http.MethodGet, values); got != "limit=20&search=example.com" {
		t.Fatalf("规范 query 顺序/内容不对: %s", got)
	}
	signed, err := signRequest(signInput{
		Method:    http.MethodGet,
		Host:      "open.chinanetcenter.com",
		URI:       pathProperties,
		Query:     canonicalQuery(http.MethodGet, values),
		Timestamp: time.Unix(1767225600, 0).UTC(),
		AccessKey: "AKIDTEST",
		SecretKey: "SKTESTSECRET",
	})
	if err != nil {
		t.Fatalf("signRequest: %v", err)
	}
	const want = "80ce3e03b03a7ef417975ec40a86fad5703f1f91625e29a007803d233498deb6"
	if signed.Signature != want {
		t.Fatalf("GET 带 query 签名不一致: got %s want %s", signed.Signature, want)
	}
}

// 非幂等方法一律不把 query 纳入签名（坑1：带 query 参与签名返回 462）。
func TestSignatureNonGetIgnoresQuery(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if got := canonicalQuery(method, url.Values{"page": {"2"}}); got != "" {
			t.Fatalf("%s 的规范 query 必须为空串，实际 %q", method, got)
		}
	}
	if got := canonicalQuery(http.MethodHead, url.Values{"limit": {"1"}}); got != "limit=1" {
		t.Fatalf("HEAD 的 query 应参与签名，实际 %q", got)
	}
}

// 文档要求签名用解码后的 query；URL 上仍发送转义形式。
func TestSignatureCanonicalQueryIsDecoded(t *testing.T) {
	values := url.Values{"search": {"a b"}}
	if got := canonicalQuery(http.MethodGet, values); got != "search=a b" {
		t.Fatalf("规范 query 必须是解码后的原文: %q", got)
	}
	if got := values.Encode(); got != "search=a+b" {
		t.Fatalf("URL query 必须是转义形式: %q", got)
	}
}

func TestSignatureRequiresCredentials(t *testing.T) {
	for _, in := range []signInput{
		{Method: http.MethodGet, Host: "open.chinanetcenter.com", URI: "/cdn/properties", Timestamp: time.Unix(1, 0), SecretKey: "sk"},
		{Method: http.MethodGet, Host: "open.chinanetcenter.com", URI: "/cdn/properties", Timestamp: time.Unix(1, 0), AccessKey: "ak"},
	} {
		if _, err := signRequest(in); err == nil {
			t.Fatalf("缺少 AK/SK 必须失败关闭: %+v", in)
		}
	}
}

func TestSignatureRejectsInvalidInput(t *testing.T) {
	base := signInput{
		Method: http.MethodGet, Host: "open.chinanetcenter.com", URI: "/cdn/properties",
		Timestamp: time.Unix(1767225600, 0).UTC(), AccessKey: "ak", SecretKey: "sk",
	}
	bad := base
	bad.URI = "cdn/properties"
	if _, err := signRequest(bad); err == nil {
		t.Fatal("URI 未以 / 开头必须报错")
	}
	bad = base
	bad.Host = " "
	if _, err := signRequest(bad); err == nil {
		t.Fatal("host 为空必须报错")
	}
	bad = base
	bad.Method = ""
	if _, err := signRequest(bad); err == nil {
		t.Fatal("method 为空必须报错")
	}
}

func TestSignatureTimestampSeconds(t *testing.T) {
	signed, err := signRequest(signInput{
		Method: http.MethodGet, Host: "open.chinanetcenter.com", URI: pathProperties,
		Timestamp: time.Unix(1767225600, 0).In(time.FixedZone("Asia/Shanghai", 8*3600)),
		AccessKey: "AKIDTEST", SecretKey: "SKTESTSECRET",
	})
	if err != nil {
		t.Fatalf("signRequest: %v", err)
	}
	// 时间戳固定为 unix 秒，与时区无关；与服务器差 >5 分钟直接失败。
	if signed.Headers["x-cnc-timestamp"] != "1767225600" {
		t.Fatalf("时间戳必须是 unix 秒: %s", signed.Headers["x-cnc-timestamp"])
	}
	if signed.Headers["x-cnc-auth-method"] != "AKSK" {
		t.Fatalf("必须带 AKSK 鉴权方式头，否则走 BASIC 模式返回 433")
	}
	if signed.Headers["x-cnc-accessKey"] != "AKIDTEST" {
		t.Fatalf("accessKey 头不正确: %s", signed.Headers["x-cnc-accessKey"])
	}
}
