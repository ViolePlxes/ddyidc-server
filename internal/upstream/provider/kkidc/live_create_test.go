package kkidc

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"ddyidc/internal/upstream/provider/contracts"
)

// TestLiveCreateTrial performs the single authorised charged verification.
//
// It runs only when BOTH switches are set, and only once per machine: an
// allow-once marker is written BEFORE the charged call, so a second run (or a
// retry after a crash) is refused instead of charging twice.
//
//	$env:KKIDC_LIVE="1"; $env:KKIDC_LIVE_CREATE="1"
//	$env:KKIDC_API_KEY="..."; $env:KKIDC_API_SECRET="..."
//	go test ./internal/upstream/provider/kkidc/ -run TestLiveCreateTrial -v -count=1 -timeout 900s
//
// Optional: KKIDC_LIVE_LINE (default 9 = 香港混合型), KKIDC_LIVE_CPU/KKIDC_LIVE_MEMORY
// (default 1/1), KKIDC_LIVE_BUDGET (default 25, the hard ceiling in CNY).
//
// The scenario deliberately covers the traffic-billed branch: 香港混合型 sells
// bill_method=2, whose bandwidth bounds come from traffic_rules instead of
// bandwidth_rules, and whose protection tier is zero (so `protect` must be
// omitted from the body).
func TestLiveCreateTrial(t *testing.T) {
	if os.Getenv("KKIDC_LIVE") != "1" || os.Getenv("KKIDC_LIVE_CREATE") != "1" {
		t.Skip("set KKIDC_LIVE=1 and KKIDC_LIVE_CREATE=1 to run the single authorised charged verification")
	}
	key, secret := os.Getenv("KKIDC_API_KEY"), os.Getenv("KKIDC_API_SECRET")
	if key == "" || secret == "" {
		t.Skip("KKIDC_API_KEY/KKIDC_API_SECRET not configured")
	}
	marker := filepath.Join(os.TempDir(), "kkidc-live-create.marker")
	if previous, err := os.ReadFile(marker); err == nil {
		t.Fatalf("the charged verification already started on this machine (%s): %s", marker, strings.TrimSpace(string(previous)))
	}

	lineID, _ := strconv.Atoi(envOr("KKIDC_LIVE_LINE", "9"))
	cpu, _ := strconv.Atoi(envOr("KKIDC_LIVE_CPU", "1"))
	memory, _ := strconv.Atoi(envOr("KKIDC_LIVE_MEMORY", "1"))
	budget, err := strconv.ParseFloat(envOr("KKIDC_LIVE_BUDGET", "25"), 64)
	if err != nil || budget <= 0 {
		t.Fatalf("KKIDC_LIVE_BUDGET is not a positive amount")
	}

	provider := New(contracts.Supplier{Type: "kkidc", URL: os.Getenv("KKIDC_BASE_URL"), Token: key, Secret: secret})
	if provider.api == nil {
		t.Fatal("client could not be built")
	}
	provider.api.MinInterval = 300 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()

	plans, err := provider.linePlans(ctx, lineID)
	if err != nil {
		t.Fatalf("line %d plans failed: %v", lineID, err)
	}
	groups, index, err := provider.lineImages(ctx, lineID)
	if err != nil {
		t.Fatalf("line %d images failed: %v", lineID, err)
	}
	imageID := defaultImageID(groups)
	if imageID == 0 {
		t.Fatal("no usable image on this line")
	}

	target, ok := pickPlan(plans, cpu, memory)
	if !ok {
		t.Fatalf("line %d has no %dC%dG plan", lineID, cpu, memory)
	}
	t.Logf("target plan: %s %dC%dG net=%s(%d) bill=%s(%d) bw=%d protect=%d sysdisk=%d base=%.2f",
		target.CPUModelName, target.CPU.Int(), target.Memory.Int(), target.NetTypeName, target.NetTypeID.Int(),
		target.BillMethodText, target.BillMethod.Int(), target.DefaultBandwidth.Int(), target.DefaultProtect.Int(),
		target.SystemDiskDefaultSize.Int(), target.BasePrice.Float())

	values := map[string]string{
		strconv.Itoa(optBill):       strconv.Itoa(target.BillMethod.Int()),
		strconv.Itoa(optZone):       strconv.Itoa(target.AvailableZoneID.Int()),
		strconv.Itoa(optModel):      strconv.Itoa(target.CPUModelID.Int()),
		strconv.Itoa(optCPU):        strconv.Itoa(target.CPU.Int()),
		strconv.Itoa(optMemory):     strconv.Itoa(target.Memory.Int()),
		strconv.Itoa(optNetType):    strconv.Itoa(target.NetTypeID.Int()),
		strconv.Itoa(optBandwidth):  strconv.Itoa(target.DefaultBandwidth.Int()),
		strconv.Itoa(optSystemDisk): strconv.Itoa(target.SystemDiskDefaultSize.Int()),
		strconv.Itoa(optDataDisk):   "0",
		strconv.Itoa(optImage):      strconv.Itoa(imageID),
	}
	if target.DefaultProtect.Int() > 0 {
		values[strconv.Itoa(optProtect)] = strconv.Itoa(target.DefaultProtect.Int())
	}

	// Price first, with a hard ceiling: nothing is sent if the vendor wants more
	// than the authorised budget.
	selected, err := provider.selectionFromValues(plans, target, values, index)
	if err != nil {
		t.Fatalf("selection failed: %v", err)
	}
	original, cost, err := provider.quoteOnce(ctx, selected, 1)
	if err != nil {
		t.Fatalf("pre-purchase quote failed: %v", err)
	}
	t.Logf("pre-purchase quote: list %.2f, agent cost %.2f (budget ceiling %.2f)", original, cost, budget)
	if cost <= 0 || cost > budget {
		t.Fatalf("agent cost %.2f is outside the authorised budget %.2f", cost, budget)
	}

	password := "Kk9#trial" + strconv.Itoa(int(time.Now().Unix()%10000))
	if err := ValidPassword(password); err != nil {
		t.Fatalf("generated password rejected by the vendor policy: %v", err)
	}

	// ---- the single charged call ----
	// The allow-once marker is written here, immediately before the charge, so a
	// read-only preparation failure can be retried but a second charge cannot.
	if err := os.WriteFile(marker, []byte(time.Now().Format(time.RFC3339)+" charging\n"), 0o600); err != nil {
		t.Fatalf("cannot write the allow-once marker: %v", err)
	}
	stages := []string{}
	result, err := provider.CreateOrderContext(ctx, contracts.OrderInfo{
		OrderID:            "kkidc-live-" + strconv.Itoa(int(time.Now().Unix())),
		ProductID:          lineID,
		Quantity:           1,
		Cycle:              "monthly",
		ConfigOptions:      values,
		Password:           password,
		ProcurementCeiling: fmt.Sprintf("%.2f", original),
		DownstreamHostID:   "live" + strconv.Itoa(int(time.Now().Unix()%100000)),
		Checkpoint: func(stage, invoice, host string) error {
			stages = append(stages, stage+"|"+invoice+"|"+host)
			t.Logf("checkpoint %s invoice=%s host=%s", stage, invoice, host)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("charged purchase failed: %v (stages=%v). If this is an unknown outcome, reconcile in the vendor console before retrying", err, stages)
	}
	t.Logf("purchased: host=%s order=%s status=%s cost=%.2f stages=%v", result.HostID, result.OrderID, result.Status, result.Cost, stages)
	if !strings.HasPrefix(result.HostID, "kk-") {
		t.Fatalf("unexpected instance identifier: %q", result.HostID)
	}

	detail, err := provider.GetInstanceDetailByID(result.HostID)
	if err != nil {
		t.Fatalf("instance detail after purchase failed: %v", err)
	}
	t.Logf("detail: status=%s power=%s ip=%s os=%s expires=%v passwordReadable=%t config=%d",
		detail.Status, detail.PowerStatus, detail.PrimaryIP, detail.OperatingSystem, detail.ExpiresAt,
		detail.Password != "", len(detail.Config))
	if detail.Password != "" && detail.Password != password {
		t.Logf("WARNING: the readable password differs from the one we sent (vendor may normalise it)")
	}
	assertNeutralText(t, "live instance os", detail.OperatingSystem)

	// Power operations, with a pause so the vendor task queue can drain.
	step := func(name string, action contracts.InstanceActionInput) {
		time.Sleep(4 * time.Second)
		action2, actionErr := provider.ExecuteInstanceActionByID(result.HostID, action)
		if actionErr != nil {
			t.Logf("action %s failed: %v", name, actionErr)
			return
		}
		t.Logf("action %s accepted: status=%s message=%s remote=%t", name, action2.Status, action2.Message, action2.RemoteEndpoint != "")
	}
	step("reboot", contracts.InstanceActionInput{Action: "reboot"})
	step("stop", contracts.InstanceActionInput{Action: "stop"})
	step("start", contracts.InstanceActionInput{Action: "start"})
	step("reset_password", contracts.InstanceActionInput{Action: "reset_password", Password: "Kk9#reset" + strconv.Itoa(int(time.Now().Unix()%10000))})
	step("reinstall", contracts.InstanceActionInput{Action: "reinstall", ImageID: strconv.Itoa(imageID)})
	step("remote", contracts.InstanceActionInput{Action: "remote"})

	if monitor, err := provider.GetInstanceMonitorByID(result.HostID, time.Now().Add(-2*time.Hour), time.Now()); err != nil {
		t.Logf("monitor failed: %v", err)
	} else {
		t.Logf("monitor: available=%t cpuPoints=%d", monitor.Available, len(monitor.CPU))
	}

	// Renewal pricing is read-only. The charged renew is NOT executed: a month on
	// this plan costs more than the balance left after the purchase, and the task
	// only authorises one charge.
	if quotes, err := provider.RenewalQuotesByID(result.HostID); err != nil {
		t.Logf("renewal quotes failed: %v", err)
	} else {
		for _, quote := range quotes {
			t.Logf("renewal quote %s: %s", quote.Cycle, quote.Amount)
		}
	}

	// The undocumented refund endpoint. destroyVerified stays false in production,
	// so the test calls the same path directly and records the raw answer.
	var refundData struct {
		InstanceID string `json:"instance_id"`
	}
	refundErr := provider.call(ctx, pathInstanceRefund, map[string]string{
		"instance_id":   result.HostID,
		"refund_reason": "对接验证用一次性退订",
	}, &refundData)
	if refundErr != nil {
		t.Logf("REFUND FAILED: %v — the machine keeps running, refund it in the vendor console", refundErr)
	} else {
		t.Logf("REFUND ACCEPTED: %+v — destroyVerified can be flipped to true", refundData)
	}

	time.Sleep(5 * time.Second)
	if after, err := provider.GetInstanceDetailByID(result.HostID); err != nil {
		t.Logf("post-refund read failed (expected when the machine is gone): %v", err)
	} else {
		t.Logf("post-refund state: status=%s power=%s", after.Status, after.PowerStatus)
	}
}

func envOr(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

// pickPlan prefers the cheapest non-sellout plan with the requested shape,
// preferring traffic billing so the traffic branch is exercised.
func pickPlan(plans *planListData, cpu, memory int) (planEntry, bool) {
	var best planEntry
	found := false
	for _, plan := range plans.Plans {
		if plan.sellout() || plan.CPU.Int() != cpu || plan.Memory.Int() != memory {
			continue
		}
		if !found {
			best, found = plan, true
			continue
		}
		if plan.BillMethod.Int() == 2 && best.BillMethod.Int() != 2 {
			best = plan
			continue
		}
		if plan.BillMethod.Int() == best.BillMethod.Int() && plan.BasePrice.Float() < best.BasePrice.Float() {
			best = plan
		}
	}
	return best, found
}
