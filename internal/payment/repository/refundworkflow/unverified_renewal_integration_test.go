package refundworkflow

import (
	"context"
	"ddyidc/internal/shared/snowflake"
	"ddyidc/internal/shared/testenv"
	"errors"
	"fmt"
	"testing"
	"time"
)

// A machine whose paid renewal is still being verified, while the supplier sync
// already moved its expiry one cycle ahead. The purchase period must stop at the
// renewal's base expiry and the refund must be refused, never quoted as zero.
// Once the renewal is verified the machine refunds the renewal's unused days.
func TestMachineRefundWaitsForUnverifiedRenewalMySQL(t *testing.T) {
	tx := testenv.MySQL(t).Begin()
	defer tx.Rollback()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	customer, purchase, purchaseItem, renewal, renewalItem, host, rid := snowflake.GenID(), snowflake.GenID(), snowflake.GenID(), snowflake.GenID(), snowflake.GenID(), snowflake.GenID(), snowflake.GenID()
	must(tx.Table("customer.customers").Create(map[string]any{"id": customer, "username": fmt.Sprintf("unverified-%d", customer), "password_hash": "isolated", "status": 1}).Error)
	activated := now.Add(-35*24*time.Hour - 3*time.Hour)
	base := activated.Add(30 * 24 * time.Hour)
	expiry := base.Add(30 * 24 * time.Hour)
	must(tx.Table("`order`.orders").Create(map[string]any{"id": purchase, "order_no": fmt.Sprintf("UNVERIFIED%d", purchase), "customer_id": customer, "status": 6, "pay_amount": 3900, "total_amount": 3900, "created_at": activated, "updated_at": activated}).Error)
	must(tx.Table("`order`.orders").Create(map[string]any{"id": renewal, "order_no": fmt.Sprintf("UNVERIFIED%d", renewal), "customer_id": customer, "status": 2, "pay_amount": 3900, "total_amount": 3900, "created_at": base, "updated_at": base}).Error)
	must(tx.Table("`order`.order_items").Create(map[string]any{"id": purchaseItem, "order_id": purchase, "product_id": 1, "product_name": "isolated machine", "module_type": "dcimcloud", "qty": 1, "unit_price": 3900, "subtotal": 3900, "duration_months": 1, "config_snapshot": `{"billingCycle":"monthly"}`}).Error)
	must(tx.Table("`order`.order_items").Create(map[string]any{"id": renewalItem, "order_id": renewal, "product_id": 1, "product_name": "isolated renewal", "module_type": "instance_renewal", "instance_id": host, "qty": 1, "unit_price": 3900, "subtotal": 3900, "config_snapshot": "{}"}).Error)
	// The supplier sync already wrote the renewed expiry; the renewal itself is not completed.
	must(tx.Table("instance.instances").Create(map[string]any{"id": host, "instance_no": fmt.Sprintf("UNVERIFIEDHOST%d", host), "customer_id": customer, "order_id": purchase, "order_item_id": purchaseItem, "product_id": 1, "product_name": "isolated", "module_type": "dcimcloud", "config_snapshot": "{}", "status": 3, "ownership_version": 1, "activated_at": activated, "expires_at": expiry}).Error)
	must(tx.Table("instance.instance_renewals").Create(map[string]any{"id": rid, "order_id": renewal, "instance_id": host, "customer_id": customer, "ownership_version": 1, "supplier_id": 1, "host_id": "isolated", "cycle": "monthly", "duration": 2592000, "amount": "39.00", "cost": "30.00", "base_expiry": base, "invoice_id": "isolated-paid-invoice", "state": "verifying", "created_at": base, "updated_at": base}).Error)

	ctx := context.Background()
	end, err := originalPeriodEnd(tx, host, &expiry)
	must(err)
	if !end.Equal(base) {
		t.Fatalf("purchase period must stop at the unverified renewal's base expiry: %v want %v", end, base)
	}
	if _, _, _, err := InstancePreview(ctx, tx, customer, host); !errors.Is(err, ErrRenewalUnverified) {
		t.Fatal("preview must name the unverified renewal", err)
	}
	if _, err := SubmitInstance(ctx, tx, customer, host, "隔离未核实续费", fmt.Sprintf("UNVERIFIED:%d", host)); !errors.Is(err, ErrRenewalUnverified) {
		t.Fatal("submission must be refused, not quoted as zero", err)
	}
	var written int64
	must(tx.Table("payment.todo_refund_requests").Where("object_id=? AND source='instance'", host).Count(&written).Error)
	if written != 0 {
		t.Fatal("a refused submission wrote an application", written)
	}

	// Renewal verified: two periods, purchase used up, renewal 24 of 30 days left.
	must(tx.Table("instance.instance_renewals").Where("id=?", rid).Update("state", "completed").Error)
	proof := fmt.Sprintf(`{"orderId":"%d","expiresAt":%q}`, renewal, expiry.Format(time.RFC3339))
	must(tx.Table("instance.instance_events").Create(map[string]any{"id": snowflake.GenID(), "instance_id": host, "event_type": "renew", "operator_type": 3, "status": 2, "upstream_request": "{}", "upstream_response": proof, "created_at": now, "updated_at": now}).Error)
	snapshot, calc, _, err := InstancePreview(ctx, tx, customer, host)
	must(err)
	if len(snapshot.Allocations) != 2 || len(calc.Periods) != 2 || calc.Periods[0].Refund != 0 || calc.Periods[1].TotalDays != 30 || calc.Periods[1].RemainingDays != 24 || calc.Refund.String() != "31.20" {
		t.Fatalf("verified renewal quote: %+v", calc)
	}
}
