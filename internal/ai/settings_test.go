package ai

import (
	"encoding/json"
	"testing"
	"time"
)

func fixedNow() time.Time { return time.Date(2026, 12, 3, 21, 0, 0, 0, time.Local) }

func TestSettingsModelMapping(t *testing.T) {
	settings := Settings{ModelMap: json.RawMessage(`{"gpt-4o-mini":"model_001"}`)}
	upstream, ok := settings.mapModel("gpt-4o-mini")
	if !ok || upstream != "model_001" {
		t.Fatalf("map: %s %v", upstream, ok)
	}
	if _, ok := settings.mapModel("unknown-model"); ok {
		t.Fatal("unmapped model must be denied when a mapping exists")
	}
	if got := settings.publicModelName("model_001"); got != "gpt-4o-mini" {
		t.Fatalf("reverse map: %s", got)
	}
	empty := Settings{}
	if _, ok := empty.mapModel("anything"); ok {
		t.Fatal("empty mapping must deny: customers may not guess upstream model ids")
	}
}

func TestSettingsMarkupFallback(t *testing.T) {
	if got := (Settings{Markup: ""}).markup(); got != decimal4(10_000) {
		t.Fatalf("fallback markup: %d", got)
	}
	if got := (Settings{Markup: "1.25"}).markup(); got != decimal4(12_500) {
		t.Fatalf("markup: %d", got)
	}
}

func TestSettingsTimeoutDefault(t *testing.T) {
	if got := (Settings{}).requestTimeout(); got != 60*time.Second {
		t.Fatalf("timeout: %s", got)
	}
	if got := (Settings{RequestTimeoutMS: 5000}).requestTimeout(); got != 5*time.Second {
		t.Fatalf("timeout: %s", got)
	}
}

func TestQuotaRulesOnlyIncludeMonthTokenRule(t *testing.T) {
	rules := quotaRules(1_000_000)
	if len(rules) != 1 || rules[0].Period != QuotaPeriodMonth || rules[0].Metric != QuotaMetricTokens ||
		rules[0].Limit != 1_000_000 || !rules[0].Enabled {
		t.Fatalf("rules: %+v", rules)
	}
	if len(quotaRules(0)) != 0 {
		t.Fatal("unlimited quota must not create rules")
	}
}

func TestAccountRemaining(t *testing.T) {
	account := Account{QuotaMonth: 100, QuotaUsed: 40}
	if account.Remaining() != 60 {
		t.Fatalf("remaining: %d", account.Remaining())
	}
	account.QuotaUsed = 100
	if account.Remaining() != 0 {
		t.Fatal("exhausted quota must be zero")
	}
	unlimited := Account{QuotaMonth: 0}
	if unlimited.Remaining() != -1 {
		t.Fatal("unlimited must be -1")
	}
}

func TestPeriodHelpers(t *testing.T) {
	now := time.Date(2026, 12, 3, 21, 0, 0, 0, time.Local)
	if got := forPeriod(now); got != "2026-12" {
		t.Fatalf("period: %s", got)
	}
	if got := nextResetAt(now); !got.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.Local)) {
		t.Fatalf("reset: %s", got)
	}
}
