package order

import (
	"context"
	"strconv"
	"time"

	balance "ddyidc/internal/billing/balance"
	"ddyidc/internal/billing/ledger"

	"gorm.io/gorm"
)

// moduleKinds maps an order item module to the billing line kind. Renewals and upgrades keep
// their own kind so a period view can separate new business from service changes.
var moduleKinds = map[string]ledger.Kind{
	"instance_renewal": ledger.KindRenewal,
	"instance_upgrade": ledger.KindUpgrade,
	"recharge":         ledger.KindRecharge,
}

func ledgerKindFor(module string) ledger.Kind {
	if kind, ok := moduleKinds[module]; ok {
		return kind
	}
	return ledger.KindPurchase
}

// appendOrderLedgerTx records one billing line per order item inside the payment transaction.
// The ledger's unique key (kind, order, order item) makes a repeated payment callback a no-op,
// and a failure here rolls the payment back instead of leaving an untraceable charge.
func appendOrderLedgerTx(tx *gorm.DB, orderID, customerID, amountCents int64, at time.Time) error {
	if tx == nil || orderID <= 0 || customerID <= 0 {
		return nil
	}
	type item struct {
		ID          int64
		ModuleType  string
		ProductName string
		InstanceID  *int64
		Qty         int
		UnitPrice   int64
		Subtotal    int64
	}
	var items []item
	if err := tx.Table("order.order_items").
		Select("id,module_type,product_name,instance_id,qty,unit_price,subtotal").
		Where("order_id=?", orderID).Scan(&items).Error; err != nil {
		return err
	}
	ctx := context.Background()
	if len(items) == 0 {
		// Orders without item rows (legacy or manual) still need one line to be readable.
		_, err := ledger.Append(ctx, tx, ledger.Entry{
			CustomerID:  customerID,
			Kind:        ledger.KindPurchase,
			OrderID:     orderID,
			AmountCents: amountCents,
			ProductName: "订单 " + strconv.FormatInt(orderID, 10),
		}, at)
		return err
	}
	for _, row := range items {
		amount := row.Subtotal
		if amount == 0 {
			amount = int64(row.Qty) * row.UnitPrice
		}
		if amount == 0 {
			continue
		}
		instanceID := int64(0)
		if row.InstanceID != nil {
			instanceID = *row.InstanceID
		}
		if _, err := ledger.Append(ctx, tx, ledger.Entry{
			CustomerID:  customerID,
			Kind:        ledgerKindFor(row.ModuleType),
			OrderID:     orderID,
			OrderItemID: row.ID,
			InstanceID:  instanceID,
			ProductName: row.ProductName,
			AmountCents: amount,
		}, at); err != nil {
			return err
		}
	}
	return nil
}

// appendRefundLedgerTx records a refund as a negative line. The reviewed refund amount is
// stored as a yuan string; the application id keeps repeated completions idempotent.
func appendRefundLedgerTx(tx *gorm.DB, orderID, customerID, applicationID int64, amountYuan string, at time.Time) error {
	if tx == nil || orderID <= 0 || customerID <= 0 || applicationID <= 0 || amountYuan == "" {
		return nil
	}
	amount, err := balance.ParseMoney(amountYuan)
	if err != nil || int64(amount) <= 0 {
		return nil
	}
	_, err = ledger.Append(context.Background(), tx, ledger.Entry{
		CustomerID:  customerID,
		Kind:        ledger.KindRefund,
		OrderID:     orderID,
		OrderItemID: applicationID,
		AmountCents: -int64(amount),
		ProductName: "订单 " + strconv.FormatInt(orderID, 10) + " 退款",
	}, at)
	return err
}
