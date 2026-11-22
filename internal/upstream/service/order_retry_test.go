package service

import (
	"ddyidc/internal/upstream/provider/contracts"
	"testing"
)

func TestPreflightRetryable(t *testing.T) {
	const unit = "order.unit_procurements"
	cases := []struct {
		name     string
		table    string
		evidence *contracts.ProcurementFailure
		want     bool
	}{
		{"quote timeout", unit, &contracts.ProcurementFailure{Stage: "quote", Code: "timeout"}, true},
		{"quote network", unit, &contracts.ProcurementFailure{Stage: "quote", Code: "network"}, true},
		{
			// The admission gate aborts before the request is written. This is the
			// INS194495872943 incident: previously it parked the paid order at
			// "unknown" with no retry at all.
			name: "queue wait never wrote the request", table: unit,
			evidence: &contracts.ProcurementFailure{Stage: "queue", Code: "timeout", RequestWritten: false},
			want:     true,
		},
		{
			// A settle that may have been written must never be replayed blindly;
			// that is what keeps an uncertain delivery from buying a second machine.
			name: "settle may have reached the supplier", table: unit,
			evidence: &contracts.ProcurementFailure{Stage: "cart_settle", Code: "timeout"},
			want:     false,
		},
		{
			name: "queue stage that somehow wrote", table: unit,
			evidence: &contracts.ProcurementFailure{Stage: "queue", Code: "timeout", RequestWritten: true},
			want:     false,
		},
		{
			name: "request reached the supplier", table: unit,
			evidence: &contracts.ProcurementFailure{Stage: "cart_settle", Code: "timeout", RequestWritten: true},
			want:     false,
		},
		{
			name: "business rejection", table: unit,
			evidence: &contracts.ProcurementFailure{Stage: "cart_settle", Code: "supplier_rejected", HTTPStatus: 400, RequestWritten: true},
			want:     false,
		},
		{
			name: "payment stage is never auto retried", table: unit,
			evidence: &contracts.ProcurementFailure{Stage: "payment", Code: "timeout"},
			want:     false,
		},
		{"other table", "order.upstream_orders", &contracts.ProcurementFailure{Stage: "queue", Code: "timeout"}, false},
		{"nil evidence", unit, nil, false},
	}
	for _, c := range cases {
		if got := preflightRetryable(c.table, c.evidence); got != c.want {
			t.Fatalf("%s: preflightRetryable()=%v want %v", c.name, got, c.want)
		}
	}
}
