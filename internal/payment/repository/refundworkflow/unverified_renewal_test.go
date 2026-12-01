package refundworkflow

import (
	balance "ddyidc/internal/billing/balance"
	"errors"
	"testing"
	"time"
)

// All IDs and amounts below are synthetic. The shape mirrors the reported
// defect: a one-month purchase, a paid one-month renewal still being verified,
// and a machine expiry the supplier sync already moved one month ahead.
var (
	unverifiedZone     = time.FixedZone("CST", 8*3600)
	unverifiedStart    = time.Date(2026, 1, 5, 10, 0, 0, 0, unverifiedZone)
	unverifiedRenewal  = time.Date(2026, 2, 4, 10, 0, 0, 0, unverifiedZone)
	unverifiedExpiry   = time.Date(2026, 3, 6, 10, 0, 0, 0, unverifiedZone)
	unverifiedApplied  = time.Date(2026, 2, 8, 7, 45, 4, 0, unverifiedZone)
	unverifiedZeroFees = Fees{Setup: "0.00", Installation: "0.00", Handling: "0.00", Gift: "0.00", Traffic: "0.00", ValueAdded: "0.00", Evidence: "合成数据：未核实续费回归"}
)

func timePtr(t time.Time) *time.Time { return &t }

// The frozen snapshot of the defect: one monthly period stretched over two
// months. It used to be capped at 30 days and quoted as zero; it must now be
// refused so nobody approves a silent zero.
func TestStretchedMonthlyPeriodIsRefusedNotZero(t *testing.T) {
	snapshot := Snapshot{Paid: 3900, Periods: []Period{{BillingCycle: "monthly", Paid: 3900, Start: timePtr(unverifiedStart), End: timePtr(unverifiedExpiry)}}}
	calc, err := Calculate(snapshot, unverifiedApplied, unverifiedZeroFees)
	if !errors.Is(err, ErrPeriodMismatch) {
		t.Fatalf("stretched period must be refused, got %+v %v", calc, err)
	}
	if !errors.Is(err, ErrCalculation) {
		t.Fatal("callers that only know ErrCalculation must keep refusing")
	}
	if errors.Is(err, ErrRenewalUnverified) || errors.Is(ErrCalculation, ErrPeriodMismatch) {
		t.Fatal("sentinels must stay distinct")
	}
}

// After the renewal is verified the machine has two periods: the expired
// purchase refunds nothing and the renewal refunds 26 of its 30 days.
func TestVerifiedRenewalRefundsRemainingDays(t *testing.T) {
	snapshot := Snapshot{Paid: 7800, Periods: []Period{
		{BillingCycle: "monthly", Paid: 3900, Start: timePtr(unverifiedStart), End: timePtr(unverifiedRenewal)},
		{BillingCycle: "monthly", RenewalID: 1, Paid: 3900, Start: timePtr(unverifiedRenewal), End: timePtr(unverifiedExpiry)},
	}}
	calc, err := Calculate(snapshot, unverifiedApplied, unverifiedZeroFees)
	if err != nil {
		t.Fatal(err)
	}
	if calc.Periods[0].Refund != 0 || calc.Periods[0].UsedDays != 30 {
		t.Fatalf("expired purchase period: %+v", calc.Periods[0])
	}
	r := calc.Periods[1]
	if r.TotalDays != 30 || r.UsedDays != 4 || r.RemainingDays != 26 || r.Refund != 3380 || calc.Refund.String() != "33.80" {
		t.Fatalf("renewal period: %+v refund=%s", r, calc.Refund.String())
	}
	// Not started yet: applied inside the purchase month, the renewal is whole.
	early := time.Date(2026, 1, 29, 9, 30, 0, 0, unverifiedZone)
	calc, err = Calculate(snapshot, early, unverifiedZeroFees)
	if err != nil {
		t.Fatal(err)
	}
	if calc.Periods[1].UsedDays != 0 || calc.Periods[1].Refund != 3900 || calc.Periods[0].RemainingDays != 6 || calc.Periods[0].Refund != 780 {
		t.Fatalf("unstarted renewal: %+v", calc.Periods)
	}
}

// Ordinary single-cycle purchases keep their exact previous results, including
// 28-day and 31-day calendar months and 92-day quarters.
func TestSingleCycleQuotesUnchanged(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		cycle  string
		days   int
		paid   balance.Money
		refund balance.Money
	}{
		{"monthly", 28, 3000, 2700}, {"monthly", 31, 3000, 2900}, {"monthly", 31, 3900, 3770},
		{"quarterly", 92, 9000, 8900}, {"semiannually", 181, 18000, 17900}, {"annually", 366, 36500, 36400},
	} {
		end := start.Add(time.Duration(tt.days) * 24 * time.Hour)
		snap := Snapshot{Paid: tt.paid, Periods: []Period{{BillingCycle: tt.cycle, Paid: tt.paid, Start: &start, End: &end}}}
		calc, err := Calculate(snap, start.Add(time.Hour), unverifiedZeroFees)
		if err != nil || calc.Refund != tt.refund {
			t.Fatalf("%+v: %+v %v", tt, calc, err)
		}
		// Expired is still zero, never an error.
		calc, err = Calculate(snap, end.Add(time.Hour), unverifiedZeroFees)
		if err != nil || calc.Refund != 0 {
			t.Fatalf("expired %+v: %+v %v", tt, calc, err)
		}
	}
	// A provider clock up to one day past the longest calendar month is tolerated.
	end := start.Add(32 * 24 * time.Hour)
	snap := Snapshot{Paid: 3000, Periods: []Period{{BillingCycle: "monthly", Paid: 3000, Start: &start, End: &end}}}
	if _, err := Calculate(snap, start.Add(time.Hour), unverifiedZeroFees); err != nil {
		t.Fatal("32-day provider month refused", err)
	}
	end = end.Add(time.Second)
	snap.Periods[0].End = &end
	if _, err := Calculate(snap, start.Add(time.Hour), unverifiedZeroFees); !errors.Is(err, ErrPeriodMismatch) {
		t.Fatal("33-day monthly period accepted", err)
	}
	// Explicit billing days are evidence on their own and are never second-guessed.
	snap.Periods[0].BillingDays = 33
	if _, err := Calculate(snap, start.Add(time.Hour), unverifiedZeroFees); err != nil {
		t.Fatal("explicit billing days refused", err)
	}
}

// A quarterly renewal of a monthly purchase is billed by its own cycle.
func TestRenewalCycleDefaults(t *testing.T) {
	for cycle, days := range map[string]int64{"monthly": 30, "quarterly": 90, "semiannually": 180, "annually": 365, "biennially": 730, "triennially": 1095} {
		if defaultPurchasedDays(cycle) != days || longestCalendarDays(cycle) <= days {
			t.Fatalf("%s: %d/%d", cycle, defaultPurchasedDays(cycle), longestCalendarDays(cycle))
		}
	}
	start := time.Date(2026, 4, 1, 8, 0, 0, 0, unverifiedZone)
	end := start.AddDate(0, 3, 0)
	snap := Snapshot{Paid: 30000, Periods: []Period{{BillingCycle: "quarterly", RenewalID: 1, Paid: 30000, Start: &start, End: &end}}}
	calc, err := Calculate(snap, start.Add(time.Hour), unverifiedZeroFees)
	if err != nil || calc.Periods[0].TotalDays != 90 || calc.Refund != 29666 {
		t.Fatalf("quarterly renewal: %+v %v", calc, err)
	}
	snap.Periods[0].BillingCycle = "monthly"
	if _, err := Calculate(snap, start.Add(time.Hour), unverifiedZeroFees); !errors.Is(err, ErrPeriodMismatch) {
		t.Fatal("quarterly span labelled monthly must be refused", err)
	}
}

func TestWarningErrorNamesUnverifiedRenewal(t *testing.T) {
	if !errors.Is(warningError([]string{renewalUnverifiedWarning + "：续费单 1 状态 verifying"}), ErrRenewalUnverified) {
		t.Fatal("unverified renewal warning lost")
	}
	if err := warningError([]string{"机器服务起止日期缺失，需核实原始账单"}); err != ErrCalculation {
		t.Fatal("other warnings keep the generic refusal", err)
	}
}
