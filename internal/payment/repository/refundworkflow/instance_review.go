package refundworkflow

import (
	invoice "ddyidc/internal/billing/api"
	balance "ddyidc/internal/billing/balance"
	instance "ddyidc/internal/instance/domain"
	order "ddyidc/internal/order/domain"
	orderstate "ddyidc/internal/order/repository"
	"encoding/json"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"time"
)

func loadMachineSnapshot(tx *gorm.DB, applicationID int64) (MachineSnapshot, error) {
	var out MachineSnapshot
	var req Request
	if err := tx.Where("application_id=?", applicationID).Take(&req).Error; err != nil {
		return out, ErrCalculation
	}
	if req.Source != "instance" {
		return out, ErrConflict
	}
	if err := json.Unmarshal(req.Snapshot, &out); err != nil {
		return out, ErrCalculation
	}
	return out, nil
}

// lockInstanceSource locks the machine and then every order that the machine
// refund touches, in ascending id order so concurrent reviews cannot deadlock.
func lockInstanceSource(tx *gorm.DB, r Request) error {
	var h instance.Host
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND customer_id=?", r.ObjectID, r.CustomerID).Take(&h).Error; err != nil {
		return ErrConflict
	}
	snapshot, err := loadMachineSnapshot(tx, r.ApplicationID)
	if err != nil {
		return err
	}
	for _, allocation := range snapshot.Allocations {
		var id int64
		if err := tx.Table("`order`.orders").Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND customer_id=?", allocation.OrderID, r.CustomerID).Scan(&id).Error; err != nil {
			return err
		}
	}
	return nil
}

// orderRefundCeiling reports whether settling this application would push the
// refunded total for one order past what the customer actually paid.
//
// Counted states are the ones that consume order money: 4 = refunded, 1 = approved
// and awaiting the credit. Pending (0) is excluded so a sibling machine's request
// does not block the correct settlement of this one, and rejected (2) is excluded
// because it never moved money. The order row stays locked for the whole review,
// so an earlier approval is already visible to the next one.
func orderRefundCeiling(tx *gorm.DB, orderID, applicationID int64, paid int64) (bool, error) {
	var committed string
	if err := tx.Table("payment.payment_refunds").
		Select("COALESCE(SUM(refund_amount),0)").
		Where("order_id=? AND status IN (1,4) AND id<>?", orderID, applicationID).
		Scan(&committed).Error; err != nil {
		return false, err
	}
	var mine string
	if err := tx.Table("payment.payment_refunds").Select("refund_amount").
		Where("id=?", applicationID).Scan(&mine).Error; err != nil {
		return false, err
	}
	return sumExceeds(committed, mine, balance.Money(paid)), nil
}

// sumExceeds compares money strings against a ceiling without floating point.
func sumExceeds(first, second string, ceiling balance.Money) bool {
	a, err := balance.ParseMoney(first)
	if err != nil {
		return true
	}
	b, err := balance.ParseMoney(second)
	if err != nil {
		return true
	}
	return a+b > ceiling
}

// refundableInstanceState reports whether a machine in this state may still be// refunded. Provisioning (1), provisioning in flight (2) and abnormal (5) are
// refused; running (3), stopped (4) and already deleted (6) are allowed, because
// a machine that no longer exists is exactly what the customer is refunded for.
func refundableInstanceState(status uint8) bool {
	switch status {
	case 1, 2, 5:
		return false
	}
	return true
}

// verifyInstanceEntitlement refuses to refund a machine that is still being
// provisioned, already destroyed, or has another refund in flight.
//
// manualDecision marks a refund whose amount an administrator deliberately chose
// (direct balance credit). A human decision is never blocked by the order ceiling:
// the invoice settlement still refuses to move more money than the order received,
// and the operator is the one accountable for the amount.
func verifyInstanceEntitlement(tx *gorm.DB, r Request, _ Snapshot, manualDecision bool) error {
	var h instance.Host
	if err := tx.Where("id=? AND customer_id=?", r.ObjectID, r.CustomerID).Take(&h).Error; err != nil {
		return ErrEntitlement
	}
	// A deleted machine (status 6) stays refundable: the customer paid for a
	// service that is already gone, and finalizeInstance is prepared to settle
	// orders for a host that is already at status 6. Only a machine that is still
	// being provisioned, stuck in an abnormal state, or unknown cannot be settled.
	if !refundableInstanceState(h.Status) {
		return ErrEntitlement
	}
	var active int64
	if err := tx.Table("payment.payment_refunds a").Joins("JOIN payment.todo_refund_requests q ON q.application_id=a.id").Where("q.source='instance' AND q.object_id=? AND a.status<>2 AND a.id<>?", r.ObjectID, r.ApplicationID).Count(&active).Error; err != nil {
		return err
	}
	if active != 0 {
		return ErrEntitlement
	}
	snapshot, err := loadMachineSnapshot(tx, r.ApplicationID)
	if err != nil {
		return err
	}
	for _, allocation := range snapshot.Allocations {
		if allocation.OrderID <= 0 || allocation.Paid <= 0 {
			return ErrCalculation
		}
		var row struct {
			Status    uint8
			PayAmount int64
		}
		if err := tx.Table("`order`.orders").Select("status,pay_amount").Where("id=? AND customer_id=?", allocation.OrderID, r.CustomerID).Take(&row).Error; err != nil {
			return ErrEntitlement
		}
		if row.Status != order.OrderStatusPaid && row.Status != order.OrderStatusCompleted && row.Status != order.OrderStatusPartialRefund {
			return ErrEntitlement
		}
		// One machine is one machine: this machine's share plus every other in-flight
		// or completed refund on the same order may never exceed what was paid, so two
		// machines on one line cannot each refund the whole line. An administrator who
		// chose the amount by hand is not stopped here; the invoice settlement below
		// still caps the total at what the order actually received.
		if manualDecision {
			continue
		}
		ceiling, err := orderRefundCeiling(tx, allocation.OrderID, r.ApplicationID, row.PayAmount)
		if err != nil {
			return err
		}
		if ceiling {
			return ErrRefundCeiling
		}
	}
	return nil
}

// finalizeInstance splits the reviewed refund over the orders that supplied the
// machine periods, settles each invoice with its own share and destroys the
// machine entitlement.
func finalizeInstance(tx *gorm.DB, r Request, calc Calculation, now time.Time) error {
	snapshot, err := loadMachineSnapshot(tx, r.ApplicationID)
	if err != nil {
		return err
	}
	if len(calc.Periods) != len(snapshot.Allocations) {
		return ErrCalculation
	}
	shares := map[int64]balance.Money{}
	orderIDs := []int64{}
	var shares_total balance.Money
	for index, quote := range calc.Periods {
		orderID := snapshot.Allocations[index].OrderID
		if _, seen := shares[orderID]; !seen {
			orderIDs = append(orderIDs, orderID)
		}
		shares[orderID] += quote.Refund
		shares_total += quote.Refund
	}
	// The credit, the invoice and the order split must agree. A manual amount that
	// only moved Calculation.Refund used to leave Periods at the daily estimate.
	if shares_total != calc.Refund {
		return ErrCalculation
	}
	allocations := make([]invoice.RefundAllocation, 0, len(orderIDs))
	statuses := map[int64]uint8{}
	for _, orderID := range orderIDs {
		amount := shares[orderID]
		var row struct{ PayAmount int64 }
		if err := tx.Table("`order`.orders").Select("pay_amount").Where("id=? AND customer_id=?", orderID, r.CustomerID).Take(&row).Error; err != nil {
			return ErrConflict
		}
		if amount < 0 || amount > balance.Money(row.PayAmount) {
			return ErrConflict
		}
		if amount == 0 {
			// Nothing of this order is refunded (fully used period): keep the
			// order and its invoice untouched.
			delete(shares, orderID)
			continue
		}
		next := order.OrderStatusPartialRefund
		if amount == balance.Money(row.PayAmount) {
			next = order.OrderStatusRefunded
		}
		statuses[orderID] = next
		allocations = append(allocations, invoice.RefundAllocation{OrderID: orderID, Amount: amount, Paid: balance.Money(row.PayAmount)})
	}
	refundedOrders := make([]int64, 0, len(statuses))
	for _, orderID := range orderIDs {
		if _, ok := statuses[orderID]; ok {
			refundedOrders = append(refundedOrders, orderID)
		}
	}
	// Settle the invoices while the orders are still in a paid state: the invoice
	// reader derives its paid amount and status from the order.
	if err := invoice.RecordRefundAllocationsTx(tx, "order", r.ApplicationID, allocations, now); err != nil {
		return err
	}
	for _, orderID := range refundedOrders {
		settled, err := orderstate.SettleReviewedMachineRefundTx(tx, orderID, r.CustomerID, statuses[orderID], now)
		if err != nil || !settled {
			return ErrConflict
		}
		if err := tx.Table("`order`.delivery_units").Where("order_id=? AND status='pending'", orderID).Updates(map[string]any{"status": "cancelled", "updated_at": now}).Error; err != nil {
			return err
		}
	}
	destroyed := tx.Table("instance.instances").Where("id=? AND customer_id=? AND status IN (3,4,6)", r.ObjectID, r.CustomerID).Updates(map[string]any{"status": 6, "expires_at": now, "updated_at": now})
	if destroyed.Error != nil || destroyed.RowsAffected != 1 {
		return ErrConflict
	}
	if err := tx.Table("instance.instance_renewals").Where("instance_id=? AND state IN ('unpaid','invoiced_verified')", r.ObjectID).Updates(map[string]any{"state": "cancelled", "updated_at": now}).Error; err != nil {
		return err
	}
	return tx.Exec("UPDATE system.durable_tasks SET status='cancelled',updated_at=? WHERE status='pending' AND JSON_UNQUOTE(JSON_EXTRACT(payload,'$.businessType'))='order' AND JSON_UNQUOTE(JSON_EXTRACT(payload,'$.businessId')) IN ?", now, orderIDs).Error
}
