package ai

import (
	"encoding/json"
	"testing"
)

func TestMicroYuanRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		in    string
		micro int64
		yuan  string
	}{
		{"0.000001", 1, "0.00"},
		{"1.234567", 1_234_567, "1.23"},
		{"0.005", 5_000, "0.01"},
		{"12", 12_000_000, "12.00"},
		{"-0.5", -500_000, "-0.50"},
	} {
		var value MicroYuan
		if err := value.UnmarshalJSON([]byte(`"` + tc.in + `"`)); err != nil {
			t.Fatalf("%s: %v", tc.in, err)
		}
		if int64(value) != tc.micro {
			t.Fatalf("%s → %d want %d", tc.in, value, tc.micro)
		}
		if got := value.String(); got != formatMicro(tc.micro) {
			t.Fatalf("%s string: %s", tc.in, got)
		}
		if got := Yuan(value.Fen()).String(); got != tc.yuan {
			t.Fatalf("%s → fen %s want %s", tc.in, got, tc.yuan)
		}
	}
}

func formatMicro(value int64) string {
	negative := value < 0
	if negative {
		value = -value
	}
	out := itoa64(value/1_000_000) + "." + pad6(value%1_000_000)
	if negative {
		return "-" + out
	}
	return out
}

func pad6(value int64) string {
	digits := itoa64(value)
	for len(digits) < 6 {
		digits = "0" + digits
	}
	return digits
}

func TestMicroYuanRejectsExcessPrecision(t *testing.T) {
	var value MicroYuan
	if err := value.UnmarshalJSON([]byte(`"0.0000001"`)); err == nil {
		t.Fatal("must reject non-zero precision beyond 6 decimals")
	}
	if err := value.UnmarshalJSON([]byte(`"0.1000000"`)); err != nil {
		t.Fatalf("trailing zeros are acceptable: %v", err)
	}
}

func TestYuanRoundTrip(t *testing.T) {
	var value Yuan
	if err := json.Unmarshal([]byte(`"19.9"`), &value); err != nil {
		t.Fatal(err)
	}
	if value.String() != "19.90" {
		t.Fatalf("yuan: %s", value.String())
	}
	encoded, _ := json.Marshal(value)
	if string(encoded) != `"19.90"` {
		t.Fatalf("json: %s", encoded)
	}
}

func TestPer1kCostRounding(t *testing.T) {
	// 每 1k token 0.008 元 = 8000 微元；1500 token → 12_000 微元。
	if got := per1kCost(1500, 8_000); got != 12_000 {
		t.Fatalf("cost: %d", got)
	}
	if got := per1kCost(0, 8_000); got != 0 {
		t.Fatalf("zero tokens must be free: %d", got)
	}
	if got := per1kCost(1, 1); got != 0 {
		t.Fatalf("rounding: %d", got)
	}
}

func TestPriceUsageRespectsQuotaAndMarkup(t *testing.T) {
	plan := Plan{OverPricePer1K: 10_000} // 0.01 元 / 1k
	usage := Usage{TotalTokens: 1000, Source: UsageFromUpstream}
	cost, billed := priceUsage(usage, plan, decimal4(20_000), true, true) // 2 倍加价，套餐内
	if billed != 0 {
		t.Fatalf("in-quota usage must not be charged: %d", billed)
	}
	if cost != 5_000 {
		t.Fatalf("cost = sell/markup: %d", cost)
	}
	cost, billed = priceUsage(usage, plan, decimal4(10_000), false, true)
	if billed != 10_000 || cost != 10_000 {
		t.Fatalf("overage billing: cost=%d billed=%d", cost, billed)
	}
	cost, billed = priceUsage(usage, plan, decimal4(10_000), false, false)
	if billed != 0 || cost != 10_000 {
		t.Fatalf("overage disabled: cost=%d billed=%d", cost, billed)
	}
}

func TestMarkupParsing(t *testing.T) {
	value, err := parseMarkup("1.5")
	if err != nil || value.String() != "1.5000" {
		t.Fatalf("markup: %v %s", err, value.String())
	}
	for _, raw := range []string{"", "0", "0.05", "101", "abc", "1.23456"} {
		if _, err := parseMarkup(raw); err == nil {
			t.Fatalf("markup %q must be rejected", raw)
		}
	}
}
