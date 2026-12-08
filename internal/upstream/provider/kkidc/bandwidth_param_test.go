package kkidc

import "testing"

// The vendor publishes the bandwidth picker as 500 + bill method. Reading the historical
// optBandwidth slot instead silently priced every configuration at the plan default, so the
// quote never moved when the customer changed bandwidth.
func TestBuyParamsCarriesTheChosenBandwidth(t *testing.T) {
	sel := selection{
		plan: planEntry{
			BillMethod:            flexInt(1),
			DefaultBandwidth:      flexInt(10),
			DefaultProtect:        flexInt(50),
			SystemDiskDefaultSize: flexInt(30),
			LineID:                flexInt(9),
			CPUModelID:            flexInt(1),
			NetTypeID:             flexInt(6),
			CPU:                   flexInt(2),
			Memory:                flexInt(2),
		},
		image: imageVersion{ID: "205"},
		values: map[string]string{
			"501": "100", // bandwidth picker for bill method 1
			"209": "30",
			"211": "205",
		},
	}
	params, err := sel.buyParams(1, "", "")
	if err != nil {
		t.Fatalf("buyParams: %v", err)
	}
	if got := params["bandwidth"]; got != "100" {
		t.Fatalf("bandwidth = %q, want the chosen 100", got)
	}
}
