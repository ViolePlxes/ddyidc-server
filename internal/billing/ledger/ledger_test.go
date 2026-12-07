package ledger

import (
	"context"
	"testing"
	"time"
)

func TestPeriodOfUsesUTC(t *testing.T) {
	// 2026-01-01 00:30 in +08:00 is still December in UTC, which keeps the period stable
	// regardless of the operator time zone.
	local := time.Date(2026, 1, 1, 0, 30, 0, 0, time.FixedZone("CST", 8*3600))
	if got := PeriodOf(local); got != "2025-12" {
		t.Fatalf("PeriodOf(%v) = %q, want 2025-12", local, got)
	}
	if got := PeriodOf(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)); got != "2026-12" {
		t.Fatalf("PeriodOf december = %q, want 2026-12", got)
	}
}

func TestValidateRejectsIncompleteEntries(t *testing.T) {
	cases := []struct {
		name  string
		entry Entry
	}{
		{"no customer", Entry{Kind: KindRenewal, OrderID: 1, AmountCents: 100}},
		{"no kind", Entry{CustomerID: 1, OrderID: 1, AmountCents: 100}},
		{"no amount", Entry{CustomerID: 1, Kind: KindRenewal, OrderID: 1}},
		{"no anchor", Entry{CustomerID: 1, Kind: KindRenewal, AmountCents: 100}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := validate(tc.entry); err == nil {
				t.Fatalf("validate(%+v) accepted an incomplete entry", tc.entry)
			}
		})
	}
	valid := Entry{CustomerID: 1, Kind: KindRenewal, OrderID: 7, AmountCents: 4000}
	if err := validate(valid); err != nil {
		t.Fatalf("validate(valid) = %v", err)
	}
	if err := validate(Entry{CustomerID: 1, Kind: KindRenewal, InstanceID: 7, AmountCents: -4000}); err != nil {
		t.Fatalf("a reversal anchored on the instance must be valid: %v", err)
	}
}

func TestSumKeepsChargeAndReversalBalanced(t *testing.T) {
	entries := []Entry{
		{AmountCents: 4000},
		{AmountCents: 6000},
		{AmountCents: -4000},
	}
	if got := Sum(entries); got != 6000 {
		t.Fatalf("Sum = %d, want 6000", got)
	}
	if got := Sum(nil); got != 0 {
		t.Fatalf("Sum(nil) = %d, want 0", got)
	}
}

func TestReverseRejectsZeroAmount(t *testing.T) {
	if _, err := Reverse(context.Background(), nil, 1, 0, "reason", time.Now()); err != ErrInvalidEntry {
		t.Fatalf("Reverse with nil tx = %v, want ErrInvalidEntry", err)
	}
}
