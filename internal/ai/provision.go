package ai

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"ddyidc/internal/shared/snowflake"
	cryptoutil "ddyidc/pkg/crypto"
	"gorm.io/gorm"
)

const (
	maxKeysPerAccount = 5
	defaultKeyTTL     = 365 * 24 * time.Hour
)

// OpenAccountInput 管理端开通入参。
type OpenAccountInput struct {
	UID         int64
	PlanID      int64
	QuotaMonth  *int64
	Note        string
	KeyName     string
	ExpiresAt   *time.Time
	IPAllowlist []string
}

// OpenAccount 一次开通三件套：本地账户 + 上游 Key + 月度限额。
// 任一上游步骤失败都会明确报错，未完成的额度写入补偿队列。
func (s *Service) OpenAccount(ctx context.Context, adminID int64, operatorIP string, in OpenAccountInput) (Account, *KeyCreateResult, error) {
	if in.UID <= 0 {
		return Account{}, nil, invalidParam("客户 ID 无效")
	}
	plan, err := s.openablePlan(ctx, in.PlanID)
	if err != nil {
		return Account{}, nil, err
	}
	existing, err := s.accountForReopen(ctx, in.UID)
	if err != nil {
		return Account{}, nil, err
	}
	quotaMonth, err := resolveQuotaMonth(plan, in.QuotaMonth)
	if err != nil {
		return Account{}, nil, err
	}
	provider, _, err := s.providerFor(ctx)
	if err != nil {
		return Account{}, nil, err
	}
	now := s.now()
	llmID, err := s.ensureAccountLLM(ctx, provider, in.UID, now, plan)
	if err != nil {
		return Account{}, nil, err
	}
	account := Account{
		ID: snowflake.GenID(), UID: in.UID, Status: AccountActive, PlanID: plan.ID,
		QuotaMonth: quotaMonth, Period: forPeriod(now), ResetAt: nextResetAt(now),
		UpstreamLLMID: llmID, Note: strings.TrimSpace(in.Note), CreatedAt: now, UpdatedAt: now,
	}
	if err := s.persistAccount(ctx, existing, account); err != nil {
		return Account{}, nil, err
	}
	result, err := s.createKey(ctx, account, CreateKeyInput{
		Name: firstNonEmpty(in.KeyName, "默认 Key"), ExpiresAt: in.ExpiresAt, IPAllowlist: in.IPAllowlist,
	})
	if err != nil {
		// 账户已建但 Key 失败：保持关闭，避免半开通对外可用。
		_ = s.db.WithContext(ctx).Table(accountTable).Where("id=?", account.ID).Update("status", AccountClosed).Error
		return Account{}, nil, err
	}
	s.finalizeOpenAccount(ctx, adminID, operatorIP, in, plan, quotaMonth, account, &result, existing)
	return account, &result, nil
}

// openablePlan 校验模块开关与套餐可用性（开通前置条件）。
func (s *Service) openablePlan(ctx context.Context, planID int64) (Plan, error) {
	settings, err := s.LoadSettings(ctx)
	if err != nil {
		return Plan{}, err
	}
	if !settings.Enabled {
		return Plan{}, unavailable(ErrNotConfigured, "AI 模块未启用")
	}
	return s.planByID(ctx, planID, false)
}

// resolveQuotaMonth 以套餐额度为默认，管理端可覆盖；负数直接拒绝。
func resolveQuotaMonth(plan Plan, override *int64) (int64, error) {
	quotaMonth := plan.MonthlyTokens
	if override != nil {
		quotaMonth = *override
	}
	if quotaMonth < 0 {
		return 0, invalidParam("月度额度不能为负")
	}
	return quotaMonth, nil
}

// accountForReopen 读取已有账户；已开通则拒绝重复开通。
func (s *Service) accountForReopen(ctx context.Context, uid int64) (Account, error) {
	var existing Account
	err := s.db.WithContext(ctx).Table(accountTable).Where("uid=?", uid).Take(&existing).Error
	if err != nil && err != gorm.ErrRecordNotFound {
		return Account{}, err
	}
	if err == nil && existing.Status != AccountClosed {
		return Account{}, conflict("该客户已开通 AI 服务")
	}
	return existing, nil
}

// ensureAccountLLM 套餐绑定模型集合时创建上游 LLM 配置，否则复用空 ID。
func (s *Service) ensureAccountLLM(ctx context.Context, provider Provider, uid int64, now time.Time, plan Plan) (string, error) {
	scope := planModelIDs(plan.ModelScope)
	if len(scope) == 0 {
		return "", nil
	}
	llmID, err := provider.CreateLLM(ctx, LLMSpec{Name: llmName(uid, now), ModelIDs: scope})
	if err != nil {
		return "", mapProviderError(err, "创建上游模型配置失败")
	}
	return llmID, nil
}

// persistAccount 新建或复用账户行；重新开通保留历史用量与账单。
func (s *Service) persistAccount(ctx context.Context, existing, account Account) error {
	if existing.ID != 0 {
		account.ID = existing.ID
		return s.db.WithContext(ctx).Table(accountTable).Where("id=?", existing.ID).Updates(map[string]any{
			"status": AccountActive, "plan_id": account.PlanID, "quota_month": account.QuotaMonth,
			"quota_used": 0, "period": account.Period, "reset_at": account.ResetAt,
			"overage_tokens": 0, "upstream_llm_id": account.UpstreamLLMID, "note": account.Note,
		}).Error
	}
	return s.db.WithContext(ctx).Table(accountTable).Create(map[string]any{
		"id": account.ID, "uid": account.UID, "status": account.Status, "plan_id": account.PlanID,
		"quota_month": account.QuotaMonth, "quota_used": 0, "period": account.Period, "reset_at": account.ResetAt,
		"overage_tokens": 0, "upstream_llm_id": account.UpstreamLLMID, "note": account.Note,
	}).Error
}

// resyncKeyQuotas 把账户额度同步到所有已有 Key，失败的进补偿队列。
func (s *Service) resyncKeyQuotas(ctx context.Context, account Account, skipKeyID int64) {
	var keys []Key
	if err := s.db.WithContext(ctx).Table(keyTable).Where("uid=? AND deleted=0", account.UID).Find(&keys).Error; err != nil {
		return
	}
	for _, key := range keys {
		if key.ID == skipKeyID {
			continue
		}
		if err := s.ensureQuota(ctx, account, key); err != nil {
			_ = s.enqueueQuota(ctx, account, key, err)
		}
	}
}

// CreateKeyInput 客户自助建 Key 入参。
type CreateKeyInput struct {
	Name        string     `json:"name"`
	ExpiresAt   *time.Time `json:"expiresAt"`
	IPAllowlist []string   `json:"ipAllowlist"`
}

// CreateKey 客户侧创建 Key：明文只返回一次，上游凭证加密留库。
func (s *Service) CreateKey(ctx context.Context, uid int64, in CreateKeyInput) (KeyCreateResult, error) {
	account, err := s.accountByUID(ctx, uid)
	if err != nil {
		return KeyCreateResult{}, err
	}
	if !account.Active() {
		return KeyCreateResult{}, newError(403, ErrAccountInactive, "账户当前不可用")
	}
	return s.createKey(ctx, account, in)
}

func (s *Service) createKey(ctx context.Context, account Account, in CreateKeyInput) (KeyCreateResult, error) {
	name, allowlist, err := s.prepareKeyInput(ctx, account, in)
	if err != nil {
		return KeyCreateResult{}, err
	}
	plaintext, prefix, hash, err := newClientKey()
	if err != nil {
		return KeyCreateResult{}, wrapError(500, ErrInternal, "Key 生成失败", err)
	}
	expiresAt := in.ExpiresAt
	if expiresAt == nil {
		defaultExpiry := s.now().Add(defaultKeyTTL)
		expiresAt = &defaultExpiry
	}
	if !expiresAt.After(s.now()) {
		return KeyCreateResult{}, invalidParam("过期时间必须晚于当前时间")
	}
	provider, _, err := s.providerFor(ctx)
	if err != nil {
		return KeyCreateResult{}, err
	}
	upstreamID, encrypted, upstreamValue, err := provisionUpstreamKey(ctx, provider, account, allowlist, expiresAt, hash, s.key)
	if err != nil {
		return KeyCreateResult{}, err
	}
	allowlistJSON, _ := json.Marshal(allowlist)
	now := s.now()
	key := Key{
		ID: snowflake.GenID(), UID: account.UID, Name: name, KeyPrefix: prefix, KeyHash: hash,
		UpstreamKeyID: upstreamID, UpstreamKeyEnc: encrypted, ExpiresAt: expiresAt,
		IPAllowlist: allowlistJSON, Status: KeyEnabled, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.saveKey(ctx, key, provider); err != nil {
		return KeyCreateResult{}, err
	}
	if err := s.ensureQuota(ctx, account, key); err != nil {
		_ = s.enqueueQuota(ctx, account, key, err)
	}
	return KeyCreateResult{Key: key, Plaintext: plaintext, UpstreamKey: upstreamValue}, nil
}

// prepareKeyInput 校验名称、数量与 IP 白名单（这些失败不需要碰上游）。
func (s *Service) prepareKeyInput(ctx context.Context, account Account, in CreateKeyInput) (string, []string, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = "默认 Key"
	}
	if len([]rune(name)) > 32 {
		return "", nil, invalidParam("Key 名称最多 32 个字符")
	}
	var count int64
	if err := s.db.WithContext(ctx).Table(keyTable).Where("uid=? AND deleted=0", account.UID).Count(&count).Error; err != nil {
		return "", nil, err
	}
	if count >= maxKeysPerAccount {
		return "", nil, conflict("每个账户最多 5 个 Key，请先删除不用的 Key")
	}
	allowlist, err := normalizeIPAllowlist(in.IPAllowlist)
	if err != nil {
		return "", nil, err
	}
	return name, allowlist, nil
}

// provisionUpstreamKey 创建上游 Key 并取回明文；任一步失败都回收上游资源。
func provisionUpstreamKey(ctx context.Context, provider Provider, account Account, allowlist []string,
	expiresAt *time.Time, hash string, encryptionKey []byte) (string, string, string, error) {
	enabled := true
	upstreamID, err := provider.CreateKey(ctx, KeySpec{
		Name: upstreamKeyName(account.UID, hash), ExpiresAt: expiresAt, IPAllowlist: allowlist,
		Enabled: &enabled, LLMID: account.UpstreamLLMID,
	})
	if err != nil {
		return "", "", "", mapProviderError(err, "上游 Key 创建失败")
	}
	detail, err := provider.GetKey(ctx, upstreamID)
	if err != nil {
		_ = provider.DeleteKey(ctx, upstreamID)
		return "", "", "", mapProviderError(err, "上游 Key 查询失败")
	}
	if strings.TrimSpace(detail.Key) == "" {
		_ = provider.DeleteKey(ctx, upstreamID)
		return "", "", "", newError(502, ErrUpstreamFailed, "上游未返回可用 Key")
	}
	encrypted, err := cryptoutil.Encrypt(detail.Key, encryptionKey)
	if err != nil {
		_ = provider.DeleteKey(ctx, upstreamID)
		return "", "", "", wrapError(500, ErrInternal, "凭据加密失败", err)
	}
	return upstreamID, encrypted, detail.Key, nil
}

// saveKey 落库本地 Key；失败时回收上游 Key，避免孤儿资源。
func (s *Service) saveKey(ctx context.Context, key Key, provider Provider) error {
	err := s.db.WithContext(ctx).Table(keyTable).Create(map[string]any{
		"id": key.ID, "uid": key.UID, "name": key.Name, "key_prefix": key.KeyPrefix, "key_hash": key.KeyHash,
		"upstream_key_id": key.UpstreamKeyID, "upstream_quota_id": "", "upstream_key_encrypted": key.UpstreamKeyEnc,
		"expires_at": key.ExpiresAt, "ip_allowlist": string(key.IPAllowlist), "status": key.Status, "deleted": 0,
	}).Error
	if err != nil {
		_ = provider.DeleteKey(ctx, key.UpstreamKeyID)
	}
	return err
}

// UpdateKeyInput 改名称 / 过期时间 / IP 白名单 / 启停。
type UpdateKeyInput struct {
	Name        *string    `json:"name"`
	ExpiresAt   *time.Time `json:"expiresAt"`
	IPAllowlist []string   `json:"ipAllowlist"`
	Status      *int       `json:"status"`
}

// UpdateKey 先改上游再改本地，上游失败时本地保持不变。
func (s *Service) UpdateKey(ctx context.Context, uid, keyID int64, in UpdateKeyInput) (Key, error) {
	key, err := s.keyOf(ctx, uid, keyID)
	if err != nil {
		return Key{}, err
	}
	name, allowlist, expiresAt, status, err := resolveKeyPatch(key, in, s.now())
	if err != nil {
		return Key{}, err
	}
	account, err := s.accountByUID(ctx, uid)
	if err != nil {
		return Key{}, err
	}
	provider, _, err := s.providerFor(ctx)
	if err != nil {
		return Key{}, err
	}
	enabled := status == KeyEnabled
	if err := provider.UpdateKey(ctx, key.UpstreamKeyID, KeySpec{
		Name: upstreamKeyName(uid, key.KeyHash), ExpiresAt: expiresAt, IPAllowlist: allowlist,
		Enabled: &enabled, LLMID: account.UpstreamLLMID,
	}); err != nil {
		return Key{}, mapProviderError(err, "上游 Key 更新失败")
	}
	allowlistJSON, _ := json.Marshal(allowlist)
	if err := s.db.WithContext(ctx).Table(keyTable).Where("id=? AND uid=?", key.ID, uid).Updates(map[string]any{
		"name": name, "expires_at": expiresAt, "ip_allowlist": string(allowlistJSON), "status": status,
	}).Error; err != nil {
		return Key{}, err
	}
	key.Name, key.ExpiresAt, key.IPAllowlist, key.Status = name, expiresAt, allowlistJSON, status
	return key, nil
}

// resolveKeyPatch 把可选字段合并成最终值，并做边界校验。
func resolveKeyPatch(key Key, in UpdateKeyInput, now time.Time) (string, []string, *time.Time, int, error) {
	name := key.Name
	if in.Name != nil {
		name = strings.TrimSpace(*in.Name)
		if name == "" || len([]rune(name)) > 32 {
			return "", nil, nil, 0, invalidParam("Key 名称需为 1-32 个字符")
		}
	}
	allowlist := decodeAllowlist(key.IPAllowlist)
	if in.IPAllowlist != nil {
		normalized, err := normalizeIPAllowlist(in.IPAllowlist)
		if err != nil {
			return "", nil, nil, 0, err
		}
		allowlist = normalized
	}
	expiresAt := key.ExpiresAt
	if in.ExpiresAt != nil {
		if !in.ExpiresAt.After(now) {
			return "", nil, nil, 0, invalidParam("过期时间必须晚于当前时间")
		}
		expiresAt = in.ExpiresAt
	}
	status := key.Status
	if in.Status != nil {
		if *in.Status != KeyEnabled && *in.Status != KeyDisabled {
			return "", nil, nil, 0, invalidParam("状态只能是 0 或 1")
		}
		status = *in.Status
	}
	return name, allowlist, expiresAt, status, nil
}

// DeleteKey 删除上游 Key 并软删本地记录（保留用量与账单可追溯）。
func (s *Service) DeleteKey(ctx context.Context, uid, keyID int64) error {
	key, err := s.keyOf(ctx, uid, keyID)
	if err != nil {
		return err
	}
	if key.UpstreamKeyID != "" {
		provider, _, perr := s.providerFor(ctx)
		if perr != nil {
			return perr
		}
		if derr := provider.DeleteKey(ctx, key.UpstreamKeyID); derr != nil {
			// 上游已不存在（404）视为删除成功，保证本地能收敛。
			var pe *ProviderError
			if !(errors.As(derr, &pe) && pe.HTTPStatus == 404) {
				return mapProviderError(derr, "上游 Key 删除失败")
			}
		}
	}
	return s.db.WithContext(ctx).Table(keyTable).Where("id=? AND uid=?", key.ID, uid).
		Updates(map[string]any{"deleted": 1, "status": KeyDisabled}).Error
}

func (s *Service) keyOf(ctx context.Context, uid, keyID int64) (Key, error) {
	var key Key
	err := s.db.WithContext(ctx).Table(keyTable).Where("id=? AND uid=? AND deleted=0", keyID, uid).Take(&key).Error
	if err == gorm.ErrRecordNotFound {
		return Key{}, notFound("Key 不存在")
	}
	return key, err
}

// ensureQuota 为指定 Key 建/更新月度 token 限额；quotaMonth<=0 表示不限额，跳过。
func (s *Service) ensureQuota(ctx context.Context, account Account, key Key) error {
	if account.QuotaMonth <= 0 || key.UpstreamKeyID == "" {
		return nil
	}
	provider, _, err := s.providerFor(ctx)
	if err != nil {
		return err
	}
	rules := quotaRules(account.QuotaMonth)
	if key.UpstreamQuotaID == "" {
		id, err := provider.CreateQuota(ctx, QuotaSpec{Type: QuotaTargetKey, TargetID: key.UpstreamKeyID, Rules: rules})
		if err != nil {
			return mapProviderError(err, "上游限额创建失败")
		}
		return s.db.WithContext(ctx).Table(keyTable).Where("id=?", key.ID).Update("upstream_quota_id", id).Error
	}
	if err := provider.UpdateQuota(ctx, key.UpstreamQuotaID, rules); err != nil {
		return mapProviderError(err, "上游限额更新失败")
	}
	return nil
}

func quotaRules(monthlyTokens int64) []QuotaRule {
	rules := []QuotaRule{}
	if monthlyTokens > 0 {
		rules = append(rules, QuotaRule{Period: QuotaPeriodMonth, Metric: QuotaMetricTokens, Limit: monthlyTokens, Enabled: true})
	}
	return rules
}

// enqueueQuota 把额度同步失败写进队列，由 RunQuotaSync 重试。
func (s *Service) enqueueQuota(ctx context.Context, account Account, key Key, cause error) error {
	if account.QuotaMonth <= 0 || key.UpstreamKeyID == "" {
		return nil
	}
	raw, _ := json.Marshal(quotaRules(account.QuotaMonth))
	message := ""
	if cause != nil {
		message = truncate(cause.Error(), 480)
	}
	now := s.now()
	return s.db.WithContext(ctx).Table(quotaSyncTable).Create(map[string]any{
		"id": snowflake.GenID(), "uid": account.UID, "key_id": key.ID, "target_type": QuotaTargetKey,
		"target_id": key.UpstreamKeyID, "action": "upsert", "rules": string(raw), "status": "pending",
		"retry": 0, "last_error": message, "next_retry_at": now,
	}).Error
}

func (s *Service) planByID(ctx context.Context, planID int64, includeDisabled bool) (Plan, error) {
	var plan Plan
	query := s.db.WithContext(ctx).Table(planTable).Where("id=?", planID)
	if !includeDisabled {
		query = query.Where("status=1")
	}
	if err := query.Take(&plan).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return Plan{}, notFound("套餐不存在")
		}
		return Plan{}, err
	}
	return plan, nil
}

func planModelIDs(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var ids []string
	if err := json.Unmarshal(raw, &ids); err != nil {
		return nil
	}
	return ids
}

func llmName(uid int64, now time.Time) string {
	// 上游 LLM 名称账号内唯一：只允许小写字母/数字/中划线。
	return "ddy-" + itoa64(uid) + "-" + now.UTC().Format("20060102150405")
}

func upstreamKeyName(uid int64, keyHash string) string {
	sum := sha256.Sum256([]byte(keyHash))
	tag := hex.EncodeToString(sum[:])[:8]
	return "ddy-u" + itoa64(uid) + "-k" + tag
}

func truncate(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

func itoa64(value int64) string {
	if value == 0 {
		return "0"
	}
	negative := value < 0
	if negative {
		value = -value
	}
	buf := make([]byte, 0, 20)
	for value > 0 {
		buf = append([]byte{byte('0' + value%10)}, buf...)
		value /= 10
	}
	if negative {
		return "-" + string(buf)
	}
	return string(buf)
}

// finalizeOpenAccount 建额度、同步旧 Key、写审计与通知；失败只入队不回滚。
func (s *Service) finalizeOpenAccount(ctx context.Context, adminID int64, operatorIP string, in OpenAccountInput,
	plan Plan, quotaMonth int64, account Account, result *KeyCreateResult, existing Account) {
	if err := s.ensureQuota(ctx, account, result.Key); err != nil {
		_ = s.enqueueQuota(ctx, account, result.Key, err)
	}
	if existing.ID != 0 {
		// 重新开通可能换了套餐：已有 Key 的上游限额也要跟上，否则上游仍是旧额度。
		s.resyncKeyQuotas(ctx, account, result.Key.ID)
	}
	_ = s.audit(ctx, adminID, "account_open", itoa64(in.UID), map[string]any{
		"uid": in.UID, "planId": plan.ID, "quotaMonth": quotaMonth, "upstreamKeyId": result.Key.UpstreamKeyID,
	}, operatorIP)
	_ = s.notify(ctx, "ai_account_opened", in.UID, itoa64(account.ID), map[string]string{
		"plan": plan.Name, "quota": itoa64(quotaMonth),
	})
}
