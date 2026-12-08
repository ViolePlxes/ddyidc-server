package admintodo

import (
	"strings"
	"testing"
)

// The manual-product queue must say what opened the row and show the amount in yuan, like the
// other queues do.
func TestManualProductProjectionExplainsTriggerAndUsesYuan(t *testing.T) {
	projection := manualProductProjection()

	for _, column := range []string{" kind", " change_no", " target_name"} {
		if !strings.Contains(projection, column) {
			t.Fatalf("projection is missing %q: %s", column, projection)
		}
	}
	if strings.Contains(projection, "CAST(o.pay_amount AS CHAR)") {
		t.Fatal("projection still sends the raw cents amount")
	}
	if !strings.Contains(projection, "pay_amount/100") {
		t.Fatal("projection must convert cents to yuan")
	}

	parts := strings.Split(projection, "UNION ALL")
	if len(parts) != 2 {
		t.Fatalf("projection shape changed: %d", len(parts))
	}
	// Both branches must expose the same number of columns, otherwise the union fails.
	if countColumns(parts[0]) != countColumns(parts[1]) {
		t.Fatalf("union column mismatch: instance=%d order=%d", countColumns(parts[0]), countColumns(parts[1]))
	}
	if !strings.Contains(parts[1], "'order','',''") {
		t.Fatal("order branch must fill kind/change/target so the union stays aligned")
	}
}

// countColumns counts the projected expressions in the branch; every branch starts its select
// with the id projection and the helpers append one expression per literal segment.
func countColumns(branch string) int {
	return strings.Count(branch, "`") / 2
}
