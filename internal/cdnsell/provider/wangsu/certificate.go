package wangsu

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"ddyidc/internal/cdnsell/provider"
)

// DeployCertificate 三段式：上传证书 → 部署证书 → 新建版本绑定 → 部署项目（任务书 3.0-B）。
// 注意入参是证书 PEM 与私钥 PEM 文本，不是证书 ID。
func (c *Client) DeployCertificate(ctx context.Context, account provider.Account, serviceNo, certPEM, keyPEM string) error {
	propertyID := strings.TrimSpace(serviceNo)
	if propertyID == "" {
		return fmt.Errorf("%w：缺少上游项目 ID", ErrInvalidArgument)
	}
	if strings.TrimSpace(certPEM) == "" || strings.TrimSpace(keyPEM) == "" {
		return fmt.Errorf("%w：证书与私钥不能为空", ErrInvalidArgument)
	}
	certificateID, certificateVersion, err := c.ensureCertificate(ctx, account, certPEM, keyPEM)
	if err != nil {
		return err
	}
	// 证书必须先部署到生产环境，否则项目部署会被 409 CertificateNotDeployed 拒绝。
	taskID, err := c.startDeploymentQuiet(ctx, account, "", "ddyidc-cert-"+certificateID, targetProduction, []deploymentAction{{
		Action:        "deploy_cert",
		CertificateID: certificateID,
		Version:       flexString(certificateVersion),
	}})
	if err != nil {
		return fmt.Errorf("上游部署证书失败: %w", err)
	}
	if err = c.expectTaskSucceeded(ctx, account, taskID, "证书部署"); err != nil {
		return err
	}

	detail, err := c.getProperty(ctx, account, propertyID)
	if errors.Is(err, ErrUpstreamNotFound) {
		return provider.ErrDomainNotFound
	}
	if err != nil {
		return fmt.Errorf("查询上游加速项目失败: %w", err)
	}
	base := configVersion(detail)
	if base <= 0 {
		return fmt.Errorf("%w：上游项目没有可编辑的版本", ErrInvalidArgument)
	}
	current, err := c.versionRaw(ctx, account, propertyID, base)
	if err != nil {
		return fmt.Errorf("读取上游版本配置失败: %w", err)
	}
	merged := cloneMap(current)
	merged["tlsCertificateId"] = certificateID
	// [wangsu] 绑了证书但源站只支持 HTTP 时，上游要求显式允许 HTTPS→HTTP 降级，
	// 否则建版本直接 400 UnconfirmedProtocolDowngrade（2026-12-08 实测）。
	// 回读里这个字段默认是 false，所以不能只在缺省时设置。
	if anyOriginHTTPOnly(merged) && !flagOf(merged["allowProtocolDowngrade"]) {
		merged["allowProtocolDowngrade"] = true
	}
	version, err := c.createVersion(ctx, account, propertyID, merged)
	if err != nil {
		return fmt.Errorf("上游建新版本失败: %w", err)
	}
	validationID, err := c.startValidation(ctx, account, propertyID, version)
	if err != nil {
		return fmt.Errorf("上游提交版本验证失败: %w", err)
	}
	if err = c.waitValidation(ctx, account, validationID); err != nil {
		return err
	}
	projectTask, err := c.startDeploymentQuiet(ctx, account, propertyID, fmt.Sprintf("ddyidc-cert-bind-%s-v%d", propertyID, version), targetProduction, []deploymentAction{{
		Action:     "deploy_property",
		PropertyID: propertyID,
		Version:    flexString(strconv.Itoa(version)),
	}})
	if err != nil {
		return fmt.Errorf("上游触发部署失败: %w", err)
	}
	if err = c.expectTaskSucceeded(ctx, account, projectTask, "证书绑定部署"); err != nil {
		return err
	}
	c.cache.drop(propertyID)
	return nil
}

// ensureCertificate 拿到可用的 certificateId：
// 用证书 PEM 的哈希做名字，同一个证书重复部署时复用，不会每次都新建一张。
func (c *Client) ensureCertificate(ctx context.Context, account provider.Account, certPEM, keyPEM string) (string, string, error) {
	name := certificateName(certPEM)
	var list certificateList
	if err := c.call(ctx, account, callRequest{
		method: http.MethodGet,
		path:   pathCertificates,
		query:  url.Values{"limit": {"200"}},
		out:    &list,
	}); err != nil {
		return "", "", fmt.Errorf("查询上游证书列表失败: %w", err)
	}
	for _, item := range list.Certificates {
		if item.Name != name || item.ID == "" {
			continue
		}
		version := item.LatestVersion
		if version <= 0 {
			version = 1
		}
		return item.ID, strconv.Itoa(version), nil
	}
	// [wangsu] 上游强制要求私钥加密后再传（实测 400 InvalidKey：
	// "The private key must be encrypted with your API key and the timestamp"）。
	// 加密密钥只能来自账号的 API Key（控制台「API 密钥」生成），与 AK/SK 不是一回事。
	if strings.TrimSpace(account.APIKey) == "" {
		return "", "", fmt.Errorf("%w：上传证书需要账号 API Key（控制台「API 密钥」生成），请在后台补齐", ErrUpstreamConfig)
	}
	// 加密用的时间戳必须与本次请求的时间一致，所以这里钉住时钟。
	timestamp := c.clock()
	encryptedKey, err := encryptPrivateKey(keyPEM, account.APIKey, timestamp)
	if err != nil {
		return "", "", err
	}
	body := createCertificateRequest{
		Name:       name,
		AutoRenew:  "Off", // 上游只接受 'LE' 与 'Off'（实测 InvalidAutoRenew）
		NewVersion: certificateVersion{Certificate: certPEM, PrivateKey: encryptedKey, Comments: "ddyidc"},
	}
	var header http.Header
	if err := c.call(ctx, account, callRequest{
		method:  http.MethodPost,
		path:    pathCertificates,
		body:    body,
		headers: &header,
		at:      &timestamp,
		// [wangsu] Date 头是证书模块的硬要求：上游用它的值派生私钥加密密钥，
		// 只带 x-cnc-timestamp 会一直返回 400 InvalidKey（2026-12-08 实测）。
		extra: map[string]string{"Date": privateKeyDate(timestamp)},
	}); err != nil {
		// [wangsu] 实测（2026-12-08）：证书上传在 AKSK 方式下返回 401 AccessDenied，
		// 换成 BASIC(ApiKey) 方式则返回 433 no programmatic access permission。
		// 也就是说要么账号没开程序化访问，要么 API Key 与账号不匹配，二者都需要上游确认。
		if errors.Is(err, ErrUpstreamConfig) {
			return "", "", fmt.Errorf("%w（证书上传：AKSK 方式被拒，需确认账号已开程序化访问且 API Key 正确）", err)
		}
		return "", "", fmt.Errorf("上游上传证书失败: %w", err)
	}
	id := locationID(header)
	if id == "" {
		return "", "", fmt.Errorf("%w：上游未返回证书 ID", ErrUpstreamUnavailable)
	}
	return id, "1", nil
}

// encryptPrivateKey 按上游要求的算法加密私钥（官方「创建证书」文档的示例脚本）：
//
//	派生: digest = hex(HMAC-SHA256(apiKey, Date))，共 64 个十六进制字符
//	      iv  = digest 前 32 个字符（16 字节），key = digest 后 32 个字符（16 字节）
//	加密: AES-128-CBC + PKCS#7 填充，结果 Base64
//
// Date 取秒级 UTC，格式与 HTTP Date 头一致（Tue, 08 Dec 2026 10:43:08 GMT），
// 且必须与请求头的 Date 完全一致。
func encryptPrivateKey(privateKeyPEM, apiKey string, timestamp time.Time) (string, error) {
	if strings.TrimSpace(privateKeyPEM) == "" {
		return "", fmt.Errorf("%w：私钥不能为空", ErrInvalidArgument)
	}
	if strings.TrimSpace(apiKey) == "" {
		return "", fmt.Errorf("%w：缺少账号 API Key", ErrUpstreamConfig)
	}
	date := privateKeyDate(timestamp)
	mac := hmac.New(sha256.New, []byte(apiKey))
	mac.Write([]byte(date))
	digest := hex.EncodeToString(mac.Sum(nil))
	iv, err := hex.DecodeString(digest[:32])
	if err != nil {
		return "", fmt.Errorf("%w：私钥加密参数无效", ErrUpstreamConfig)
	}
	key, err := hex.DecodeString(digest[32:64])
	if err != nil {
		return "", fmt.Errorf("%w：私钥加密参数无效", ErrUpstreamConfig)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("%w：私钥加密失败", ErrUpstreamConfig)
	}
	plain := []byte(privateKeyPEM)
	padding := aes.BlockSize - len(plain)%aes.BlockSize
	plain = append(plain, bytes.Repeat([]byte{byte(padding)}, padding)...)
	ciphertext := make([]byte, len(plain))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ciphertext, plain)
	return base64.StdEncoding.EncodeToString(ciphertext), nil
}

// privateKeyDate 生成私钥加密/请求头共用的 RFC1123 GMT 时间字符串。
func privateKeyDate(timestamp time.Time) string {
	return timestamp.UTC().Format(http.TimeFormat)
}

// certificateName 用证书 PEM 的哈希生成稳定名字，实现"同一张证书只上传一次"。
func certificateName(certPEM string) string {
	normalized := strings.Join(strings.Fields(certPEM), "")
	sum := sha256.Sum256([]byte(normalized))
	return "ddyidc-" + hex.EncodeToString(sum[:8])
}

// anyOriginHTTPOnly 判断版本里是否有源站只支持 HTTP（绑证书时需要允许降级）。
func anyOriginHTTPOnly(version map[string]any) bool {
	for _, origin := range originsOf(version) {
		if strings.EqualFold(text(origin, "supportedProtocol"), "http") {
			return true
		}
	}
	return false
}
