package product

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	repository "ddyidc/internal/product/repository"
	upstreamcontracts "ddyidc/internal/upstream/provider/contracts"
)

// The storefront must never let a visitor map a product to its supplier. These tests fail as
// soon as an upstream identifier is added back to a public projection.
var forbiddenPublicKeys = []string{
	"supplierId", "supplierName", "upstreamProductId", "upstreamStock",
	"moduleType", "infoSource", "cost", "procurementCeiling", "upstreamUrl",
}

func assertNoForbiddenKeys(t *testing.T, label string, raw []byte) {
	t.Helper()
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("%s: response is not JSON: %v", label, err)
	}
	var walk func(any)
	walk = func(value any) {
		switch typed := value.(type) {
		case map[string]any:
			for key, child := range typed {
				for _, forbidden := range forbiddenPublicKeys {
					if strings.EqualFold(key, forbidden) {
						t.Fatalf("%s: public payload still exposes %q", label, key)
					}
				}
				walk(child)
			}
		case []any:
			for _, child := range typed {
				walk(child)
			}
		case string:
			if strings.HasPrefix(strings.ToLower(typed), "http://") || strings.HasPrefix(strings.ToLower(typed), "https://") {
				t.Fatalf("%s: public payload contains an external URL %q", label, typed)
			}
		}
	}
	walk(payload)
}

func TestPublicProductListHidesUpstream(t *testing.T) {
	stock := 12
	values := []*repository.PublicProduct{{
		ID: "42", GroupID: "7", ParentGroupID: "0", GroupName: "云服务器", Name: "宁波云服务器-A型",
		SupplierID: "PRIVATE_SUPPLIER", UpstreamProductID: 99, ModuleType: "dcimcloud",
		Stock: &stock, UpstreamStock: 9975, Summary: "s", Description: "d", Price: 50, Cycle: "monthly", Sort: 1,
	}}

	raw, err := json.Marshal(publicProducts(values))
	if err != nil {
		t.Fatal(err)
	}
	assertNoForbiddenKeys(t, "list", raw)
	if strings.Contains(string(raw), "9975") {
		t.Fatalf("list leaks the upstream stock: %s", raw)
	}
}

func TestPublicProductDetailHidesUpstream(t *testing.T) {
	stock := 12
	detail := publicProductDetail(publicDetailFields{
		ID: "42", GroupID: "7", ParentGroupID: "0", Name: "宁波云服务器-A型",
		Summary: "s", Description: "d", GroupName: "云服务器", Price: 50, Cycle: "monthly", Sort: 1,
		Stock: &stock, Config: map[string]string{"cpu": "4"}, ConfigOptions: []upstreamcontracts.ConfigOption{},
		Specs: []map[string]any{}, CatalogSpec: map[string]any{"id": "818386780896"}, Configurable: true,
	})

	raw, err := json.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	assertNoForbiddenKeys(t, "detail", raw)
}

// A regression guard for the source itself: the public handlers must not reintroduce the
// upstream identifiers by hand.
func TestPublicHandlersDoNotRenderUpstreamIdentifiers(t *testing.T) {
	for name, body := range map[string]string{
		"publicProducts":      grepPublicBlock(t, "func publicProducts("),
		"publicProductDetail": grepPublicBlock(t, "func publicProductDetail("),
	} {
		for _, forbidden := range forbiddenPublicKeys {
			if strings.Contains(body, `"`+forbidden+`"`) {
				t.Fatalf("%s still renders %q", name, forbidden)
			}
		}
	}
}

// grepPublicBlock returns the source text of the function that starts at marker up to the next
// top-level declaration, which is enough to check the literal keys it renders.
func grepPublicBlock(t *testing.T, marker string) string {
	t.Helper()
	source := readHandlerSource(t)
	start := strings.Index(source, marker)
	if start < 0 {
		t.Fatalf("marker %q not found", marker)
	}
	rest := source[start:]
	if end := strings.Index(rest[1:], "\nfunc "); end >= 0 {
		return rest[:end+1]
	}
	return rest
}

func readHandlerSource(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the test source")
	}
	body, err := os.ReadFile(filepath.Join(filepath.Dir(file), "handler.go"))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}
