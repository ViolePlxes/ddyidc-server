package kkidc

import (
	"context"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	"ddyidc/internal/upstream/provider/contracts"
)

// TestLiveReadOnly probes the production kkidc agent account through this adapter.
//
// It is skipped unless KKIDC_LIVE=1 and the credentials are provided through the
// environment (never through a file in the repository):
//
//	$env:KKIDC_LIVE="1"; $env:KKIDC_API_KEY="..."; $env:KKIDC_API_SECRET="..."
//	go test ./internal/upstream/provider/kkidc/ -run TestLiveReadOnly -v -count=1
//
// Only read-only endpoints are touched: enable_line_list, plan_list,
// enable_mirror_list, inventory and query_price. No machine is created, renewed or
// modified, and no endpoint that charges money is called.
//
// The vendor publishes no sandbox, so this smoke test is the only way to prove the
// signature, the catalogue shape and the run-time configuration rules against the
// real API before an operator authorises a charged open.
func TestLiveReadOnly(t *testing.T) {
	if os.Getenv("KKIDC_LIVE") != "1" {
		t.Skip("set KKIDC_LIVE=1 with KKIDC_API_KEY/KKIDC_API_SECRET to probe the production API read-only")
	}
	key, secret := os.Getenv("KKIDC_API_KEY"), os.Getenv("KKIDC_API_SECRET")
	if key == "" || secret == "" {
		t.Skip("KKIDC_API_KEY/KKIDC_API_SECRET not configured")
	}
	provider := New(contracts.Supplier{Type: "kkidc", URL: os.Getenv("KKIDC_BASE_URL"), Token: key, Secret: secret})
	if provider.api == nil {
		t.Fatal("client could not be built")
	}
	if os.Getenv("KKIDC_LIVE_DIRECT") == "1" {
		provider.api.HTTP = &http.Client{Timeout: 30 * time.Second}
		t.Log("direct transport: outbound IP policy bypassed for this smoke test only")
	}
	ctx := context.Background()

	// 1. Signature and credentials: the catalogue call is the connection test.
	if err := provider.Auth(); err != nil {
		t.Fatalf("connection test failed: %v", err)
	}
	t.Log("connection test passed (signature + Identity header accepted)")

	// 2. Catalogue: one product per line.
	products, err := provider.GetProductList()
	if err != nil {
		t.Fatalf("catalogue failed: %v", err)
	}
	t.Logf("catalogue: %d products (lines)", len(products))
	if len(products) < 10 {
		t.Fatalf("catalogue returned only %d products", len(products))
	}
	lineID := products[0].ID
	for _, product := range products {
		if product.Price < products[0].Price {
			lineID = product.ID
		}
		assertNeutralText(t, "live catalogue name", product.Name)
	}

	// 3. Configuration schema for a line.
	detail, err := provider.GetProductDetail(lineID)
	if err != nil {
		t.Fatalf("product detail failed: %v", err)
	}
	t.Logf("line %d detail: %d options, from %.2f", lineID, len(detail.ConfigOptions), detail.Price)
	if len(detail.ConfigOptions) == 0 {
		t.Fatal("configuration schema is empty")
	}

	// 4. Order page: cycles and image picker, four read-only price queries.
	page, err := provider.GetOrderPage(lineID)
	if err != nil {
		t.Fatalf("order page failed: %v", err)
	}
	t.Logf("order page: %d cycles, %d images, %d image groups", len(page.Cycles), len(page.Images), len(page.ImageGroups))
	if len(page.Cycles) == 0 || len(page.Images) == 0 {
		t.Fatal("order page is missing cycles or images")
	}

	// 5. The documented reference configuration: 厦门BGP 2C4G / 10M / 50G / 30G.
	// Its monthly list price is the number operations expect to see (158 CNY at the
	// time of writing); the vendor may reprice, so the value is logged and only the
	// positive-cost invariant is asserted.
	plans, err := provider.linePlans(ctx, 1)
	if err != nil {
		t.Fatalf("line 1 plans failed: %v", err)
	}
	groups, index, err := provider.lineImages(ctx, 1)
	if err != nil {
		t.Fatalf("line 1 images failed: %v", err)
	}
	defaultImage := defaultImageID(groups)
	if plan, ok := findPlan(plans, 2, 4); ok && defaultImage > 0 {
		selected, err := provider.selectionFromValues(plans, plan, map[string]string{
			strconv.Itoa(optImage): strconv.Itoa(defaultImage),
		}, index)
		if err != nil {
			t.Fatalf("reference selection failed: %v", err)
		}
		original, cost, err := provider.quoteOnce(ctx, selected, 1)
		if err != nil {
			t.Fatalf("reference quote failed: %v", err)
		}
		t.Logf("reference 2C4G/10M/50G/30G monthly: list %.2f, agent cost %.2f", original, cost)
		if original <= 0 {
			t.Fatal("reference quote returned no list price")
		}
		if cost > 0 && original < cost {
			t.Fatalf("list price %.2f is below agent cost %.2f", original, cost)
		}
	} else {
		t.Log("line 1 no longer publishes a 2C4G plan; reference quote skipped")
	}

	// 6. Lines whose only protection tier is zero: the request must omit `protect`
	// because numeric zero does not participate in the signature. This is the open
	// question the task book left for a live check.
	for _, product := range products {
		linePlans, err := provider.linePlans(ctx, product.ID)
		if err != nil {
			t.Logf("line %d plans skipped: %v", product.ID, err)
			continue
		}
		reference, ok := referencePlan(linePlans.Plans)
		if !ok || reference.DefaultProtect.Int() != 0 {
			continue
		}
		groups, index, err := provider.lineImages(ctx, product.ID)
		if err != nil || defaultImageID(groups) == 0 {
			continue
		}
		selected, err := provider.selectionFromValues(linePlans, reference, map[string]string{
			strconv.Itoa(optImage): strconv.Itoa(defaultImageID(groups)),
		}, index)
		if err != nil {
			t.Logf("line %d zero-protection selection failed: %v", product.ID, err)
			continue
		}
		original, cost, err := provider.quoteOnce(ctx, selected, 1)
		if err != nil {
			t.Fatalf("line %d zero-protection quote failed: %v", product.ID, err)
		}
		t.Logf("line %d zero-protection quote accepted: list %.2f, agent cost %.2f", product.ID, original, cost)
		break
	}

	// 7. Stock probe.
	if resource, err := provider.GetProductResource(lineID); err != nil {
		t.Logf("inventory probe skipped: %v", err)
	} else {
		t.Logf("inventory: %s = %s", resource.Name, resource.Version)
	}

	// 8. Traffic-billed plan: bandwidth bounds come from traffic_rules instead of
	// bandwidth_rules, which is a separate code path.
	for _, product := range products {
		linePlans, err := provider.linePlans(ctx, product.ID)
		if err != nil {
			continue
		}
		var traffic planEntry
		found := false
		for _, plan := range linePlans.Plans {
			if !plan.sellout() && plan.BillMethod.Int() == 2 {
				traffic, found = plan, true
				break
			}
		}
		if !found {
			continue
		}
		groups, index, err := provider.lineImages(ctx, product.ID)
		if err != nil || defaultImageID(groups) == 0 {
			continue
		}
		selected, err := provider.selectionFromValues(linePlans, traffic, map[string]string{
			strconv.Itoa(optImage): strconv.Itoa(defaultImageID(groups)),
		}, index)
		if err != nil {
			t.Fatalf("line %d traffic selection failed: %v", product.ID, err)
		}
		original, cost, err := provider.quoteOnce(ctx, selected, 1)
		if err != nil {
			t.Fatalf("line %d traffic quote failed: %v", product.ID, err)
		}
		t.Logf("line %d traffic-billed quote accepted: list %.2f, agent cost %.2f", product.ID, original, cost)
		break
	}
}

func findPlan(plans *planListData, cpu, memory int) (planEntry, bool) {
	for _, plan := range plans.Plans {
		if plan.sellout() {
			continue
		}
		if plan.CPU.Int() == cpu && plan.Memory.Int() == memory {
			return plan, true
		}
	}
	return planEntry{}, false
}
