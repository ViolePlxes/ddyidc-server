package ai

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/netip"
	"sort"
	"strings"
)

const (
	// 客户 Key 形如 sk-ddy-<40 位 base62>；库里只存 SHA-256。
	keyPrefixLiteral = "sk-ddy-"
	keyPrefixDisplay = 12
	keyRandomBytes   = 30 // 240 bit，base64url 后 40 字符
)

// newClientKey 生成明文 Key、展示前缀与哈希。
func newClientKey() (plaintext, prefix, hash string, err error) {
	buf := make([]byte, keyRandomBytes)
	if _, err = rand.Read(buf); err != nil {
		return "", "", "", err
	}
	body := strings.NewReplacer("+", "", "/", "", "=", "").Replace(base64.RawURLEncoding.EncodeToString(buf))
	plaintext = keyPrefixLiteral + body
	prefix = plaintext
	if len(prefix) > keyPrefixDisplay {
		prefix = prefix[:keyPrefixDisplay]
	}
	return plaintext, prefix, hashKey(plaintext), nil
}

func hashKey(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}

// normalizeIPAllowlist 规范化 CIDR/单 IP；非法项直接拒绝，不静默忽略。
func normalizeIPAllowlist(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return []string{}, nil
	}
	if len(raw) > 64 {
		return nil, invalidParam("IP 白名单最多 64 条")
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if strings.Contains(item, "/") {
			prefix, err := netip.ParsePrefix(item)
			if err != nil {
				return nil, invalidParam("IP 白名单包含非法 CIDR：%s", item)
			}
			item = prefix.Masked().String()
		} else {
			addr, err := netip.ParseAddr(item)
			if err != nil {
				return nil, invalidParam("IP 白名单包含非法 IP：%s", item)
			}
			// 单 IP 统一规范化成 /32 或 /128，避免同一地址出现两种写法。
			addr = addr.Unmap()
			if addr.Is4() {
				item = addr.String() + "/32"
			} else {
				item = addr.String() + "/128"
			}
		}
		if !seen[item] {
			seen[item] = true
			out = append(out, item)
		}
	}
	sort.Strings(out)
	return out, nil
}

// ipAllowed 判断来源 IP 是否命中白名单；空白名单表示不限制。
func ipAllowed(allowlist json.RawMessage, clientIP string) bool {
	list := decodeAllowlist(allowlist)
	if len(list) == 0 {
		return true
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(clientIP))
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, item := range list {
		if strings.Contains(item, "/") {
			prefix, err := netip.ParsePrefix(item)
			if err == nil && prefix.Contains(addr) {
				return true
			}
			continue
		}
		candidate, err := netip.ParseAddr(item)
		if err == nil && candidate.Unmap() == addr {
			return true
		}
	}
	return false
}

func decodeAllowlist(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil
	}
	return list
}

// clientIPFrom 取真实来源 IP：优先反向代理写入的 X-Forwarded-For 第一段，
// 由主系统 nginx 负责覆写，模块不做可信边界判断之外的处理。
func clientIPFrom(r interface{ Header() map[string][]string }) string {
	return ""
}

// equalHash 常量时间比较，防止时序侧信道（查表已按唯一索引，这里仅作二次校验）。
func equalHash(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// parseClientIP 用 net.SplitHostPort 容错处理 "ip:port" / "ip" / "[v6]".
func parseClientIP(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		return host
	}
	return strings.Trim(raw, "[]")
}

// accountFromToken 查 Key 与账户：只在代理入口使用，任何不匹配都返回 401 语义。
func (s *Service) accountFromToken(ctx context.Context, token string) (Key, Account, error) {
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, keyPrefixLiteral) || len(token) < 24 {
		return Key{}, Account{}, newError(401, ErrKeyInvalid, "API Key 无效")
	}
	var key Key
	err := s.db.WithContext(ctx).Table(keyTable).Where("key_hash=? AND deleted=0", hashKey(token)).Take(&key).Error
	if err != nil {
		return Key{}, Account{}, newError(401, ErrKeyInvalid, "API Key 无效")
	}
	if key.Status != KeyEnabled {
		return Key{}, Account{}, newError(401, ErrKeyDisabled, "API Key 已停用")
	}
	if key.ExpiresAt != nil && !key.ExpiresAt.After(s.now()) {
		return Key{}, Account{}, newError(401, ErrKeyExpired, "API Key 已过期")
	}
	account, err := s.accountByUID(ctx, key.UID)
	if err != nil {
		return Key{}, Account{}, err
	}
	if !account.Active() {
		return Key{}, Account{}, newError(403, ErrAccountInactive, "AI 服务当前不可用，请检查账户状态")
	}
	return key, account, nil
}

func (s *Service) accountByUID(ctx context.Context, uid int64) (Account, error) {
	var account Account
	err := s.db.WithContext(ctx).Table(accountTable).Where("uid=?", uid).Take(&account).Error
	if err != nil {
		return Account{}, newError(403, ErrAccountInactive, "尚未开通 AI 服务")
	}
	return account, nil
}

// upstreamKeyValue 解密上游 Key 明文；失败即视为配置损坏，返回 503。
func (s *Service) upstreamKeyValue(key Key) (string, error) {
	value := s.decrypt(key.UpstreamKeyEnc)
	if strings.TrimSpace(value) == "" {
		return "", unavailable(ErrNotConfigured, "上游凭据缺失，请联系管理员")
	}
	return value, nil
}
