package ai

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNewClientKeyFormat(t *testing.T) {
	plaintext, prefix, hash, err := newClientKey()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plaintext, keyPrefixLiteral) || len(plaintext) != len(keyPrefixLiteral)+40 {
		t.Fatalf("plaintext: %s", plaintext)
	}
	if prefix != plaintext[:keyPrefixDisplay] || len(prefix) != keyPrefixDisplay {
		t.Fatalf("prefix: %s", prefix)
	}
	if len(hash) != 64 || hash != hashKey(plaintext) {
		t.Fatalf("hash: %s", hash)
	}
	second, _, _, _ := newClientKey()
	if second == plaintext {
		t.Fatal("keys must be random")
	}
}

func TestIPAllowlistNormalization(t *testing.T) {
	list, err := normalizeIPAllowlist([]string{"1.2.3.4", "1.2.3.4/32", "10.0.0.0/8", "  ", "::1"})
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(list)
	if string(encoded) != `["1.2.3.4/32","10.0.0.0/8","::1/128"]` {
		t.Fatalf("normalized: %s", encoded)
	}
	for _, bad := range []string{"1.2.3.256", "10.0.0.0/33", "not-an-ip"} {
		if _, err := normalizeIPAllowlist([]string{bad}); err == nil {
			t.Fatalf("%q must be rejected", bad)
		}
	}
}

func TestIPAllowed(t *testing.T) {
	empty := json.RawMessage(`[]`)
	if !ipAllowed(empty, "203.0.113.9") {
		t.Fatal("empty allowlist must not restrict")
	}
	allow := json.RawMessage(`["192.168.1.0/24","198.51.100.7","2001:db8::/32"]`)
	cases := map[string]bool{
		"192.168.1.42":   true,
		"192.168.2.42":   false,
		"198.51.100.7":   true,
		"198.51.100.8":   false,
		"2001:db8::5":    true,
		"2001:db9::5":    false,
		"not-an-address": false,
	}
	for ip, want := range cases {
		if got := ipAllowed(allow, ip); got != want {
			t.Fatalf("%s: got %v want %v", ip, got, want)
		}
	}
}

func TestParseClientIP(t *testing.T) {
	for raw, want := range map[string]string{
		"1.2.3.4:5678":      "1.2.3.4",
		"1.2.3.4":           "1.2.3.4",
		"[2001:db8::1]:443": "2001:db8::1",
		"":                  "",
	} {
		if got := parseClientIP(raw); got != want {
			t.Fatalf("%s → %s want %s", raw, got, want)
		}
	}
}

func TestUpstreamKeyNameIsDeterministicAndIdentifiable(t *testing.T) {
	hash := hashKey("sk-ddy-test")
	first := upstreamKeyName(10086, hash)
	second := upstreamKeyName(10086, hash)
	if first != second {
		t.Fatal("upstream key name must be deterministic for reconcile")
	}
	if !strings.HasPrefix(first, "ddy-u10086-k") || !isManagedKeyName(first) {
		t.Fatalf("name: %s", first)
	}
	if isManagedKeyName("someone-elses-key") {
		t.Fatal("foreign key must not be treated as managed")
	}
}

func TestLLMNameIsUpstreamSafe(t *testing.T) {
	name := llmName(10086, fixedNow())
	if strings.ContainsAny(name, "ABCDEFGHIJKLMNOPQRSTUVWXYZ_") {
		t.Fatalf("llm name must be lowercase digits and hyphens: %s", name)
	}
	if !strings.HasPrefix(name, "ddy-10086-") {
		t.Fatalf("name: %s", name)
	}
}
