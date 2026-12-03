package ai

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"
)

// 金标准向量由独立实现（Python hmac/sha256）算好后固化在测试里，
// 防止有人"优化"签名拼接顺序导致线上 462。
var testHost = strings.TrimPrefix(defaultAIHost, "https://")

func TestSignatureGoldenVector(t *testing.T) {
	clock := func() time.Time { return time.Unix(1767225600, 0).UTC() }
	signer := NewSigner("AKIDTEST", "SKTESTSECRET")
	signer.Now = clock
	signed, err := signer.Sign(http.MethodPost, testHost, "/api/v2/ai/keys", "", []byte(`{"name":"test"}`))
	if err != nil {
		t.Fatal(err)
	}
	const wantSignature = "06fbb742aa0133229f13d57355889e5341015607e18743f40a1c2de51a4765d5"
	if signed.Signature != wantSignature {
		t.Fatalf("signature mismatch: got %s want %s", signed.Signature, wantSignature)
	}
	const wantAuthorization = "CNC-HMAC-SHA256 Credential=AKIDTEST, SignedHeaders=content-type;host, Signature=" + wantSignature
	if signed.Headers["Authorization"] != wantAuthorization {
		t.Fatalf("authorization mismatch: %s", signed.Headers["Authorization"])
	}
	if signed.Headers["x-cnc-auth-method"] != "AKSK" {
		t.Fatal("missing AKSK auth method header")
	}
	if signed.Headers["x-cnc-timestamp"] != "1767225600" {
		t.Fatalf("timestamp: %s", signed.Headers["x-cnc-timestamp"])
	}
}

// POST 的 CanonicalRequest 必须忽略 query（实测参数放 URL，否则 462）。
func TestPostSignatureIgnoresQueryString(t *testing.T) {
	body := []byte(`{"name":"test"}`)
	withQuery, err := NewSigner("AKIDTEST", "SKTESTSECRET").Sign(http.MethodPost,
		defaultAIHost, "/api/v2/ai/quotas", "page=1&pageSize=10", body)
	if err != nil {
		t.Fatal(err)
	}
	withoutQuery, _ := NewSigner("AKIDTEST", "SKTESTSECRET").Sign(http.MethodPost,
		defaultAIHost, "/api/v2/ai/quotas", "", body)
	if withQuery.Signature != withoutQuery.Signature {
		t.Fatal("POST signature must not depend on query string")
	}
	if bytes.Contains([]byte(withQuery.CanonicalRequest), []byte("page=1")) {
		t.Fatal("canonical request leaked query string for POST")
	}
}

// GET 的 query 必须参与签名。
func TestGetSignatureIncludesQueryString(t *testing.T) {
	signer := NewSigner("AKIDTEST", "SKTESTSECRET")
	signer.Now = func() time.Time { return time.Unix(1767225600, 0).UTC() }
	withQuery, _ := signer.Sign(http.MethodGet, testHost, "/api/v2/ai/keys", "page=1&pageSize=100", nil)
	without, _ := signer.Sign(http.MethodGet, testHost, "/api/v2/ai/keys", "", nil)
	if withQuery.Signature == without.Signature {
		t.Fatal("GET signature must depend on query string")
	}
	const want = "daf760ba2e025bd5d8bb176a8c54e504311cb2f7da817bffaeb39f89ada4b471"
	if withQuery.Signature != want {
		t.Fatalf("GET signature mismatch: got %s", withQuery.Signature)
	}
}

func TestSignatureRequiresCredentials(t *testing.T) {
	if _, err := NewSigner("", "").Sign(http.MethodGet, testHost, "/x", "", nil); err == nil {
		t.Fatal("missing credentials must fail closed")
	}
}
