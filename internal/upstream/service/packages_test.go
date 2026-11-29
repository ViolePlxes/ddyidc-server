package service

import (
	"encoding/json"
	"testing"

	"ddyidc/internal/upstream/provider/contracts"
)

func TestPackageSpecRowsCarryTheSupplierIdentity(t *testing.T) {
	packages := []contracts.PackageSpec{
		{Key: "1:1:1", Name: "1 核 1 G", VCPU: 1, Memory: "1 G", Model: "Xeon", Price: 19, Cycle: "monthly",
			Config: map[string]string{"203": "1", "301": "1001"}},
		{Key: "7:16:24", Name: "16 核 24 G", VCPU: 16, Memory: "24 G", Model: "Xeon Gold", Price: 258, Cycle: "monthly",
			Config: map[string]string{"203": "7", "307": "16024"}},
	}
	rows := packageSpecRows(packages)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	for index, row := range rows {
		if row.PackageKey != packages[index].Key {
			t.Fatalf("row %d package key = %q", index, row.PackageKey)
		}
		if row.PriceMode != "upstream" {
			t.Fatalf("row %d price mode = %q, live pricing must stay in charge", index, row.PriceMode)
		}
		if row.Sort != index {
			t.Fatalf("row %d sort = %d, the cheapest package must come first", index, row.Sort)
		}
		if row.VCPU != packages[index].VCPU || row.Memory != packages[index].Memory {
			t.Fatalf("row %d shape = %d/%s", index, row.VCPU, row.Memory)
		}
		var config map[string]string
		if err := json.Unmarshal([]byte(row.UpstreamConfig), &config); err != nil {
			t.Fatalf("row %d upstream config is not JSON: %v", index, err)
		}
		for key, value := range packages[index].Config {
			if config[key] != value {
				t.Fatalf("row %d lost option %s=%s", index, key, value)
			}
		}
	}
}

func TestPackageSpecRowsRefuseEmptyInput(t *testing.T) {
	if rows := packageSpecRows(nil); len(rows) != 0 {
		t.Fatalf("rows = %d, want none", len(rows))
	}
}
