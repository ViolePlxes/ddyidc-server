package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	cryptoutil "ddyidc/pkg/crypto"
	"gorm.io/gorm"
)

// LoadSettings 读取唯一设置行；不存在时返回安全默认值（模块关闭）。
func (s *Service) LoadSettings(ctx context.Context) (Settings, error) {
	var row Settings
	err := s.db.WithContext(ctx).Table(settingsTable).Where("id=1").Take(&row).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return Settings{
				ID: 1, Enabled: false, UpstreamBaseURL: defaultAIHost, InferPath: "/v1/chat/completions",
				EmbeddingsPath: "/v1/embeddings", ModelsPath: "/v1/models", InferAuthHeader: "Authorization",
				InferAuthPrefix: "Bearer ", UpstreamQPS: 1, RequestTimeoutMS: 60000, StreamIdleTimeoutMS: 60000,
				Markup: "1.0000", OverageEnabled: true, ModelMap: json.RawMessage("{}"), NotifyChannels: json.RawMessage("{}"),
				LogRetentionDays: 90,
			}, nil
		}
		return Settings{}, err
	}
	row.AKMasked, row.HasCredentials = maskSecret(s.decrypt(row.AKEncrypted))
	if strings.TrimSpace(row.UpstreamBaseURL) == "" {
		// 空值由 Provider 层给出默认基址，DDL 里不写死域名。
		row.UpstreamBaseURL = defaultAIHost
	}
	row.InferConfigured = strings.TrimSpace(row.InferBaseURL) != ""
	if len(row.ModelMap) == 0 || string(row.ModelMap) == "null" {
		row.ModelMap = json.RawMessage("{}")
	}
	if len(row.NotifyChannels) == 0 || string(row.NotifyChannels) == "null" {
		row.NotifyChannels = json.RawMessage("{}")
	}
	return row, nil
}

func maskSecret(plain string) (string, bool) {
	plain = strings.TrimSpace(plain)
	if plain == "" {
		return "", false
	}
	if len(plain) <= 4 {
		return "****", true
	}
	return "****" + plain[len(plain)-4:], true
}

// decrypt 解不开时返回空串：宁可让上游调用显式失败，也不把密文当凭据。
func (s *Service) decrypt(cipher string) string {
	cipher = strings.TrimSpace(cipher)
	if cipher == "" {
		return ""
	}
	plain, err := cryptoutil.Decrypt(cipher, s.key)
	if err != nil {
		return ""
	}
	return plain
}

// SettingsPatch 是管理端可改字段；nil 表示不改，空串表示清空。
type SettingsPatch struct {
	Enabled             *bool           `json:"enabled"`
	AK                  *string         `json:"ak"`
	SK                  *string         `json:"sk"`
	InferBaseURL        *string         `json:"inferBaseUrl"`
	InferPath           *string         `json:"inferPath"`
	InferAuthHeader     *string         `json:"inferAuthHeader"`
	InferAuthPrefix     *string         `json:"inferAuthPrefix"`
	UpstreamQPS         *int            `json:"upstreamQps"`
	RequestTimeoutMS    *int            `json:"requestTimeoutMs"`
	StreamIdleTimeoutMS *int            `json:"streamIdleTimeoutMs"`
	Markup              *string         `json:"markup"`
	OverageEnabled      *bool           `json:"overageEnabled"`
	ModelMap            json.RawMessage `json:"modelMap"`
	NotifyChannels      json.RawMessage `json:"notifyChannels"`
	LogRetentionDays    *int            `json:"logRetentionDays"`
}

// SaveSettings 写入设置。AK/SK 只加密入库，接口永不回传明文；改动即让 Provider 重建。
func (s *Service) SaveSettings(ctx context.Context, patch SettingsPatch) (Settings, error) {
	current, err := s.LoadSettings(ctx)
	if err != nil {
		return Settings{}, err
	}
	data := map[string]any{}
	if patch.Enabled != nil {
		data["enabled"] = *patch.Enabled
	}
	for _, build := range []func() (map[string]any, error){
		func() (map[string]any, error) { return s.credentialPatch(current, patch) },
		func() (map[string]any, error) { return networkPatch(patch) },
		func() (map[string]any, error) { return policyPatch(patch) },
	} {
		fields, buildErr := build()
		if buildErr != nil {
			return Settings{}, buildErr
		}
		for key, value := range fields {
			data[key] = value
		}
	}
	if len(data) > 0 {
		if err := s.db.WithContext(ctx).Table(settingsTable).Where("id=1").Updates(data).Error; err != nil {
			return Settings{}, err
		}
	}
	s.invalidateProvider()
	return s.LoadSettings(ctx)
}

// credentialPatch 只处理 AK/SK：要么同时配置，要么同时清空，绝不半套。
func (s *Service) credentialPatch(current Settings, patch SettingsPatch) (map[string]any, error) {
	if patch.AK == nil && patch.SK == nil {
		return nil, nil
	}
	accessKey := s.decrypt(current.AKEncrypted)
	secretKey := s.decrypt(current.SKEncrypted)
	if patch.AK != nil {
		accessKey = strings.TrimSpace(*patch.AK)
	}
	if patch.SK != nil {
		secretKey = strings.TrimSpace(*patch.SK)
	}
	if (accessKey == "") != (secretKey == "") {
		return nil, invalidParam("AK 与 SK 必须同时配置")
	}
	if accessKey == "" {
		return map[string]any{"ak_encrypted": "", "sk_encrypted": ""}, nil
	}
	encryptedAK, err := cryptoutil.Encrypt(accessKey, s.key)
	if err != nil {
		return nil, wrapError(500, ErrInternal, "凭据加密失败", err)
	}
	encryptedSK, err := cryptoutil.Encrypt(secretKey, s.key)
	if err != nil {
		return nil, wrapError(500, ErrInternal, "凭据加密失败", err)
	}
	return map[string]any{"ak_encrypted": encryptedAK, "sk_encrypted": encryptedSK}, nil
}

// networkPatch 处理推理入口与上游限频/超时；推理入口允许留空（占位状态）。
func networkPatch(patch SettingsPatch) (map[string]any, error) {
	data := map[string]any{}
	if patch.InferBaseURL != nil {
		value := strings.TrimSpace(*patch.InferBaseURL)
		if value != "" && !strings.HasPrefix(value, "https://") && !strings.HasPrefix(value, "http://") {
			return nil, invalidParam("推理入口必须是 http(s) 地址")
		}
		data["infer_base_url"] = value
	}
	if patch.InferPath != nil {
		value := strings.TrimSpace(*patch.InferPath)
		if value != "" && !strings.HasPrefix(value, "/") {
			return nil, invalidParam("推理路径必须以 / 开头")
		}
		data["infer_path"] = value
	}
	if patch.InferAuthHeader != nil {
		data["infer_auth_header"] = strings.TrimSpace(*patch.InferAuthHeader)
	}
	if patch.InferAuthPrefix != nil {
		data["infer_auth_prefix"] = *patch.InferAuthPrefix
	}
	if patch.UpstreamQPS != nil {
		if *patch.UpstreamQPS < 1 || *patch.UpstreamQPS > 100 {
			return nil, invalidParam("上游 QPS 需在 1-100 之间")
		}
		data["upstream_qps"] = *patch.UpstreamQPS
	}
	if patch.RequestTimeoutMS != nil {
		if *patch.RequestTimeoutMS < 1000 || *patch.RequestTimeoutMS > 600000 {
			return nil, invalidParam("请求超时需在 1000-600000 毫秒之间")
		}
		data["request_timeout_ms"] = *patch.RequestTimeoutMS
	}
	if patch.StreamIdleTimeoutMS != nil {
		if *patch.StreamIdleTimeoutMS < 5000 || *patch.StreamIdleTimeoutMS > 600000 {
			return nil, invalidParam("流式空闲超时需在 5000-600000 毫秒之间")
		}
		data["stream_idle_timeout_ms"] = *patch.StreamIdleTimeoutMS
	}
	return data, nil
}

// policyPatch 处理计费/通知/日志策略。
func policyPatch(patch SettingsPatch) (map[string]any, error) {
	data := map[string]any{}
	if patch.Markup != nil {
		markup, err := parseMarkup(*patch.Markup)
		if err != nil {
			return nil, err
		}
		data["markup"] = markup.String()
	}
	if patch.OverageEnabled != nil {
		data["overage_enabled"] = *patch.OverageEnabled
	}
	if len(patch.ModelMap) > 0 {
		if !json.Valid(patch.ModelMap) {
			return nil, invalidParam("模型映射必须是合法 JSON")
		}
		data["model_map"] = string(patch.ModelMap)
	}
	if len(patch.NotifyChannels) > 0 {
		if !json.Valid(patch.NotifyChannels) {
			return nil, invalidParam("通知渠道必须是合法 JSON")
		}
		data["notify_channels"] = string(patch.NotifyChannels)
	}
	if patch.LogRetentionDays != nil {
		if *patch.LogRetentionDays < 7 || *patch.LogRetentionDays > 3650 {
			return nil, invalidParam("日志保留天数需在 7-3650 之间")
		}
		data["log_retention_days"] = *patch.LogRetentionDays
	}
	return data, nil
}

// parseMarkup 校验加价倍率：0.1-100，最多 4 位小数。
func parseMarkup(raw string) (decimal4, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, invalidParam("加价倍率不能为空")
	}
	parts := strings.Split(raw, ".")
	if len(parts) > 2 || parts[0] == "" {
		return 0, invalidParam("加价倍率格式无效")
	}
	for _, part := range parts {
		if part == "" {
			return 0, invalidParam("加价倍率格式无效")
		}
		for _, c := range part {
			if c < '0' || c > '9' {
				return 0, invalidParam("加价倍率格式无效")
			}
		}
	}
	whole, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, invalidParam("加价倍率格式无效")
	}
	var fraction int64
	if len(parts) == 2 {
		if len(parts[1]) > 4 {
			return 0, invalidParam("加价倍率最多 4 位小数")
		}
		f := parts[1] + strings.Repeat("0", 4-len(parts[1]))
		fraction, _ = strconv.ParseInt(f, 10, 64)
	}
	value := whole*10_000 + fraction
	if value < 1_000 || value > 1_000_000 {
		return 0, invalidParam("加价倍率需在 0.1-100 之间")
	}
	return decimal4(value), nil
}

// decimal4 是 1e-4 精度的定点小数，只用于倍率。
type decimal4 int64

func (d decimal4) String() string {
	n := int64(d)
	return fmt.Sprintf("%d.%04d", n/10_000, n%10_000)
}

// Float 仅用于展示与日志。
func (d decimal4) Float() float64 { return float64(d) / 10_000 }

// modelMap 返回"客户模型名 → 上游 modelId"映射。
func (s Settings) modelMap() map[string]string {
	out := map[string]string{}
	if len(s.ModelMap) == 0 {
		return out
	}
	_ = json.Unmarshal(s.ModelMap, &out)
	return out
}

// mapModel 把客户名翻译成上游模型名。未配置映射时一律拒绝：
// 客户不应直接指定上游 modelId，也不允许"猜"模型名穿透到上游。
func (s Settings) mapModel(clientModel string) (string, bool) {
	mapping := s.modelMap()
	if len(mapping) == 0 {
		return "", false
	}
	if upstream, ok := mapping[clientModel]; ok && strings.TrimSpace(upstream) != "" {
		return upstream, true
	}
	return "", false
}

// publicModelName 反向映射：上游模型名 → 对外展示名。
func (s Settings) publicModelName(upstream string) string {
	for public, target := range s.modelMap() {
		if target == upstream {
			return public
		}
	}
	return upstream
}

func (s Settings) markup() decimal4 {
	value, err := parseMarkup(s.Markup)
	if err != nil {
		return decimal4(10_000)
	}
	return value
}

func (s Settings) requestTimeout() time.Duration {
	ms := s.RequestTimeoutMS
	if ms <= 0 {
		ms = 60000
	}
	return time.Duration(ms) * time.Millisecond
}
