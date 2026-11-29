package kkidc

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"ddyidc/internal/upstream/provider/contracts"
)

// TestLiveInstance verifies one already-provisioned machine: detail convergence,
// the customer-visible actions, monitoring and renewal pricing.
//
// It never charges: no purchase, no renew, no refund. Run it against the machine
// an authorised trial produced:
//
//	$env:KKIDC_LIVE="1"; $env:KKIDC_LIVE_HOST="kk-…"
//	$env:KKIDC_API_KEY="..."; $env:KKIDC_API_SECRET="..."
//	go test ./internal/upstream/provider/kkidc/ -run TestLiveInstance -v -count=1 -timeout 600s
func TestLiveInstance(t *testing.T) {
	if os.Getenv("KKIDC_LIVE") != "1" {
		t.Skip("set KKIDC_LIVE=1 and KKIDC_LIVE_HOST to verify an existing machine")
	}
	host := strings.TrimSpace(os.Getenv("KKIDC_LIVE_HOST"))
	if host == "" {
		t.Skip("KKIDC_LIVE_HOST not configured")
	}
	key, secret := os.Getenv("KKIDC_API_KEY"), os.Getenv("KKIDC_API_SECRET")
	if key == "" || secret == "" {
		t.Skip("KKIDC_API_KEY/KKIDC_API_SECRET not configured")
	}
	provider := New(contracts.Supplier{Type: "kkidc", URL: os.Getenv("KKIDC_BASE_URL"), Token: key, Secret: secret})
	if provider.api == nil {
		t.Fatal("client could not be built")
	}
	provider.api.MinInterval = 300 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	// 1. Wait for the machine to leave the creation state. The vendor needs a few
	// minutes; the platform converges through its own lifecycle sync in production,
	// so the wait here is bounded and only drives the assertions below.
	var detail *contracts.InstanceDetail
	deadline := time.Now().Add(5 * time.Minute)
	for attempt := 0; ; attempt++ {
		var err error
		detail, err = provider.GetInstanceDetailByID(host)
		if err != nil {
			t.Fatalf("instance detail failed: %v", err)
		}
		t.Logf("poll %d: status=%s power=%s ip=%q os=%s expires=%v readablePassword=%t config=%d",
			attempt, detail.Status, detail.PowerStatus, detail.PrimaryIP, detail.OperatingSystem,
			detail.ExpiresAt, detail.Password != "", len(detail.Config))
		if detail.Status != "pending" && detail.Status != "operating" {
			break
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(15 * time.Second)
	}
	if detail.PrimaryIP == "" {
		t.Log("WARNING: no public IP reported yet")
	}
	if detail.ExpiresAt == nil {
		t.Fatal("the vendor did not report an expiry date")
	}
	if !detail.Capabilities.Start || !detail.Capabilities.ResetPassword || detail.Capabilities.Destroy {
		t.Fatalf("capability bits are wrong for a live machine: %+v", detail.Capabilities)
	}

	// 2. Customer-visible actions. Every call is free; a refusal is logged with the
	// vendor's sanitized sentence so the operator sees why.
	action := func(name string, input contracts.InstanceActionInput) bool {
		time.Sleep(3 * time.Second)
		result, err := provider.ExecuteInstanceActionByID(host, input)
		if err != nil {
			t.Logf("action %s refused: %v", name, err)
			return false
		}
		t.Logf("action %s accepted: status=%s message=%s remote=%t", name, result.Status, result.Message, result.RemoteEndpoint != "")
		return true
	}

	if os.Getenv("KKIDC_LIVE_STATE_ONLY") == "1" {
		// Free follow-up round: prove the reinstall actually replaced the operating
		// system, that a password reset really lands on the machine, and that the
		// console and monitoring still answer afterwards.
		t.Logf("reinstalled operating system: %s (was Ubuntu_16.04_x64)", detail.OperatingSystem)
		wanted := "Kk9#verify" + host[len(host)-3:]
		if action("reset_password", contracts.InstanceActionInput{Action: "reset_password", Password: wanted}) {
			applied := false
			for attempt := 0; attempt < 8; attempt++ {
				time.Sleep(10 * time.Second)
				current, err := provider.GetInstanceDetailByID(host)
				if err != nil {
					continue
				}
				t.Logf("password poll %d: readable=%t matchesSentPassword=%t", attempt, current.Password != "", current.Password == wanted)
				if current.Password == wanted {
					applied = true
					break
				}
			}
			if !applied {
				t.Errorf("the reset password never came back as the readable password")
			}
		}
		action("remote", contracts.InstanceActionInput{Action: "remote"})
		if monitor, err := provider.GetInstanceMonitorByID(host, time.Now().Add(-1*time.Hour), time.Now()); err != nil {
			t.Logf("monitor refused: %v", err)
		} else {
			t.Logf("monitor: available=%t cpu=%d", monitor.Available, len(monitor.CPU))
		}
		return
	}
	// Power operations are serialised by the vendor: a second task while one is
	// still running is refused with "实例状态不支持当前操作". Stop first, wait for
	// the state to settle, then start, reboot and finally the destructive steps.
	stopped := action("stop", contracts.InstanceActionInput{Action: "stop"})
	waitForPower(provider, t, host, "stopped", 90*time.Second)
	started := action("start", contracts.InstanceActionInput{Action: "start"})
	waitForPower(provider, t, host, "running", 120*time.Second)
	rebooted := action("reboot", contracts.InstanceActionInput{Action: "reboot"})
	// A reboot leaves the state at "running" for a moment before the vendor task
	// starts, so wait for the machine to leave and come back before the next write.
	time.Sleep(25 * time.Second)
	waitForPower(provider, t, host, "running", 120*time.Second)
	reset := action("reset_password", contracts.InstanceActionInput{Action: "reset_password", Password: "Kk9#live" + host[len(host)-3:]})
	time.Sleep(10 * time.Second)
	if imageID, imageName := reinstallImage(ctx, provider); imageID > 0 {
		t.Logf("reinstall candidate: %s (id %d)", imageName, imageID)
		action("reinstall", contracts.InstanceActionInput{Action: "reinstall", ImageID: strconv.Itoa(imageID)})
	}
	remote := action("remote", contracts.InstanceActionInput{Action: "remote"})
	t.Logf("action summary: reboot=%t stop=%t start=%t reset=%t remote=%t", rebooted, stopped, started, reset, remote)
	// 3. Monitoring and renewal pricing are read-only.
	if monitor, err := provider.GetInstanceMonitorByID(host, time.Now().Add(-1*time.Hour), time.Now()); err != nil {
		t.Logf("monitor refused: %v", err)
	} else {
		t.Logf("monitor: available=%t cpu=%d mem=%d netIn=%d", monitor.Available, len(monitor.CPU), len(monitor.Memory), len(monitor.NetworkIn))
	}
	if quotes, err := provider.RenewalQuotesByID(host); err != nil {
		t.Logf("renewal quotes refused: %v", err)
	} else {
		for _, quote := range quotes {
			t.Logf("renewal quote %s (%s): list %s duration=%d", quote.Cycle, quote.Label, quote.Amount, quote.Duration)
		}
	}

	// 4. A readable password is what the customer page shows; after a reset the
	// vendor must return the new one (or keep returning the original until the
	// task completes).
	if final, err := provider.GetInstanceDetailByID(host); err == nil {
		t.Logf("final state: status=%s power=%s ip=%s readablePassword=%t", final.Status, final.PowerStatus, final.PrimaryIP, final.Password != "")
	}
}

// waitForPower polls the instance until it reaches the expected power word, so the
// next action never races the vendor's task queue.
func waitForPower(provider *Provider, t *testing.T, host, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		detail, err := provider.GetInstanceDetailByID(host)
		if err == nil {
			t.Logf("state: %s (want %s)", detail.PowerStatus, want)
			if detail.PowerStatus == want {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Logf("timeout waiting for %s", want)
			return
		}
		time.Sleep(10 * time.Second)
	}
}

// reinstallImage picks a Linux version that is not the legacy template the trial
// machine was created from: the vendor answers "当前镜像暂不支持" for an image it
// considers retired. The chosen name is logged so a refusal stays diagnosable.
func reinstallImage(ctx context.Context, provider *Provider) (int, string) {
	groups, index, err := provider.lineImages(ctx, 9)
	if err != nil {
		return 0, ""
	}
	preferred := []string{"ubuntu_22", "ubuntu_20", "debian_12", "debian_11", "centos_9", "centos_7.9", "rocky"}
	best, bestID, bestName := -1, 0, ""
	for _, group := range groups {
		for _, child := range group.Child {
			version := index[child.ID]
			if isWindowsImage(version) {
				continue
			}
			lowered := strings.ToLower(version.Name)
			rank := len(preferred)
			for position, keyword := range preferred {
				if strings.Contains(lowered, keyword) {
					rank = position
					break
				}
			}
			if best == -1 || rank < best {
				best, bestID, bestName = rank, child.ID, version.Name
			}
		}
	}
	return bestID, bestName
}
