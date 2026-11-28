package refundworkflow

import (
	balance "ddyidc/internal/billing/balance"
	"testing"
)

// 一次买两台 78 元（2 × 39），单台退款基数必须是 39，而不是整行 78。
func TestPerUnitSplitsLineAcrossMachines(t *testing.T) {
	cases := []struct {
		name   string
		amount balance.Money
		units  int64
		want   balance.Money
	}{
		{"two machines, 78 total", 7800, 2, 3900},
		{"single machine untouched", 3900, 1, 3900},
		{"quantity zero guarded", 3900, 0, 3900},
		{"three machines rounds down", 10000, 3, 3333},
	}
	for _, c := range cases {
		if got := perUnit(c.amount, c.units); got != c.want {
			t.Fatalf("%s: perUnit(%d,%d)=%d want %d", c.name, c.amount, c.units, got, c.want)
		}
	}
}

// 同一张订单两台各提一笔，金额相加不能超过实付。
func TestOrderRefundCeilingComparesSum(t *testing.T) {
	cases := []struct {
		name    string
		first   string
		second  string
		ceiling balance.Money
		want    bool
	}{
		{"old wrong amounts exceed the order", "57.20", "57.20", 7800, true},
		{"per machine share stays inside", "28.60", "28.60", 7800, false},
		{"exactly the paid amount is allowed", "39.00", "39.00", 7800, false},
		{"one cent over is refused", "39.01", "39.00", 7800, true},
		{"broken amount fails closed", "oops", "1.00", 7800, true},
	}
	for _, c := range cases {
		if got := sumExceeds(c.first, c.second, c.ceiling); got != c.want {
			t.Fatalf("%s: sumExceeds(%q,%q,%d)=%v want %v", c.name, c.first, c.second, c.ceiling, got, c.want)
		}
	}
}
