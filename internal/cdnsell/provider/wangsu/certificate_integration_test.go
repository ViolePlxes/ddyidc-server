//go:build integration

package wangsu

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"ddyidc/internal/cdnsell/provider"
)

// 真实证书链路验收（M4）：
//
//	WANGSU_AK / WANGSU_SK       ← ops/.secrets/wangsu.env
//	WANGSU_API_KEY              ← 控制台「API 密钥」（私钥加密用）
//	WANGSU_TEST_DOMAIN          ← 测试域名，必须与证书 SAN 一致
//	WANGSU_TEST_CERT_FILE       ← 证书 PEM 文件
//	WANGSU_TEST_KEY_FILE        ← 私钥 PEM 文件
//
// 流程：建项目并上线 → 上传证书 → 部署证书 → 新版本绑定 → 部署项目 → 清理。
func TestLiveCertificate(t *testing.T) {
	accessKey, secretKey := os.Getenv("WANGSU_AK"), os.Getenv("WANGSU_SK")
	apiKey := os.Getenv("WANGSU_API_KEY")
	hostname := strings.ToLower(strings.TrimSpace(os.Getenv("WANGSU_TEST_DOMAIN")))
	certFile, keyFile := os.Getenv("WANGSU_TEST_CERT_FILE"), os.Getenv("WANGSU_TEST_KEY_FILE")
	if accessKey == "" || secretKey == "" || apiKey == "" || hostname == "" || certFile == "" || keyFile == "" {
		t.Skip("未设置 WANGSU_AK/WANGSU_SK/WANGSU_API_KEY/WANGSU_TEST_DOMAIN/WANGSU_TEST_CERT_FILE/WANGSU_TEST_KEY_FILE，跳过真实证书测试")
	}
	certPEM, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatalf("读取证书失败: %v", err)
	}
	keyPEM, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatalf("读取私钥失败: %v", err)
	}
	origin := strings.TrimSpace(os.Getenv("WANGSU_TEST_ORIGIN"))
	if origin == "" {
		origin = "1.2.3.4"
	}
	client := New()
	account := provider.Account{AccessKey: accessKey, SecretKey: secretKey, APIKey: apiKey}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	propertyID, err := client.AddDomain(ctx, account, provider.DomainInput{
		Domain: hostname, BusinessType: "web", Region: "mainland",
		OriginType: "ip", OriginHost: origin, OriginProtocol: "http",
	})
	if err != nil {
		t.Fatalf("AddDomain 失败: %v", err)
	}
	// 清理顺序是后进先出：先注册证书清理，再注册项目清理，
	// 这样会先删项目（解除证书引用）、再删证书，否则会撞 409 CertificateInUse。
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), time.Minute)
		defer cleanCancel()
		if err := client.deleteCertificateNamedForTest(cleanCtx, account, certificateName(string(certPEM))); err != nil {
			t.Logf("删除测试证书失败，请手工检查: %v", err)
		}
	})
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cleanCancel()
		if err := client.RemoveDomain(cleanCtx, account, propertyID); err != nil {
			t.Logf("清理项目失败，请手工检查 %s: %v", propertyID, err)
		}
	})
	if err := waitOnline(t, ctx, client, account, propertyID); err != nil {
		t.Fatalf("等待上线失败: %v", err)
	}
	t.Logf("项目已上线: %s", propertyID)

	started := time.Now()
	if err := client.DeployCertificate(ctx, account, propertyID, string(certPEM), string(keyPEM)); err != nil {
		t.Fatalf("DeployCertificate 失败: %v", err)
	}
	t.Logf("证书上传+部署+绑定+部署项目 完成，耗时 %s", time.Since(started).Round(time.Second))

	// 回读确认新版本确实绑定了证书，并顺手删掉测试证书（按名字复用，删掉不影响别的域名）。
	detail, err := client.getProperty(ctx, account, propertyID)
	if err != nil {
		t.Fatalf("读取项目失败: %v", err)
	}
	cfg, err := client.versionConfig(ctx, account, propertyID, configVersion(detail))
	if err != nil {
		t.Fatalf("读取版本配置失败: %v", err)
	}
	if strings.TrimSpace(cfg.TLSCertificateID) == "" {
		t.Fatal("新版本没有绑定 tlsCertificateId")
	}
	t.Logf("已绑定证书: %s", cfg.TLSCertificateID)
}

// deleteCertificateForTest 只在集成测试里用：先把证书从生产环境卸载，再删掉，避免污染账号。
func (c *Client) deleteCertificateForTest(ctx context.Context, account provider.Account, certificateID string) error {
	if strings.TrimSpace(certificateID) == "" {
		return nil
	}
	var list certificateList
	if err := c.call(ctx, account, callRequest{
		method: "GET", path: pathCertificates, query: url.Values{"limit": {"200"}}, out: &list,
	}); err == nil {
		for _, item := range list.Certificates {
			if item.ID != certificateID || item.VersionInProduction == 0 {
				continue
			}
			taskID, startErr := c.startDeploymentQuiet(ctx, account, "", "ddyidc-cleanup-cert", targetProduction, []deploymentAction{{
				Action:        "remove_cert",
				CertificateID: certificateID,
				Version:       flexString(strconv.Itoa(item.VersionInProduction)),
			}})
			if startErr == nil {
				if err := c.expectTaskSucceeded(ctx, account, taskID, "证书卸载"); err != nil {
					return err
				}
			}
		}
	}
	err := c.call(ctx, account, callRequest{method: "DELETE", path: pathCertificates + "/" + certificateID})
	if errors.Is(err, ErrUpstreamNotFound) {
		return nil
	}
	return err
}

// deleteCertificateNamedForTest 按证书名清理测试证书。
func (c *Client) deleteCertificateNamedForTest(ctx context.Context, account provider.Account, name string) error {
	var list certificateList
	if err := c.call(ctx, account, callRequest{
		method: "GET", path: pathCertificates, query: url.Values{"limit": {"200"}}, out: &list,
	}); err != nil {
		return err
	}
	for _, item := range list.Certificates {
		if item.Name == name {
			return c.deleteCertificateForTest(ctx, account, item.ID)
		}
	}
	return nil
}
