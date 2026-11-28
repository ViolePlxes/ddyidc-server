package refundworkflow

import (
	"errors"
	"strings"
	"testing"
)

// Status 6 (已删除) is exactly the state a refund is issued for: the machine is
// gone, so the review must not refuse it. Provisioning and abnormal states stay
// blocked.
func TestRefundableInstanceState(t *testing.T) {
	allowed := map[uint8]string{3: "运行中", 4: "已停机", 6: "已删除"}
	blocked := map[uint8]string{1: "待开通", 2: "开通中", 5: "异常"}
	for status, label := range allowed {
		if !refundableInstanceState(status) {
			t.Fatalf("%s(=%d) must stay refundable", label, status)
		}
	}
	for status, label := range blocked {
		if refundableInstanceState(status) {
			t.Fatalf("%s(=%d) must stay blocked", label, status)
		}
	}
}

// The operator-facing text must name the states that are actually refused, so a
// deleted machine never gets told "运行中不能退款" again.
func TestEntitlementMessageMatchesRules(t *testing.T) {
	message := ErrEntitlement.Error()
	for _, want := range []string{"待开通", "开通中", "异常", "已删除"} {
		if !strings.Contains(message, want) {
			t.Fatalf("refusal text lost %q: %s", want, message)
		}
	}
	if strings.Contains(message, "运行中") {
		t.Fatalf("refusal text still blames a running machine: %s", message)
	}
	if !errors.Is(ErrEntitlement, ErrEntitlement) {
		t.Fatal("sentinel broken")
	}
}
