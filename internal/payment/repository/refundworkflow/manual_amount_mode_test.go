package refundworkflow

import "testing"

func TestManualAmountAllowed(t *testing.T) {
	cases := []struct {
		name         string
		source       string
		machine      bool
		intentAction string
		mode         string
		want         bool
	}{
		{"daily estimate always allowed", "instance", true, "direct_balance", "daily", true},
		{"empty mode keeps the estimate", "instance", true, "direct_balance", "", true},
		{"order refund may choose an amount", "order", false, "", "custom", true},
		{"order refund may pay in full", "order", false, "", "full", true},
		{"machine direct balance may choose an amount", "instance", true, "direct_balance", "custom", true},
		{"machine direct balance may pay in full", "instance", true, "direct_balance", "full", true},
		{"machine upstream refund keeps the daily estimate", "instance", true, "upstream", "custom", false},
		{"machine without a matching intent cannot override", "instance", true, "", "custom", false},
	}
	for _, c := range cases {
		if got := manualAmountAllowed(c.source, c.machine, c.intentAction, c.mode); got != c.want {
			t.Fatalf("%s: manualAmountAllowed(%q,%v,%q,%q)=%v want %v", c.name, c.source, c.machine, c.intentAction, c.mode, got, c.want)
		}
	}
}

// 回归：机器销毁退款 + 直接退余额 + 自定义金额，过去被 ErrInput 拦住。
func TestManualAmountAllowedRegressionForMachineDirectBalance(t *testing.T) {
	if !manualAmountAllowed("instance", true, "direct_balance", "custom") {
		t.Fatal("direct-balance machine refund must accept a custom amount")
	}
}
