package order

import (
	invoice "ddyidc/internal/billing/api"
	balance "ddyidc/internal/billing/balance"
	"errors"
	"fmt"
	"strings"
	"time"

	dom "ddyidc/internal/order/domain"
	"gorm.io/gorm"
)

// These narrow transaction APIs own platform order status writes. Callers keep
// the surrounding payment/delivery transaction; no nested transaction or remote
// call occurs here. False means the expected owner/state/amount did not match.
func AcceptPaymentTx(tx *gorm.DB, id, customerID, amountCents int64, payType uint8, at time.Time) (bool, error) {
	return acceptPaymentTx(tx, id, customerID, amountCents, &payType, at)
}

// Module orders keep their existing payment-type representation. Their caller
// validates the module receipt/balance debit in the same transaction.
func AcceptModulePaymentTx(tx *gorm.DB, id, customerID, amountCents int64, at time.Time) (bool, error) {
	return acceptPaymentTx(tx, id, customerID, amountCents, nil, at)
}

func acceptPaymentTx(tx *gorm.DB, id, customerID, amountCents int64, payType *uint8, at time.Time) (bool, error) {
	if tx == nil || id <= 0 || customerID <= 0 || amountCents < 0 || at.IsZero() {
		return false, errors.New("invalid order payment transition")
	}
	values := map[string]any{"status": dom.OrderStatusPaid, "paid_at": at, "updated_at": at}
	eligible, e := invoice.CheckOrderPaymentTx(tx, id, customerID, balance.Money(amountCents))
	if e != nil || !eligible {
		return false, e
	}
	if payType != nil {
		values["pay_type"] = *payType
	}
	r := tx.Model(&dom.Order{}).Where("id=? AND customer_id=? AND status=? AND pay_amount=?", id, customerID, dom.OrderStatusPending, amountCents).Updates(values)
	if r.Error != nil || r.RowsAffected != 1 {
		return false, r.Error
	}
	if e = invoice.AcceptSourcePaymentTx(tx, "order", id, customerID, balance.Money(amountCents), fmt.Sprint("order:", id), at); e != nil {
		return false, e
	}
	if e = appendOrderLedgerTx(tx, id, customerID, amountCents, at); e != nil {
		return false, e
	}
	return true, nil
}

func CompletePaidTx(tx *gorm.DB, id, customerID int64, at time.Time) (bool, error) {
	return transitionPaidTx(tx, id, customerID, dom.OrderStatusCompleted, at)
}

// AcceptBalancePaymentTx records the matching debit made in this transaction.
func AcceptBalancePaymentTx(tx *gorm.DB, id, customerID, amountCents int64, at time.Time) (bool, error) {
	if tx == nil || id <= 0 || customerID <= 0 || amountCents <= 0 || at.IsZero() {
		return false, errors.New("invalid balance payment transition")
	}
	eligible, e := invoice.CheckOrderPaymentTx(tx, id, customerID, balance.Money(amountCents))
	if e != nil || !eligible {
		return false, e
	}
	r := tx.Model(&dom.Order{}).Where("id=? AND customer_id=? AND status=? AND pay_amount=?", id, customerID, dom.OrderStatusPending, amountCents).
		Updates(map[string]any{"status": dom.OrderStatusPaid, "balance_amount": amountCents, "pay_type": 3, "paid_at": at, "updated_at": at})
	if r.Error != nil || r.RowsAffected != 1 {
		return false, r.Error
	}
	if e = invoice.AcceptSourcePaymentTx(tx, "order", id, customerID, balance.Money(amountCents), fmt.Sprint("balance-order:", id), at); e != nil {
		return false, e
	}
	if e = appendOrderLedgerTx(tx, id, customerID, amountCents, at); e != nil {
		return false, e
	}
	return true, nil
}

// Captured funds may arrive after cancellation. Only the original owner and
// amount can enter refund compensation; completed/refunded orders never regress.
func RecordCapturedModulePaymentForRefundTx(tx *gorm.DB, id, customerID, amountCents int64, at time.Time) (bool, error) {
	if tx == nil || id <= 0 || customerID <= 0 || amountCents <= 0 || at.IsZero() {
		return false, errors.New("invalid captured payment transition")
	}
	r := tx.Model(&dom.Order{}).Where("id=? AND customer_id=? AND status IN ? AND pay_amount=?", id, customerID, []int{int(dom.OrderStatusPending), int(dom.OrderStatusCancelled)}, amountCents).
		Updates(map[string]any{"status": dom.OrderStatusPaid, "paid_at": at, "updated_at": at})
	if r.Error != nil || r.RowsAffected != 1 {
		return false, r.Error
	}
	if e := invoice.CaptureForRefundTx(tx, "order", id, customerID, balance.Money(amountCents), at); e != nil {
		return false, e
	}
	return true, nil
}

func RefundPaidTx(tx *gorm.DB, id, customerID int64, at time.Time) (bool, error) {
	return transitionPaidTx(tx, id, customerID, dom.OrderStatusRefunded, at)
}

// Reviewed service refunds may be partial or zero after non-refundable fees.
// The payment owner records approval and its frozen calculation in this same tx.
func CompleteReviewedRefundTx(tx *gorm.DB, id, customerID, applicationID int64, at time.Time) (bool, error) {
	return completeReviewedRefundTx(tx, id, customerID, applicationID, at, "order")
}

func CompleteReviewedModuleRefundTx(tx *gorm.DB, id, customerID, applicationID int64, at time.Time) (bool, error) {
	return completeReviewedRefundTx(tx, id, customerID, applicationID, at, "marketplace")
}

func completeReviewedRefundTx(tx *gorm.DB, id, customerID, applicationID int64, at time.Time, source string) (bool, error) {
	if tx == nil || id <= 0 || customerID <= 0 || applicationID <= 0 || at.IsZero() {
		return false, errors.New("invalid reviewed refund transition")
	}
	var proof struct{ Amount, PaidAmount string }
	err := tx.Table("payment.todo_refund_calculations c").Joins("JOIN payment.payment_refunds a ON a.id=c.application_id").Where("c.application_id=? AND c.source=? AND c.object_id=? AND c.customer_id=? AND a.user_id=c.customer_id AND a.status=1 AND a.audit_by IS NOT NULL AND a.audit_at IS NOT NULL AND a.refund_amount=c.amount", applicationID, source, id, customerID).Select("c.amount,c.paid_amount").Take(&proof).Error
	if err != nil {
		return false, err
	}
	next := dom.OrderStatusPartialRefund
	if proof.Amount == proof.PaidAmount {
		next = dom.OrderStatusRefunded
	}
	if proof.Amount == "0.00" {
		next = dom.OrderStatusCompleted
	}
	r := tx.Model(&dom.Order{}).Where("id=? AND customer_id=? AND status IN (2,5,6)", id, customerID).Updates(map[string]any{"status": next, "updated_at": at})
	if r.Error != nil || r.RowsAffected != 1 {
		return false, r.Error
	}
	if e := invoice.RecordReviewedRefundTx(tx, "order", id, customerID, applicationID, source, at); e != nil {
		return false, e
	}
	if e := appendRefundLedgerTx(tx, id, customerID, applicationID, proof.Amount, at); e != nil {
		return false, e
	}
	return true, nil
}

func CancelPendingTx(tx *gorm.DB, id, customerID int64, reason string, at time.Time) (bool, error) {
	if tx == nil || id <= 0 || customerID <= 0 || strings.TrimSpace(reason) == "" || at.IsZero() {
		return false, errors.New("invalid order cancellation transition")
	}
	r := tx.Model(&dom.Order{}).Where("id=? AND customer_id=? AND status=?", id, customerID, dom.OrderStatusPending).
		Updates(map[string]any{"status": dom.OrderStatusCancelled, "cancel_reason": reason, "cancelled_at": at, "updated_at": at})
	if r.Error != nil || r.RowsAffected != 1 {
		return false, r.Error
	}
	if e := invoice.SyncSourceStateTx(tx, "order", id, customerID, at); e != nil {
		return false, e
	}
	return true, nil
}

func transitionPaidTx(tx *gorm.DB, id, customerID int64, next uint8, at time.Time) (bool, error) {
	if tx == nil || id <= 0 || customerID <= 0 || at.IsZero() {
		return false, errors.New("invalid order state transition")
	}
	r := tx.Model(&dom.Order{}).Where("id=? AND customer_id=? AND status=?", id, customerID, dom.OrderStatusPaid).
		Updates(map[string]any{"status": next, "updated_at": at})
	if r.Error != nil || r.RowsAffected != 1 {
		return false, r.Error
	}
	if e := invoice.SyncSourceStateTx(tx, "order", id, customerID, at); e != nil {
		return false, e
	}
	return true, nil
}

// ApplyFundedCouponTx owns the payable-amount update after the module atomically
// locks its funded unit and the ordinary coupon engine locks the user's coupon.
func ApplyFundedCouponTx(tx *gorm.DB, id, user, coupon, discount int64, at time.Time) (bool, error) {
	if tx == nil || id <= 0 || user <= 0 || coupon <= 0 || discount <= 0 || at.IsZero() {
		return false, errors.New("invalid funded coupon transition")
	}
	var proof int64
	if e := tx.Table("marketing.promo_coupon_units u").Joins("JOIN marketing.user_coupons c ON c.id=u.user_coupon_id").Where("u.user_coupon_id=? AND u.recipient_id=? AND u.order_id=? AND u.status='locked' AND u.discount_amount=? AND c.user_id=? AND c.order_id=? AND c.status=1", coupon, user, id, fmt.Sprintf("%d.%02d", discount/100, discount%100), user, id).Count(&proof).Error; e != nil {
		return false, e
	}
	if proof != 1 {
		return false, errors.New("funded coupon proof missing")
	}
	r := tx.Model(&dom.Order{}).Where("id=? AND customer_id=? AND status=1 AND coupon_id IS NULL AND discount_amount=0 AND pay_amount>?", id, user, discount).Updates(map[string]any{"coupon_id": coupon, "coupon_amount": discount, "discount_amount": discount, "pay_amount": gorm.Expr("pay_amount-?", discount), "updated_at": at})
	if r.Error != nil || r.RowsAffected != 1 {
		return false, r.Error
	}
	if e := invoice.IssueOrderTx(tx, id); e != nil {
		return false, e
	}
	return true, nil
}

// UpdateUnpaidRenewalAmountTx follows the matching order coupon transition in
// the same transaction; renewal stores yuan while platform orders use cents.
func UpdateUnpaidRenewalAmountTx(tx *gorm.DB, id, user, cents int64) error {
	if tx == nil || id <= 0 || user <= 0 || cents <= 0 {
		return errors.New("invalid renewal amount transition")
	}
	r := tx.Table("instance.instance_renewals").Where("order_id=? AND customer_id=? AND state='unpaid'", id, user).Update("amount", fmt.Sprintf("%d.%02d", cents/100, cents%100))
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected != 1 {
		return errors.New("renewal state changed")
	}
	return nil
}

// SettleReviewedMachineRefundTx moves one order that a machine-level refund
// covered into its refunded state. The refund workflow owns the money, this
// repository owns the order status write.
func SettleReviewedMachineRefundTx(tx *gorm.DB, id, customerID int64, next uint8, at time.Time) (bool, error) {
	if tx == nil || id <= 0 || customerID <= 0 || at.IsZero() {
		return false, errors.New("invalid machine refund transition")
	}
	if next != dom.OrderStatusRefunded && next != dom.OrderStatusPartialRefund {
		return false, errors.New("invalid machine refund status")
	}
	r := tx.Model(&dom.Order{}).Where("id=? AND customer_id=? AND status IN (2,5,6)", id, customerID).Updates(map[string]any{"status": next, "updated_at": at})
	if r.Error != nil {
		return false, r.Error
	}
	return r.RowsAffected == 1, nil
}
