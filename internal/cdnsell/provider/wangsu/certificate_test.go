package wangsu

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"ddyidc/internal/cdnsell/provider"
)

// 黄金向量由独立 Python 实现（hmac+sha256+cryptography AES-CBC）算出：
// apiKey=test-api-key，时间戳 1796726588（Tue, 08 Dec 2026 10:43:08 GMT）。
func TestEncryptPrivateKeyGolden(t *testing.T) {
	const pem = "-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----"
	got, err := encryptPrivateKey(pem, "test-api-key", time.Unix(1796726588, 0).UTC())
	if err != nil {
		t.Fatalf("encryptPrivateKey: %v", err)
	}
	const want = "8LsTgTyxY6h1sylqLDGYzltLOzIhqS043JZDvJgmWdQsz4EZO9/EPXaIv1vWp6xu/qZCBrTUsIFRIsBXKLqQ0A=="
	if got != want {
		t.Fatalf("私钥加密结果与参考实现不一致:\n got: %s\nwant: %s", got, want)
	}
	raw, err := base64.StdEncoding.DecodeString(got)
	if err != nil || len(raw)%16 != 0 {
		t.Fatalf("密文必须是 16 字节对齐的 base64: %v", err)
	}
	// 时间戳不同 → 派生密钥不同 → 密文必须不同（防止有人把时间戳写死）。
	other, err := encryptPrivateKey(pem, "test-api-key", time.Unix(1796726589, 0).UTC())
	if err != nil {
		t.Fatalf("encryptPrivateKey: %v", err)
	}
	if other == got {
		t.Fatal("不同时间戳必须得到不同密文")
	}
}

func TestEncryptPrivateKeyRequiresAPIKey(t *testing.T) {
	if _, err := encryptPrivateKey("KEY", " ", time.Unix(1796726588, 0)); !errors.Is(err, ErrUpstreamConfig) {
		t.Fatalf("缺少 API Key 必须报配置错误: %v", err)
	}
	if _, err := encryptPrivateKey("", "test-api-key", time.Unix(1796726588, 0)); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("缺少私钥必须报参数错误: %v", err)
	}
}

// 加密用的时间戳必须与本次请求的 x-cnc-timestamp 完全一致，否则上游 400 InvalidKey。
func TestDeployCertificatePinsTimestampToEncryption(t *testing.T) {
	const certPEM = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----"
	const keyPEM = "-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----"
	var sawTimestamp, sawCipher, sawDate string
	f := newFakeWangsu(t)
	f.handle("GET /cdn/certificates", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"count":0,"certificates":[]}`)
	})
	f.handle("POST /cdn/certificates", func(w http.ResponseWriter, r *http.Request) {
		sawTimestamp = r.Header.Get("x-cnc-timestamp")
		sawDate = r.Header.Get("Date")
		sawCipher = readBody(t, r)
		writeLocation(w, 201, "https://open.chinanetcenter.com/cdn/certificates/CERT1")
	})
	f.handle("POST /cdn/deploymentTasks", func(w http.ResponseWriter, r *http.Request) {
		writeLocation(w, 201, "https://open.chinanetcenter.com/cdn/deploymentTasks/T1")
	})
	f.handle("GET /cdn/deploymentTasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"status":"succeeded"}`)
	})
	f.handle("GET /cdn/properties/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"name":"x","legacyType":"webpro","versions":1,"latestVersion":1}`)
	})
	f.handle("GET /cdn/properties/{id}/versions/{version}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"version":1,"configs":{"syntaxVersion":1,"hostnames":["a.example.com"],"edgeLogic":"location / { origin_pass o; }","origins":[{"name":"o","servers":["1.2.3.4"]}]}}`)
	})
	f.handle("POST /cdn/properties/{id}/versions", func(w http.ResponseWriter, r *http.Request) {
		writeLocation(w, 201, "https://open.chinanetcenter.com/cdn/properties/p1/versions/2")
	})
	f.handle("POST /cdn/validations", func(w http.ResponseWriter, r *http.Request) {
		writeLocation(w, 201, "https://open.chinanetcenter.com/cdn/validations/V")
	})
	f.handle("GET /cdn/validations/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"status":"succeeded"}`)
	})
	server := f.start()
	defer server.Close()

	client := testClient(t, server.URL)
	if err := client.DeployCertificate(context.Background(), testAccount(), "p1", certPEM, keyPEM); err != nil {
		t.Fatalf("DeployCertificate: %v", err)
	}
	// 测试时钟固定为 1767225600，加密与签名都必须用它。
	if sawTimestamp != "1767225600" {
		t.Fatalf("签名时间戳必须钉住加密用的时间: %s", sawTimestamp)
	}
	// [wangsu] Date 头是证书模块的硬要求：上游用它的值派生加密密钥。
	// 少了它上游一直返回 400 InvalidKey（2026-12-08 实测）。
	if want := "Thu, 01 Jan 2026 00:00:00 GMT"; sawDate != want {
		t.Fatalf("必须带与加密时间一致的 Date 头，got %q want %q", sawDate, want)
	}
	want, err := encryptPrivateKey(keyPEM, "test-api-key", time.Unix(1767225600, 0).UTC())
	if err != nil {
		t.Fatalf("encryptPrivateKey: %v", err)
	}
	if !strings.Contains(sawCipher, want) {
		t.Fatalf("上传的私钥密文与钉住时间戳算出来的不一致")
	}
}

// 没配 API Key 时必须显式报配置错误，不能把明文私钥发出去。
func TestDeployCertificateWithoutAPIKeyFailsClosed(t *testing.T) {
	server := httptestServer(t, func(f *fakeWangsu) {
		f.handle("GET /cdn/certificates", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{"count":0,"certificates":[]}`)
		})
	})
	defer server.Close()

	account := provider.Account{AccessKey: testAK, SecretKey: testSK}
	err := testClient(t, server.URL).DeployCertificate(context.Background(), account, "p1", "CERT", "KEY")
	if !errors.Is(err, ErrUpstreamConfig) {
		t.Fatalf("缺少 API Key 必须显式报配置错误: %v", err)
	}
}
