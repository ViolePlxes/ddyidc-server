package instance

import (
	"context"
	"errors"
	"strconv"
	"time"

	order "ddyidc/internal/order/domain"
	orderstate "ddyidc/internal/order/repository"
	"ddyidc/internal/shared/snowflake"

	"gorm.io/gorm"
)

// A renewing customer may reuse the unpaid order only while the price stays close: a
// five-percent drift is the same order with a refreshed snapshot, anything larger is a
// different purchase. Tencent Cloud and 智简魔方 both let the customer continue an existing
// order instead of failing the request.
const renewalReuseTolerancePercent = 5

// errRenewalRebuildConflict reports an order that stopped being payable while rebuilding.
var errRenewalRebuildConflict = errors.New("续费订单状态已变化，请重新发起续费")

func withinRenewalReuseTolerance(previousAmount, newAmount int64) bool {
	if previousAmount <= 0 || newAmount <= 0 {
		return previousAmount == newAmount
	}
	diff := previousAmount - newAmount
	if diff < 0 {
		diff = -diff
	}
	return diff*100 <= newAmount*renewalReuseTolerancePercent
}

// closeRenewalForRebuild closes an unpaid renewal whose price or cycle no longer applies so the
// same request can create a fresh one. The order goes through the shared transition helper and
// the audit keeps the supplier invoice number visible for operations.
func (s *Service) closeRenewalForRebuild(ctx context.Context, tx *gorm.DB, customer int64, previous Renewal, o order.Order, newAmount string) error {
	now := time.Now().UTC()
	const reason = "续费价格或周期已变更，旧单关闭后重建"
	cancelled, err := orderstate.CancelPendingTx(tx, o.ID, customer, reason, now)
	if err != nil {
		return err
	}
	if !cancelled {
		// Paid or cancelled meanwhile: the caller must reload instead of overwriting.
		return errRenewalRebuildConflict
	}
	update := tx.Model(&Renewal{}).
		Where("id=? AND state IN ?", previous.ID, []string{"unpaid", "invoiced_verified"}).
		Updates(map[string]any{"state": "cancelled", "last_error": reason, "updated_at": now})
	if update.Error != nil {
		return update.Error
	}
	notes := reason + "；新金额 " + newAmount + "，原金额 " + previous.Amount.String()
	if previous.InvoiceID != "" {
		notes += "；供应商发票 " + previous.InvoiceID + " 需人工核实是否作废"
	}
	return tx.Table("system.todo_audits").Create(map[string]any{
		"id":          snowflake.GenID(),
		"request_id":  "RENEWAL-REBUILD:" + strconv.FormatInt(previous.ID, 10),
		"kind":        "renewals",
		"source":      "instance",
		"object_id":   previous.InstanceID,
		"action":      "close_for_rebuild",
		"admin_id":    0,
		"operator_ip": "",
		"notes":       notes,
		"created_at":  now,
	}).Error
}
