package kkidc

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"ddyidc/internal/upstream/provider/contracts"
)

const testSecret = "0123456789abcdef0123456789abcdef"

func TestRequestBodySendsIntegersAsNumbers(t *testing.T) {
	// The live endpoint rejected `sign_type:"1"` with "签名类型不能为空！", so the
	// body must carry the documented integer types while JSON-in-string fields stay
	// strings.
	raw, err := encodeBody(map[string]string{
		"sign_type":        "1",
		"sign":             "a614a0429424787bcac735d6116283d2",
		"line_id":          "12",
		"mirror_id":        "0015",
		"client_token":     "dyunit77",
		"system_disk_data": `{"type":"SSD","size":30}`,
	})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, key := range []string{"sign_type", "line_id"} {
		if _, ok := body[key].(float64); !ok {
			t.Fatalf("%s must be a JSON number, got %T", key, body[key])
		}
	}
	for _, key := range []string{"sign", "mirror_id", "client_token", "system_disk_data"} {
		if _, ok := body[key].(string); !ok {
			t.Fatalf("%s must stay a JSON string, got %T", key, body[key])
		}
	}
}

func TestReinstallRestoresZeroPaddedMirrorID(t *testing.T) {
	// Observed live: the platform hands the action the numeric option value (207)
	// while the vendor publishes "0207"; sending 207 answers "当前镜像暂不支持" and
	// the reinstall is refused.
	cases := map[string]string{"207": "0207", "15": "0015", "601": "0601", " 3 ": "0003", "": "", "abc": "", "0": ""}
	for input, want := range cases {
		if got := mirrorIDForOption(input); got != want {
			t.Fatalf("mirrorIDForOption(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestDefaultImageSkipsWindows(t *testing.T) {
	// A 1C1G plan cannot run Windows; the picker's default must therefore be a
	// Linux version even when Windows is the first group the vendor returns.
	groups := []contracts.ImageGroup{
		{Name: "Windows", Child: []contracts.ConfigOptionValue{{ID: 601, Name: "Windows_Server_2019_x64"}}},
		{Name: "Ubuntu", Child: []contracts.ConfigOptionValue{{ID: 201, Name: "Ubuntu_22.04_x64"}}},
	}
	if got := defaultImageID(groups); got != 201 {
		t.Fatalf("default image = %d, want the Linux version", got)
	}
	onlyWindows := []contracts.ImageGroup{{Name: "Windows", Child: []contracts.ConfigOptionValue{{ID: 601, Name: "Windows_Server_2019_x64"}}}}
	if got := defaultImageID(onlyWindows); got != 601 {
		t.Fatalf("a Windows-only line must still offer its single image, got %d", got)
	}
}

func TestSelectionRefusesWindowsBelowFourGigabytes(t *testing.T) {
	// The vendor answered a real 1C1G purchase with "所选实例内存＜4G，无法稳定运行
	// Windows": the module must refuse it locally instead of reaching a charged call.
	small := fixturePlans()
	small.Plans[0].Memory = flexInt(1)
	p := New(contracts.Supplier{Token: "key", Secret: testSecret})
	windows := map[int]imageVersion{601: {ID: "0601", Name: "Windows_Server_2019_x64"}}
	values := fullValues()
	values["205"] = "1"
	values["211"] = "601"
	if _, err := p.selectionFromValues(small, small.Plans[0], values, windows); err == nil {
		t.Fatal("Windows on 1 GB memory must be refused before the charged call")
	}
	// The same image is fine once the plan has 4 GB.
	bigger := fixturePlans()
	bigger.Plans[0].Memory = flexInt(4)
	values4 := fullValues()
	values4["211"] = "601"
	if _, err := p.selectionFromValues(bigger, bigger.Plans[0], values4, windows); err != nil {
		t.Fatalf("Windows on 4 GB memory must be accepted: %v", err)
	}
}

func TestSignMatchesVendorRules(t *testing.T) {
	// Independent vector: md5("line_id=1&months=3&request_time=…&key=<secret>").
	params := map[string]string{
		"line_id":      "1",
		"months":       "3",
		"request_time": "2024-04-01 00:00:00",
		"sign_type":    "1",
	}
	const want = "a614a0429424787bcac735d6116283d2"
	if got := Sign(params, testSecret); got != want {
		t.Fatalf("signature = %s, want %s", got, want)
	}
}

func TestParamsOmitZeroAndEmptyValues(t *testing.T) {
	// The body builder never emits a zero or an empty value, which is why the
	// signature input can never disagree with what the vendor receives.
	params := map[string]string{}
	putInt(params, "protect", 0)
	putString(params, "client_token", "   ")
	if len(params) != 0 {
		t.Fatalf("zero and blank parameters must be dropped: %v", params)
	}
	putInt(params, "protect", 50)
	putString(params, "client_token", " dy1 ")
	if params["protect"] != "50" || params["client_token"] != "dy1" {
		t.Fatalf("params = %v", params)
	}
}

func TestSignIsOrderIndependent(t *testing.T) {
	first := Sign(map[string]string{"b": "2", "a": "1", "c": "3"}, testSecret)
	second := Sign(map[string]string{"c": "3", "a": "1", "b": "2"}, testSecret)
	if first != second {
		t.Fatal("signature must only depend on the sorted parameters")
	}
}

func TestSecretEncryptionMatchesVendorProtocol(t *testing.T) {
	// Independent vector: node crypto aes-256-ecb + pkcs7 -> base64 -> urlencode.
	const want = "3f%2FOgHTyuF1ZAk86pu4erQ%3D%3D"
	got, err := EncryptSecret("Example#2026", testSecret)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if got != want {
		t.Fatalf("ciphertext = %s, want %s", got, want)
	}
	plain, err := DecryptSecret(got, testSecret)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if plain != "Example#2026" {
		t.Fatalf("round trip = %q", plain)
	}
}

func TestSecretEncryptionRequiresVendorKeyLength(t *testing.T) {
	if _, err := EncryptSecret("Example#2026", "short"); err == nil {
		t.Fatal("a non 32-byte 安全密钥 must be refused instead of silently wrong")
	}
	if _, err := DecryptSecret("3f%2FOgHTyuF1ZAk86pu4erQ%3D%3D", "short"); err == nil {
		t.Fatal("decryption with a wrong key length must be refused")
	}
}

func TestValidPasswordFollowsVendorPolicy(t *testing.T) {
	cases := map[string]bool{
		"Ab1!abcd":       true,
		"Abcdefg1":       true,  // three kinds: upper, lower, digit
		"abcdefgh":       false, // one kind only
		"Ab1":            false, // too short
		"Ab1!abcd space": false, // unsupported character
	}
	for password, want := range cases {
		err := ValidPassword(password)
		if (err == nil) != want {
			t.Fatalf("ValidPassword(%q) = %v, want ok=%v", password, err, want)
		}
	}
}

func TestPowerOfCoversEveryDocumentedStatus(t *testing.T) {
	cases := map[int]string{
		1: "pending", 2: "pending", 3: "operating", 4: "running", 5: "stopped",
		6: "expired", 7: "deleted", 8: "fault", 9: "fault",
		10: "operating", 11: "operating", 12: "operating", 13: "running",
		0: "", 99: "",
	}
	for status, want := range cases {
		if got := powerOf(status); got != want {
			t.Fatalf("powerOf(%d) = %q, want %q", status, got, want)
		}
	}
}

func TestUsableImagesHonoursExcludeLine(t *testing.T) {
	group := imageGroup{Name: "CentOS", Children: []imageVersion{
		{ID: "0015", Name: "CentOS_6.9_x64", ExcludeLine: []flexInt{4, 13}},
		{ID: "0003", Name: "CentOS_7.4_x64"},
	}}
	if kept := usableImages(group, 4); len(kept) != 1 || kept[0].ID != "0003" {
		t.Fatalf("line 4 must not receive the excluded version: %+v", kept)
	}
	if kept := usableImages(group, 1); len(kept) != 2 {
		t.Fatalf("line 1 must receive every version: %+v", kept)
	}
}

func fixturePlans() *planListData {
	return &planListData{
		Plans: []planEntry{{
			OptionRefs:            planRuleRefs{NetworkRule: "n1", BandwidthRule: "b1", DiskRule: "d1", ProtectRule: "p1"},
			LineName:              "厦门BGP",
			AvailableZoneName:     "可用区1",
			CPUModelName:          "Xeon",
			NetTypeName:           "不封国外封UDP",
			BillMethodText:        "固定带宽",
			LineID:                flexInt(1),
			AvailableZoneID:       flexInt(1),
			CPUModelID:            flexInt(1),
			CPU:                   flexInt(2),
			Memory:                flexInt(4),
			NetTypeID:             flexInt(1),
			BillMethod:            flexInt(1),
			SystemDiskDefaultSize: flexInt(30),
			DefaultBandwidth:      flexInt(10),
			DefaultProtect:        flexInt(50),
			BasePrice:             flexFloat(158),
			IsSellout:             flexInt(2),
		}},
		Options: planOptions{
			BandwidthRules: map[string]bandwidthRule{"b1": {DefaultSize: flexInt(10), MaxSize: flexInt(100), DefaultIncrements: flexInt(1)}},
			DiskRules: map[string][]diskRule{"d1": {
				{DiskProperty: flexInt(1), DefaultSize: flexInt(30), MaxSize: flexInt(300), Increments: flexInt(10)},
				{DiskProperty: flexInt(2), DefaultSize: flexInt(20), MaxSize: flexInt(100), Increments: flexInt(10)},
			}},
			ProtectRules: map[string][]protectRule{"p1": {{Protect: flexInt(50)}, {Protect: flexInt(100)}}},
		},
	}
}

func fixtureImages() map[int]imageVersion {
	return map[int]imageVersion{15: {ID: "0015", Name: "CentOS_6.9_x64"}, 3: {ID: "0003", Name: "CentOS_7.4_x64"}}
}

func fullValues() map[string]string {
	return map[string]string{
		"201": "1", "202": "1", "203": "1", "204": "2", "205": "4", "206": "1",
		"207": "10", "208": "50", "209": "30", "210": "0", "211": "15",
	}
}

func TestSelectionRefusesUnsupportedCombination(t *testing.T) {
	p := New(contracts.Supplier{Token: "key", Secret: testSecret})
	plans := fixturePlans()
	values := fullValues()
	values["204"] = "8" // no 8-core plan on this line
	if _, err := p.selectionFromValues(plans, plans.Plans[0], values, fixtureImages()); err == nil {
		t.Fatal("an unsupported cpu must be refused instead of charged")
	}
}

func TestSelectionRefusesOutOfRangeResources(t *testing.T) {
	p := New(contracts.Supplier{Token: "key", Secret: testSecret})
	plans := fixturePlans()
	for field, value := range map[string]string{
		"207": "101", // bandwidth above the rule maximum
		"209": "35",  // system disk off the 10G grid
		"210": "15",  // data disk below the vendor minimum
		"208": "10",  // protection tier the line does not sell
		"211": "99",  // image id outside the current list
	} {
		values := fullValues()
		values[field] = value
		if _, err := p.selectionFromValues(plans, plans.Plans[0], values, fixtureImages()); err == nil {
			t.Fatalf("field %s=%s must be refused", field, value)
		}
	}
}

func TestSelectionAcceptsDefaultConfiguration(t *testing.T) {
	p := New(contracts.Supplier{Token: "key", Secret: testSecret})
	plans := fixturePlans()
	selected, err := p.selectionFromValues(plans, plans.Plans[0], fullValues(), fixtureImages())
	if err != nil {
		t.Fatalf("default configuration must be accepted: %v", err)
	}
	params, err := selected.buyParams(1, "dy1", "")
	if err != nil {
		t.Fatalf("buy params: %v", err)
	}
	for key, want := range map[string]string{
		"line_id": "1", "cpu_model_id": "1", "net_type_id": "1", "cpu_num": "2",
		"memory": "4", "bandwidth": "10", "protect": "50", "months": "1", "buy_num": "1",
		"mirror_id": "0015", "mirror_type": "1", "client_token": "dy1",
	} {
		if params[key] != want {
			t.Fatalf("param %s = %q, want %q", key, params[key], want)
		}
	}
	if params["system_disk_data"] != `{"size":30,"type":"SSD"}` && params["system_disk_data"] != `{"type":"SSD","size":30}` {
		t.Fatalf("system disk payload = %s", params["system_disk_data"])
	}
	if _, exists := params["data_disks_data"]; exists {
		t.Fatal("no data disk must be sent when the customer did not ask for one")
	}
	if _, exists := params["password"]; exists {
		t.Fatal("no password must be sent when the platform did not supply one")
	}
}

func TestBuyParamsRefusesUnsupportedMonths(t *testing.T) {
	p := New(contracts.Supplier{Token: "key", Secret: testSecret})
	plans := fixturePlans()
	selected, err := p.selectionFromValues(plans, plans.Plans[0], fullValues(), fixtureImages())
	if err != nil {
		t.Fatalf("selection: %v", err)
	}
	if _, err := selected.buyParams(10, "dy1", ""); err == nil {
		t.Fatal("10 months is outside the vendor's 1-9/12/24/36 set")
	}
	if _, err := selected.buyParams(24, "dy1", ""); err != nil {
		t.Fatalf("24 months is a vendor-supported cycle: %v", err)
	}
}

func TestRenewalInvoiceIDRoundTrip(t *testing.T) {
	id := renewalInvoiceID("kk-3T62fmoe9UWm", "quarterly", 3)
	instanceID, cycle, duration, err := parseRenewalInvoiceID(id)
	if err != nil || instanceID != "kk-3T62fmoe9UWm" || cycle != "quarterly" || duration != 3 {
		t.Fatalf("round trip = %q %q %d %v", instanceID, cycle, duration, err)
	}
	// A customer can see a renewal invoice number, so it must not carry the
	// supplier name or the upstream id format in clear text.
	if strings.Contains(strings.ToLower(id), "kkidc") || strings.Contains(id, "kk-") {
		t.Fatalf("invoice identity leaks the supplier: %q", id)
	}
	for _, bad := range []string{"", "west:1:monthly:1", "rv::monthly:1", "rv:!!:weekly:1", "rv:enM6:monthly:0"} {
		if _, _, _, err := parseRenewalInvoiceID(bad); err == nil {
			t.Fatalf("%q must be rejected", bad)
		}
	}
}

func TestDecodeBuyAcceptsBothShapes(t *testing.T) {
	if ids, err := decodeBuy(json.RawMessage(`["kk-abc"]`)); err != nil || len(ids) != 1 || ids[0] != "kk-abc" {
		t.Fatalf("string array: %v %v", ids, err)
	}
	if ids, err := decodeBuy(json.RawMessage(`[{"instance_id":"kk-def"}]`)); err != nil || len(ids) != 1 || ids[0] != "kk-def" {
		t.Fatalf("object array: %v %v", ids, err)
	}
	for _, bad := range []string{"[]", "null", `{"code":200}`, `[""]`} {
		if _, err := decodeBuy(json.RawMessage(bad)); err == nil {
			t.Fatalf("%s must be an unusable answer", bad)
		}
	}
}

func TestNumericIdentityIsRefusedWithExplanation(t *testing.T) {
	p := New(contracts.Supplier{Token: "key", Secret: testSecret})
	err := func() error {
		_, e := p.GetInstanceDetail(0)
		return e
	}()
	if err == nil || !strings.Contains(err.Error(), "实例编号") {
		t.Fatalf("a numeric call must explain the identity problem: %v", err)
	}
	if _, err := p.RenewalQuotes(0); err == nil {
		t.Fatal("renewal quotes must refuse an unmappable host number")
	}
}

func TestPayRenewalInvoiceParsesSyntheticIdentity(t *testing.T) {
	fake := newFakeUpstream(t)
	if err := fake.provider().PayRenewalInvoice(renewalInvoiceID("kk-abc123", "monthly", 1)); err == nil {
		// The fake upstream answers 404 for /api/v1/renew, so a translated error is
		// the expected outcome: the call must still reach that path.
		t.Fatal("expected the fake upstream to reject the renewal path")
	}
	if fake.countOf(pathRenew) != 1 {
		t.Fatalf("renew calls = %d", fake.countOf(pathRenew))
	}
	if err := fake.provider().PayRenewalInvoice("west:1:monthly:1"); err == nil {
		t.Fatal("a foreign invoice identity must be refused")
	}
}

func TestClientTokenIsAlphanumericAndBounded(t *testing.T) {
	token := clientToken(contracts.OrderInfo{DownstreamHostID: "unit-12345", OrderID: "order-9"})
	if token != "dyunit12345" {
		t.Fatalf("token = %q", token)
	}
	long := clientToken(contracts.OrderInfo{OrderID: strings.Repeat("9", 200)})
	if len(long) > 64 {
		t.Fatalf("token length = %d, vendor allows 64", len(long))
	}
	for _, r := range long {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			t.Fatalf("token %q contains a non alphanumeric rune", long)
		}
	}
}

// fakeUpstream answers the documented envelope for the endpoints the module uses
// and records every business call so a test can prove a charged write happened
// exactly once.
type fakeUpstream struct {
	server   *httptest.Server
	calls    []string
	bodies   []map[string]any
	quote    string
	buyData  string
	buyCode  int
	buyMsg   string
	instance string
	status   int
}

func newFakeUpstream(t *testing.T) *fakeUpstream {
	t.Helper()
	f := &fakeUpstream{
		quote:    `{"original_price":158,"pay_price":158}`,
		buyData:  `["kk-abc123"]`,
		buyCode:  200,
		instance: "kk-abc123",
		status:   4,
	}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Identity") != "key" {
			t.Errorf("missing Identity header on %s", r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("undecodable body on %s: %v", r.URL.Path, err)
		}
		f.calls = append(f.calls, r.URL.Path)
		f.bodies = append(f.bodies, body)
		params := map[string]string{}
		for key, value := range body {
			if text, ok := value.(string); ok {
				params[key] = text
			} else if number, ok := value.(float64); ok {
				params[key] = strings.TrimSuffix(strings.TrimSuffix(jsonNumber(number), ".0"), ".")
			}
		}
		if want := Sign(params, testSecret); params["sign"] != want {
			t.Errorf("bad signature on %s: %s != %s", r.URL.Path, params["sign"], want)
		}
		if params["sign_type"] != "1" || params["request_time"] == "" {
			t.Errorf("missing public parameters on %s", r.URL.Path)
		}
		for key, value := range params {
			if value == "" {
				t.Errorf("empty parameter %q was sent on %s", key, r.URL.Path)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case pathLines:
			_, _ = w.Write([]byte(`{"code":200,"data":[{"id":1,"name":"厦门BGP"}]}`))
		case pathPlans:
			_, _ = w.Write([]byte(`{"code":200,"data":` + fixturePlanJSON + `}`))
		case pathImages:
			_, _ = w.Write([]byte(`{"code":200,"data":[{"name":"CentOS","children":[{"id":"0015","name":"CentOS_6.9_x64","exclude_line":[4]},{"id":"0003","name":"CentOS_7.4_x64"}]}]}`))
		case pathQuote:
			_, _ = w.Write([]byte(`{"code":200,"data":` + f.quote + `}`))
		case pathBuy:
			_, _ = w.Write([]byte(`{"code":` + itoaTest(f.buyCode) + `,"msg":"` + f.buyMsg + `","data":` + f.buyData + `}`))
		case pathInstanceInfo:
			_, _ = w.Write([]byte(`{"code":200,"data":{"instance_id":"` + f.instance + `","status":` + itoaTest(f.status) + `,"ip":"127.0.0.1","cpu_num":2,"memory":4096,"bandwidth":10,"protect":50,"username":"root","system_name":"CentOS_7.4_x64","end_time":"2027-01-01"}}`))
		default:
			_, _ = w.Write([]byte(`{"code":404,"msg":"unknown path"}`))
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

func jsonNumber(value float64) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func itoaTest(value int) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func (f *fakeUpstream) provider() *Provider {
	p := New(contracts.Supplier{Token: "key", Secret: testSecret, URL: f.server.URL})
	p.api = newClient("key", testSecret)
	p.api.BaseURL = f.server.URL
	// The production transport refuses loopback destinations; the test dials the
	// httptest server directly.
	p.api.HTTP = f.server.Client()
	p.api.MinInterval = 0
	return p
}

func (f *fakeUpstream) countOf(path string) int {
	n := 0
	for _, call := range f.calls {
		if call == path {
			n++
		}
	}
	return n
}

const fixturePlanJSON = `{"plans":[{"option_refs":{"network_rule":"n1","bandwidth_rule":"b1","disk_rule":"d1","protect_rule":"p1"},"line_id":1,"line_name":"厦门BGP","available_zone_id":1,"available_zone_name":"可用区1","cpu_model_id":1,"cpu_model_name":"Xeon","cpu":2,"memory":4,"net_type_id":1,"net_type_name":"不封国外封UDP","bill_method":1,"bill_method_text":"固定带宽","system_disk_default_size":30,"default_bandwidth":10,"default_protect":50,"base_price":158,"is_sellout":2}],"options":{"network_rules":{"n1":{"vpc_can_use":1}},"bandwidth_rules":{"b1":{"default_size":10,"max_size":100,"default_increments":1}},"traffic_rules":{},"disk_rules":{"d1":[{"disk_property":1,"default_size":30,"max_size":300,"increments":10},{"disk_property":2,"default_size":20,"max_size":100,"increments":10}]},"protect_rules":{"p1":[{"protect":50,"price":108},{"protect":100,"price":158}]}}}`

var apiVisibleValues = map[string]string{
	"201": "1", "202": "1", "203": "1", "204": "2", "205": "4", "206": "1",
	"207": "10", "208": "50", "209": "30", "210": "0", "211": "15",
}

func TestQuoteReturnsVendorListPrice(t *testing.T) {
	fake := newFakeUpstream(t)
	result, err := fake.provider().Quote(context.Background(), contracts.QuoteRequest{
		ProductID: 1, Cycle: "quarterly", Quantity: 1, ConfigOptions: apiVisibleValues,
	})
	if err != nil {
		t.Fatalf("quote: %v", err)
	}
	if result.Total != "158.00" || result.Currency != "CNY" {
		t.Fatalf("quote result = %+v", result)
	}
	if fake.countOf(pathQuote) != 1 {
		t.Fatalf("quote calls = %d", fake.countOf(pathQuote))
	}
}

func TestQuoteRefusesUnsupportedCycleAndBulk(t *testing.T) {
	fake := newFakeUpstream(t)
	p := fake.provider()
	if _, err := p.Quote(context.Background(), contracts.QuoteRequest{ProductID: 1, Cycle: "biennially", Quantity: 1, ConfigOptions: apiVisibleValues}); err == nil {
		t.Fatal("an unsupported cycle must be refused")
	}
	if _, err := p.Quote(context.Background(), contracts.QuoteRequest{ProductID: 1, Cycle: "monthly", Quantity: 2, ConfigOptions: apiVisibleValues}); err == nil {
		t.Fatal("bulk purchase must be refused")
	}
}

func TestQuoteRefusesListPriceBelowCost(t *testing.T) {
	fake := newFakeUpstream(t)
	fake.quote = `{"original_price":10,"pay_price":20}`
	if _, err := fake.provider().Quote(context.Background(), contracts.QuoteRequest{ProductID: 1, Cycle: "monthly", Quantity: 1, ConfigOptions: apiVisibleValues}); err == nil {
		t.Fatal("a list price below our cost must never be sold")
	}
}

func TestOrderPageExposesStableOptions(t *testing.T) {
	fake := newFakeUpstream(t)
	page, err := fake.provider().GetOrderPage(1)
	if err != nil {
		t.Fatalf("order page: %v", err)
	}
	wanted := map[int]bool{optZone: true, optModel: true, optNetType: true, optProtect: true, optSystemDisk: true, optDataDisk: true, optImage: true, specOptionID(1): true, bandwidthOptionID(1): true}
	for _, option := range page.ConfigOptions {
		if !wanted[option.ID] {
			t.Fatalf("unexpected option id %d", option.ID)
		}
		delete(wanted, option.ID)
	}
	if len(wanted) != 0 {
		t.Fatalf("missing options: %v", wanted)
	}
	// CPU and memory are no longer independent pickers: their cross product was
	// mostly unsellable, which made every single-option change fail the quote.
	for _, option := range page.ConfigOptions {
		if option.Field == "spec" {
			if len(option.VisibleWhen) != 1 || option.VisibleWhen[0].OptionID != optModel {
				t.Fatalf("spec option %d must be revealed by the model picker", option.ID)
			}
			if option.Options[0].ID != specValue(2, 4) {
				t.Fatalf("spec value = %d, want the fixture's 2C4G", option.Options[0].ID)
			}
		}
		if option.ID == optCPU || option.ID == optMemory {
			t.Fatalf("option %d must not be published any more", option.ID)
		}
	}
	if len(page.Cycles) != 4 {
		t.Fatalf("cycles = %d, want the four platform cycles", len(page.Cycles))
	}
	if len(page.Images) != 2 {
		t.Fatalf("images = %d", len(page.Images))
	}
	// The four cycle prices are four separate read-only calls.
	if fake.countOf(pathQuote) != 4 {
		t.Fatalf("quote calls = %d, want 4", fake.countOf(pathQuote))
	}
}

func TestCreateOrderSendsOneChargedRequest(t *testing.T) {
	fake := newFakeUpstream(t)
	stages := []string{}
	result, err := fake.provider().CreateOrderContext(context.Background(), contracts.OrderInfo{
		OrderID: "order-1", ProductID: 1, Quantity: 1, Cycle: "monthly",
		ConfigOptions: apiVisibleValues, ProcurementCeiling: "158.00",
		DownstreamHostID: "unit-77", Password: "Ab1!abcd",
		Checkpoint: func(stage, invoice, host string) error {
			stages = append(stages, stage)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("create order: %v", err)
	}
	if fake.countOf(pathBuy) != 1 {
		t.Fatalf("buy calls = %d, the charged write must happen exactly once", fake.countOf(pathBuy))
	}
	if result.HostID != "kk-abc123" || result.Status != "active" {
		t.Fatalf("result = %+v", result)
	}
	if strings.Join(stages, ",") != "quote,payment,paid" {
		t.Fatalf("checkpoints = %v", stages)
	}
	var body map[string]any
	for index, path := range fake.calls {
		if path == pathBuy {
			body = fake.bodies[index]
		}
	}
	if body["buy_num"] != float64(1) {
		t.Fatalf("buy_num = %v (%T), the vendor type-checks integers", body["buy_num"], body["buy_num"])
	}
	if body["sign_type"] != float64(1) {
		t.Fatalf("sign_type = %v (%T), the vendor rejects a quoted signature type", body["sign_type"], body["sign_type"])
	}
	if body["months"] != float64(1) {
		t.Fatalf("months = %v (%T)", body["months"], body["months"])
	}
	if body["client_token"] != "dyunit77" {
		t.Fatalf("client_token = %v", body["client_token"])
	}
	if body["mirror_id"] != "0015" {
		t.Fatalf("mirror_id = %v", body["mirror_id"])
	}
	password, _ := body["password"].(string)
	if password == "" || strings.Contains(password, "Ab1!abcd") {
		t.Fatal("the password must travel AES encrypted, never in clear text")
	}
	if _, err := DecryptSecret(password, testSecret); err != nil {
		t.Fatalf("the sent password must be decryptable with the same secret: %v", err)
	}
}

func TestCreateOrderRefusesCeilingBreach(t *testing.T) {
	fake := newFakeUpstream(t)
	_, err := fake.provider().CreateOrderContext(context.Background(), contracts.OrderInfo{
		OrderID: "order-1", ProductID: 1, Quantity: 1, Cycle: "monthly",
		ConfigOptions: apiVisibleValues, ProcurementCeiling: "100.00",
	})
	if err == nil {
		t.Fatal("a configuration above the signed ceiling must be refused")
	}
	if fake.countOf(pathBuy) != 0 {
		t.Fatal("no charged request may be sent after a ceiling breach")
	}
	var failure *contracts.ProcurementFailure
	if !errors.As(err, &failure) || failure.Code != "budget_exceeded" {
		t.Fatalf("failure = %v", err)
	}
}

func TestCreateOrderClassifiesInsufficientBalance(t *testing.T) {
	fake := newFakeUpstream(t)
	fake.buyCode, fake.buyMsg, fake.buyData = 10001, "账户余额不足，请充值", "null"
	_, err := fake.provider().CreateOrderContext(context.Background(), contracts.OrderInfo{
		OrderID: "order-1", ProductID: 1, Quantity: 1, Cycle: "monthly",
		ConfigOptions: apiVisibleValues, ProcurementCeiling: "158.00",
	})
	var failure *contracts.ProcurementFailure
	if !errors.As(err, &failure) {
		t.Fatalf("error = %v", err)
	}
	if failure.Code != "insufficient_balance" {
		t.Fatalf("code = %s, want insufficient_balance", failure.Code)
	}
	if !failure.RequestWritten {
		t.Fatal("a rejected charged write must be recorded as written so it is never replayed")
	}
}

func TestCreateOrderTreatsUnusableAnswerAsUncertain(t *testing.T) {
	fake := newFakeUpstream(t)
	fake.buyData = `[]`
	_, err := fake.provider().CreateOrderContext(context.Background(), contracts.OrderInfo{
		OrderID: "order-1", ProductID: 1, Quantity: 1, Cycle: "monthly",
		ConfigOptions: apiVisibleValues, ProcurementCeiling: "158.00",
	})
	var failure *contracts.ProcurementFailure
	if !errors.As(err, &failure) || failure.Code != "invalid_response" || !failure.RequestWritten {
		t.Fatalf("failure = %+v", err)
	}
}

func TestInstanceDetailDecryptsPasswordAndMapsCapabilities(t *testing.T) {
	fake := newFakeUpstream(t)
	encrypted, err := EncryptSecret("Ab1!abcd", testSecret)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	fake.server.Config.Handler = passwordInstanceHandler(t, fake, encrypted)
	detail, err := fake.provider().GetInstanceDetailByID("kk-abc123")
	if err != nil {
		t.Fatalf("detail: %v", err)
	}
	if detail.Password != "Ab1!abcd" {
		t.Fatalf("password = %q", detail.Password)
	}
	if detail.Status != "running" || detail.PowerStatus != "running" {
		t.Fatalf("status = %q/%q", detail.Status, detail.PowerStatus)
	}
	if !detail.Capabilities.Start || detail.Capabilities.Destroy {
		t.Fatal("capability bits must follow the module's verified surface")
	}
	if detail.ExpiresAt == nil || detail.ExpiresAt.Year() != 2027 {
		t.Fatalf("expiry = %v", detail.ExpiresAt)
	}
	if len(detail.Config) == 0 {
		t.Fatal("the detail must expose the provisioned configuration")
	}
}

func passwordInstanceHandler(t *testing.T, fake *fakeUpstream, encrypted string) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathInstanceInfo {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":404}`))
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["instance_id"] != "kk-abc123" {
			t.Errorf("instance_id = %v", body["instance_id"])
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":200,"data":{"instance_id":"kk-abc123","status":4,"ip":"127.0.0.1","cpu_num":2,"memory":4096,"bandwidth":10,"protect":50,"username":"root","pwd":"` + encrypted + `","system_name":"CentOS_7.4_x64","end_time":"2027-01-01"}}`))
	})
}

func TestMonitorMapsVendorSeries(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":200,"data":[{"timestamp":"2026-11-29T10:00:53+0800","cpu_used":"6.18%","memory_kbs":1048576,"memory_int_free_kbs":524288,"disk_kbs_read":4,"disk_kbs_write":16,"network_kbs_read":2,"network_kbs_write":3}]}`))
	}))
	defer server.Close()
	p := New(contracts.Supplier{Token: "key", Secret: testSecret})
	p.api = newClient("key", testSecret)
	p.api.BaseURL = server.URL
	p.api.HTTP = server.Client()
	p.api.MinInterval = 0
	monitor, err := p.GetInstanceMonitorByID("kk-abc123", time.Unix(0, 0), time.Unix(3600, 0))
	if err != nil {
		t.Fatalf("monitor: %v", err)
	}
	if !monitor.Available || len(monitor.CPU) != 1 || monitor.CPU[0].Value != 6.18 {
		t.Fatalf("cpu = %+v", monitor.CPU)
	}
	if len(monitor.Memory) != 1 || monitor.Memory[0].Value != 50 {
		t.Fatalf("memory = %+v", monitor.Memory)
	}
}

func TestRenewalQuotesSkipCyclesBelowCost(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != pathQuoteRenew {
			_, _ = w.Write([]byte(`{"code":404}`))
			return
		}
		if body["months"] == float64(3) {
			// A cycle whose list price is below our cost must never be offered.
			_, _ = w.Write([]byte(`{"code":200,"data":{"original_price":10,"pay_price":20}}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":200,"data":{"original_price":158,"pay_price":158}}`))
	}))
	defer server.Close()
	p := New(contracts.Supplier{Token: "key", Secret: testSecret})
	p.api = newClient("key", testSecret)
	p.api.BaseURL = server.URL
	p.api.HTTP = server.Client()
	p.api.MinInterval = 0
	quotes, err := p.RenewalQuotesByID("kk-abc123")
	if err != nil {
		t.Fatalf("quotes: %v", err)
	}
	for _, quote := range quotes {
		if quote.Cycle == "quarterly" {
			t.Fatal("a loss-making cycle must not be quoted")
		}
	}
	if len(quotes) != 3 {
		t.Fatalf("quotes = %d", len(quotes))
	}
}

// assertNeutralText fails when a string a customer can read carries the supplier
// name, the module id or the upstream instance prefix.
func assertNeutralText(t *testing.T, where, text string) {
	t.Helper()
	lowered := strings.ToLower(text)
	for _, marker := range brandMarkers {
		if strings.Contains(lowered, marker) {
			t.Fatalf("%s leaks a supplier marker %q: %q", where, marker, text)
		}
	}
}

func TestCustomerVisibleCatalogueTextIsNeutral(t *testing.T) {
	fake := newFakeUpstream(t)
	p := fake.provider()

	products, err := p.GetProductList()
	if err != nil {
		t.Fatalf("product list: %v", err)
	}
	for _, product := range products {
		assertNeutralText(t, "catalogue product name", product.Name)
		assertNeutralText(t, "catalogue product description", product.Description)
	}

	detail, err := p.GetProductDetail(1)
	if err != nil {
		t.Fatalf("product detail: %v", err)
	}
	assertNeutralText(t, "product detail name", detail.Name)
	for _, option := range detail.ConfigOptions {
		assertNeutralText(t, "config option name", option.Name)
		for _, value := range option.Options {
			assertNeutralText(t, "config option value", value.Name)
		}
	}

	page, err := p.GetOrderPage(1)
	if err != nil {
		t.Fatalf("order page: %v", err)
	}
	assertNeutralText(t, "order page product name", page.Product.Name)
	for _, option := range page.ConfigOptions {
		assertNeutralText(t, "order page option name", option.Name)
	}
	for _, group := range page.ImageGroups {
		assertNeutralText(t, "image group", group.Name)
		for _, child := range group.Child {
			assertNeutralText(t, "image version", child.Name)
		}
	}
	for _, zone := range page.DataCenters {
		assertNeutralText(t, "data center", zone.Name)
	}
	for _, cycle := range page.Cycles {
		assertNeutralText(t, "cycle label", cycle.Label)
	}
	if !strings.HasPrefix(page.Product.Name, productBrand) {
		t.Fatalf("order page product name must use the neutral brand: %q", page.Product.Name)
	}
}

func TestCustomerVisibleErrorsAreNeutral(t *testing.T) {
	fake := newFakeUpstream(t)
	p := fake.provider()
	ctx := context.Background()

	noCredentials := New(contracts.Supplier{URL: fake.server.URL})
	noCredentials.api = newClient("", "")
	noCredentials.api.BaseURL = fake.server.URL
	noCredentials.api.HTTP = fake.server.Client()

	scenarios := map[string]func() error{
		"bulk quote": func() error {
			_, err := p.Quote(ctx, contracts.QuoteRequest{ProductID: 1, Cycle: "monthly", Quantity: 2, ConfigOptions: apiVisibleValues})
			return err
		},
		"unsupported cycle": func() error {
			_, err := p.Quote(ctx, contracts.QuoteRequest{ProductID: 1, Cycle: "biennially", Quantity: 1, ConfigOptions: apiVisibleValues})
			return err
		},
		"missing credentials": func() error { _, err := noCredentials.GetProductList(); return err },
		"unmappable host number": func() error {
			_, err := p.GetInstanceDetail(0)
			return err
		},
		"empty instance id": func() error {
			_, err := p.GetInstanceStatusByID("")
			return err
		},
		"foreign invoice identity": func() error { return p.PayRenewalInvoice("west:1:monthly:1") },
		"unsupported action": func() error {
			_, err := p.ExecuteInstanceActionByID("kk-abc123", contracts.InstanceActionInput{Action: "hard_stop"})
			return err
		},
		"blocked destroy": func() error {
			_, err := p.ExecuteInstanceActionByID("kk-abc123", contracts.InstanceActionInput{Action: "destroy"})
			return err
		},
		"bulk creation": func() error {
			_, err := p.CreateOrderContext(ctx, contracts.OrderInfo{OrderID: "1", ProductID: 1, Quantity: 2, Cycle: "monthly"})
			return err
		},
	}
	for name, scenario := range scenarios {
		err := scenario()
		if err == nil {
			t.Fatalf("%s: expected an error", name)
		}
		assertNeutralText(t, name, err.Error())
	}
}

func TestUpstreamBrandInVendorMessageIsDropped(t *testing.T) {
	fake := newFakeUpstream(t)
	fake.buyCode, fake.buyMsg, fake.buyData = -1, "快快云验签失败，请联系快快云客服", "null"
	_, err := fake.provider().CreateOrderContext(context.Background(), contracts.OrderInfo{
		OrderID: "order-1", ProductID: 1, Quantity: 1, Cycle: "monthly",
		ConfigOptions: apiVisibleValues, ProcurementCeiling: "158.00",
	})
	if err == nil {
		t.Fatal("expected the charged write to be rejected")
	}
	var failure *contracts.ProcurementFailure
	if !errors.As(err, &failure) {
		t.Fatalf("error = %v", err)
	}
	if failure.SupplierMessage != "" {
		t.Fatalf("an upstream sentence with a brand marker must be dropped: %q", failure.SupplierMessage)
	}
}

func TestSourceLiteralsCarryNoSupplierBrand(t *testing.T) {
	// The endpoint constant is the only literal allowed to contain the supplier
	// domain; it never reaches a customer payload.
	allowed := map[string]bool{DefaultBaseURL: true}
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	set := token.NewFileSet()
	for _, entry := range files {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(set, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			value, err := strconv.Unquote(literal.Value)
			if err != nil || allowed[value] {
				return true
			}
			// The marker table itself has to spell the markers.
			for _, marker := range brandMarkers {
				if value == marker {
					return true
				}
			}
			lowered := strings.ToLower(value)
			for _, marker := range brandMarkers {
				if strings.Contains(lowered, marker) {
					t.Fatalf("%s: string literal %q carries a supplier marker %q", set.Position(literal.Pos()), value, marker)
				}
			}
			return true
		})
	}
}

// multiSpecPlans builds a line with several sellable specifications and both bill
// methods, so the specification picker can be checked against real combinations.
func multiSpecPlans() *planListData {
	plans := fixturePlans()
	base := plans.Plans[0]
	plans.Plans = nil
	plans.Options.TrafficRules = map[string]trafficRule{"t1": {DefaultBandwidth: flexInt(10), BandwidthMax: flexInt(100)}}
	for _, spec := range [][2]int{{1, 1}, {2, 2}, {2, 4}, {4, 8}} {
		for _, bill := range []int{1, 2} {
			entry := base
			entry.CPU = flexInt(spec[0])
			entry.Memory = flexInt(spec[1])
			entry.BillMethod = flexInt(bill)
			entry.OptionRefs.TrafficRule = ""
			plans.Plans = append(plans.Plans, entry)
		}
	}
	return plans
}

func specValues(pairs map[string]string) map[string]string {
	values := map[string]string{"201": "1", "202": "1", "203": "1", "206": "1", "207": "10", "208": "50", "209": "30", "210": "0", "211": "15"}
	for key, value := range pairs {
		values[key] = value
	}
	return values
}

func TestEveryPublishedSpecificationResolves(t *testing.T) {
	p := New(contracts.Supplier{Token: "key", Secret: testSecret})
	plans := multiSpecPlans()
	page, err := p.configOptions(plans, plans.Plans[0])
	if err != nil {
		t.Fatalf("config options: %v", err)
	}
	published := 0
	for _, option := range page {
		if option.Field != "spec" {
			continue
		}
		for _, choice := range option.Options {
			cores, size := decodeSpecValue(choice.ID)
			values := specValues(map[string]string{strconv.Itoa(option.ID): strconv.Itoa(choice.ID)})
			selection, err := p.selectionFromValues(plans, plans.Plans[0], values, fixtureImages())
			if err != nil {
				t.Fatalf("spec %s (%d core / %d G) must quote: %v", choice.Name, cores, size, err)
			}
			if selection.plan.CPU.Int() != cores || selection.plan.Memory.Int() != size {
				t.Fatalf("spec %s resolved to %dC%dG", choice.Name, selection.plan.CPU.Int(), selection.plan.Memory.Int())
			}
			published++
		}
	}
	if published != 4 {
		t.Fatalf("published specs = %d, want the fixture's four specifications", published)
	}
}

func TestSpecFromAnotherModelIsRefused(t *testing.T) {
	p := New(contracts.Supplier{Token: "key", Secret: testSecret})
	plans := multiSpecPlans()
	values := specValues(map[string]string{strconv.Itoa(specOptionID(1)): strconv.Itoa(specValue(64, 256))})
	if _, err := p.selectionFromValues(plans, plans.Plans[0], values, fixtureImages()); err == nil {
		t.Fatal("a specification the line does not sell must be refused")
	}
}

func TestLegacySnapshotWithCPUAndMemoryStillResolves(t *testing.T) {
	p := New(contracts.Supplier{Token: "key", Secret: testSecret})
	plans := multiSpecPlans()
	legacy := fullValues()
	legacy["203"] = "1"
	legacy["204"] = "2"
	legacy["205"] = "2"
	resolved, err := p.selectionFromValues(plans, plans.Plans[0], legacy, fixtureImages())
	if err != nil {
		t.Fatalf("legacy snapshot: %v", err)
	}
	specified := specValues(map[string]string{strconv.Itoa(specOptionID(1)): strconv.Itoa(specValue(2, 2))})
	fresh, err := p.selectionFromValues(plans, plans.Plans[0], specified, fixtureImages())
	if err != nil {
		t.Fatalf("spec snapshot: %v", err)
	}
	if resolved.plan.key() != fresh.plan.key() {
		t.Fatalf("legacy %v and spec %v must resolve to the same plan", resolved.plan.key(), fresh.plan.key())
	}
}

// The vendor's preinstalled security-agent templates stay hidden: they ship a third-party
// agent the platform does not resell. Versions the line excludes (CentOS 6.9 / 7.4 on line 9)
// are dropped for the same reason as before.
func TestImagePickerDropsAgentTemplatesAndExcludedVersions(t *testing.T) {
	agent := imageGroup{Name: "Ubuntu", Children: []imageVersion{
		{ID: "0207", Name: "Ubuntu_22.04_x64"},
		{ID: "0208", Name: "Ubuntu_22.04_x64_\u5feb\u536b\u58eb"},
	}}

	if kept := usableImages(agent, 9); len(kept) != 1 || kept[0].ID != "0207" {
		t.Fatalf("usable images = %v, want only the plain template", kept)
	}

	excluded := imageGroup{Name: "CentOS", Children: []imageVersion{
		{ID: "0015", Name: "CentOS_6.9_x64", ExcludeLine: []flexInt{9}},
		{ID: "0005", Name: "CentOS_7.6_x64"},
	}}

	if kept := usableImages(excluded, 9); len(kept) != 1 || kept[0].ID != "0005" {
		t.Fatalf("usable images = %v, want only the version line 9 allows", kept)
	}
}
func TestCatalogueCacheKeepsAQuoteToThreeCalls(t *testing.T) {
	fake := newFakeUpstream(t)
	clearCatalogueCache()
	provider := fake.provider()
	page, err := provider.GetOrderPage(1)
	if err != nil {
		t.Fatalf("order page: %v", err)
	}
	plansAfterPage := fake.countOf(pathPlans)
	imagesAfterPage := fake.countOf(pathImages)
	quotesAfterPage := fake.countOf(pathQuote)
	if plansAfterPage != 1 || imagesAfterPage != 1 {
		t.Fatalf("order page fetched the catalogue %d/%d times", plansAfterPage, imagesAfterPage)
	}
	if quotesAfterPage != 4 {
		t.Fatalf("order page quotes = %d, want 4", quotesAfterPage)
	}
	values := map[string]string{}
	for _, option := range page.ConfigOptions {
		values[strconv.Itoa(option.ID)] = option.Default
	}
	if _, err := provider.Quote(context.Background(), contracts.QuoteRequest{ProductID: 1, Cycle: "monthly", Quantity: 1, ConfigOptions: values}); err != nil {
		t.Fatalf("quote: %v", err)
	}
	if got := fake.countOf(pathPlans); got != plansAfterPage {
		t.Fatalf("the quote refetched plan_list (%d -> %d); the cache is not working", plansAfterPage, got)
	}
	if got := fake.countOf(pathImages); got != imagesAfterPage {
		t.Fatalf("the quote refetched the image list (%d -> %d)", imagesAfterPage, got)
	}
	// One price query for the configuration itself — nothing else.
	if got := fake.countOf(pathQuote); got != quotesAfterPage+1 {
		t.Fatalf("quote calls = %d, want %d", got, quotesAfterPage+1)
	}
	// A second order page within the TTL also reuses everything.
	if _, err := provider.GetOrderPage(1); err != nil {
		t.Fatalf("second order page: %v", err)
	}
	if got := fake.countOf(pathQuote); got != quotesAfterPage+1 {
		t.Fatalf("second order page re-quoted cycles: %d", got)
	}
}
