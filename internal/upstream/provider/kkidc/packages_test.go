package kkidc

import (
	"strconv"
	"testing"

	"ddyidc/internal/upstream/provider/contracts"
)

func TestPackagesCollapsePlansIntoFixedSpecifications(t *testing.T) {
	plans := multiSpecPlans() // four specifications, each sold with both bill methods
	specs := packageSpecs(plans)
	if len(specs) != 4 {
		t.Fatalf("packages = %d, want 4: the bill method must not multiply packages", len(specs))
	}
	provider := New(contracts.Supplier{Token: "key", Secret: testSecret})
	for _, spec := range specs {
		if spec.VCPU <= 0 || spec.Memory == "" || spec.Key == "" || spec.Name == "" {
			t.Fatalf("incomplete package %+v", spec)
		}
		if len(spec.Config) == 0 {
			t.Fatalf("package %s carries no order configuration", spec.Name)
		}
		// A package must be directly quotable once the remaining page defaults are
		// merged in, exactly as the platform does before calling Quote.
		values := specValues(nil)
		for key, value := range spec.Config {
			values[key] = value
		}
		selection, err := provider.selectionFromValues(plans, plans.Plans[0], values, fixtureImages())
		if err != nil {
			t.Fatalf("package %s must resolve to a plan: %v", spec.Name, err)
		}
		if selection.plan.CPU.Int() != spec.VCPU {
			t.Fatalf("package %s resolved to %d cores", spec.Name, selection.plan.CPU.Int())
		}
		if strconv.Itoa(selection.plan.Memory.Int())+" G" != spec.Memory {
			t.Fatalf("package %s resolved to %d G", spec.Name, selection.plan.Memory.Int())
		}
	}
	// Cheapest first: the product page defaults to the first specification.
	if specs[0].VCPU != 1 || specs[0].Memory != "1 G" {
		t.Fatalf("first package = %s, want the smallest one", specs[0].Name)
	}
}

func TestPackagesDisambiguateIdenticalShapesOnDifferentProcessors(t *testing.T) {
	plans := multiSpecPlans()
	duplicate := plans.Plans[0]
	duplicate.CPUModelID = flexInt(7)
	duplicate.CPUModelName = "Xeon Gold"
	plans.Plans = append(plans.Plans, duplicate)
	specs := packageSpecs(plans)
	if len(specs) != 5 {
		t.Fatalf("packages = %d, want 5", len(specs))
	}
	names := map[string]int{}
	for _, spec := range specs {
		names[spec.Name]++
	}
	for name, count := range names {
		if count > 1 {
			t.Fatalf("package name %q appears %d times", name, count)
		}
	}
}

func TestPackagesSkipSoldOutShapes(t *testing.T) {
	plans := multiSpecPlans()
	for index := range plans.Plans {
		plans.Plans[index].IsSellout = flexInt(1)
	}
	if specs := packageSpecs(plans); len(specs) != 0 {
		t.Fatalf("sold-out plans produced %d packages", len(specs))
	}
}
