package refundworkflow

import (
	balance "ddyidc/internal/billing/balance"
	"testing"
	"time"
)

func sampleCalculation() Calculation {
	start := time.Date(2026, 11, 21, 11, 16, 39, 0, time.UTC)
	end := time.Date(2026, 12, 21, 11, 16, 39, 0, time.UTC)
	return Calculation{
		Policy: "IDC_DAILY_BALANCE_V1",
		Paid:   balance.Money(7800),
		Periods: []PeriodQuote{{
			Period:        Period{Paid: balance.Money(7800), Start: &start, End: &end},
			TotalDays:     30,
			UsedDays:      8,
			RemainingDays: 22,
			Service:       balance.Money(7800),
			Refund:        balance.Money(5720),
		}},
		Unused: balance.Money(5720),
		Refund: balance.Money(5720),
	}
}

// 手动指定 28.60 时，明细必须跟着改：余额入账、发票登记、订单分摊三者读的是不同字段。
func TestSelectAmountKeepsPeriodSharesInSync(t *testing.T) {
	got, err := SelectAmount(sampleCalculation(), "custom", "28.60")
	if err != nil {
		t.Fatal(err)
	}
	if got.Refund.String() != "28.60" {
		t.Fatalf("total not applied: refund=%s", got.Refund)
	}
	if got.Periods[0].Refund.String() != "28.60" {
		t.Fatalf("period share still %s, invoice would record the daily estimate", got.Periods[0].Refund)
	}
	if got.Policy != "IDC_MANUAL_CUSTOM_BALANCE_V1" {
		t.Fatalf("policy not recorded: %s", got.Policy)
	}
}

func TestSelectAmountFullUsesPaid(t *testing.T) {
	got, err := SelectAmount(sampleCalculation(), "full", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Refund.String() != "78.00" || got.Periods[0].Refund.String() != "78.00" {
		t.Fatalf("full refund mismatch: total=%s period=%s", got.Refund, got.Periods[0].Refund)
	}
}

// 明细之间按原来的日估算比例分配，余数落在最后一段，总和精确等于选定金额。
func TestRedistributeRefundSplitsAcrossPeriods(t *testing.T) {
	calc := sampleCalculation()
	second := calc.Periods[0]
	second.Refund = balance.Money(2860)
	calc.Periods = append(calc.Periods, second)
	calc.Refund = 5720

	got := redistributeRefund(calc, balance.Money(3001))
	if got.Periods[0].Refund+got.Periods[1].Refund != 3001 {
		t.Fatalf("shares must add up to the chosen amount: %d+%d", got.Periods[0].Refund, got.Periods[1].Refund)
	}
	if got.Periods[0].Refund == 0 || got.Periods[1].Refund == 0 {
		t.Fatalf("proportional split collapsed: %d/%d", got.Periods[0].Refund, got.Periods[1].Refund)
	}
	if got.Refund != 3001 {
		t.Fatalf("total not applied: %d", got.Refund)
	}
}

// 已用尽、日估算为 0 时，人工决定的金额仍然要落到明细上，否则发票会登记 0。
func TestRedistributeRefundHandlesFullyUsedPeriod(t *testing.T) {
	calc := sampleCalculation()
	calc.Periods[0].Refund = 0
	calc.Refund = 0

	got := redistributeRefund(calc, balance.Money(1000))
	if got.Periods[0].Refund != 1000 || got.Refund != 1000 {
		t.Fatalf("fully used period lost the manual amount: period=%d total=%d", got.Periods[0].Refund, got.Refund)
	}
}
