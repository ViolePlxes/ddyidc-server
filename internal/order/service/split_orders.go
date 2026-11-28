package order

import (
	"context"
	"ddyidc/internal/certification"
	invoice "ddyidc/internal/billing/api"
	dom "ddyidc/internal/order/domain"
	"ddyidc/internal/order/inventory"
	"ddyidc/internal/shared/tasks"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
)

// splitOrderLines turns one purchase of N machines into N single-machine orders.
//
// "一台机器就是一台机器": every machine is paid, refunded and renewed on its own
// order, so a refund never has to divide a multi-machine total again. The last
// line absorbs the rounding remainder so the sum is always exactly the original
// amount, and the coupon stays on the first line only.
func splitOrderLines(orderRow *dom.Order, item *dom.OrderItem) ([]*dom.Order, []*dom.OrderItem) {
	units := int(item.Qty)
	if units < 1 {
		units = 1
	}
	orders := make([]*dom.Order, 0, units)
	items := make([]*dom.OrderItem, 0, units)
	remainingTotal, remainingSetup := orderRow.TotalAmount, orderRow.SetupFee
	for index := 0; index < units; index++ {
		total := orderRow.TotalAmount / int64(units)
		setup := orderRow.SetupFee / int64(units)
		if index == units-1 {
			total, setup = remainingTotal, remainingSetup
		}
		row := *orderRow
		row.ID = 0
		row.TotalAmount = total
		row.SetupFee = setup
		row.PayAmount = total
		row.CouponAmount = 0
		row.DiscountAmount = 0
		row.CouponID = nil
		line := *item
		line.ID = 0
		line.Qty = 1
		line.Subtotal = total
		line.SetupFee = setup
		orders = append(orders, &row)
		items = append(items, &line)
		remainingTotal -= total
		remainingSetup -= setup
	}
	return orders, items
}

// createPerMachineOrders writes the split lines, each with its own invoice,
// stock reservation and delivery unit. The coupon, when present, applies to the
// first machine only.
func (s *Service) createPerMachineOrders(ctx context.Context, customerID int64, input *CreateOrderInput, prepared *PreparedOrder, fingerprint string) (*OrderView, error) {
	if prepared.couponID > 0 {
		// A coupon is bound to the order it discounts. With one order per machine a
		// coupon would only ever reduce one machine's price, which changes its meaning,
		// so multi-machine purchases ask the customer to order per machine instead.
		return nil, errors.New("一次购买多台时暂不支持使用优惠券，请按台分别下单")
	}
	orders, items := splitOrderLines(prepared.order, prepared.item)
	productID := prepared.item.ProductID
	var replayID int64
	createdItems := make([]*dom.OrderItem, 0, len(items))
	if err := s.repo.Transaction(ctx, func(tx *gorm.DB) error {
		id, err := claimCreateRequest(tx, customerID, input, fingerprint)
		if err != nil {
			return err
		}
		if id != 0 {
			replayID = id
			return nil
		}
		if err := certification.CheckPurchase(tx, customerID); err != nil {
			return err
		}
		if err := s.checkPreparedSupplierTx(ctx, tx, prepared); err != nil {
			return err
		}
		for index, row := range orders {
			row.OrderNo = generateOrderNo()
			if err := s.repo.CreateOrderTx(ctx, tx, row); err != nil {
				return err
			}
			items[index].OrderID = row.ID
			if err := s.repo.CreateItemTx(ctx, tx, items[index]); err != nil {
				return err
			}
			if err := inventory.Reserve(tx, row.ID, productID, 1); err != nil {
				return err
			}
			if row.PayAmount < 0 {
				return fmt.Errorf("订单应付金额无效")
			}
			if err := invoice.IssueOrderTx(tx, row.ID); err != nil {
				return err
			}
			if row.PayAmount == 0 {
				if row.TotalAmount <= 0 || row.CouponAmount != row.TotalAmount {
					return fmt.Errorf("零元付订单抵扣依据无效")
				}
				now := time.Now()
				result := tx.Model(&dom.Order{}).Where("id=? AND status=? AND pay_amount=0", row.ID, dom.OrderStatusPending).Updates(map[string]any{"status": dom.OrderStatusPaid, "paid_at": now})
				if result.Error != nil {
					return result.Error
				}
				if result.RowsAffected != 1 {
					return fmt.Errorf("零元付订单状态已变化")
				}
				row.Status, row.PaidAt = dom.OrderStatusPaid, &now
				if err := invoice.AcceptSourcePaymentTx(tx, "order", row.ID, customerID, 0, fmt.Sprint("zero-order:", row.ID), now); err != nil {
					return err
				}
				if err := inventory.Consume(tx, row.ID); err != nil {
					return err
				}
				if err := tasks.EnqueuePayment(tx, fmt.Sprintf("zero-order:%d", row.ID), tasks.PaymentPayload{CustomerID: customerID, BusinessID: row.ID, BusinessType: "order", Channel: "discount", AmountFen: 0}); err != nil {
					return err
				}
			}
			createdItems = append(createdItems, items[index])
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("创建订单失败: %w", err)
	}
	if replayID != 0 {
		return s.replayOrder(ctx, customerID, replayID)
	}
	views := make([]*OrderView, 0, len(orders))
	for index, row := range orders {
		view := orderToView(row)
		view.Items = []OrderItemView{itemToView(createdItems[index])}
		views = append(views, view)
		s.notifyOrderCreated(ctx, row, createdItems[index])
	}
	siblings := make([]OrderView, 0, len(views)-1)
	for _, extra := range views[1:] {
		siblings = append(siblings, *extra)
	}
	views[0].Siblings = siblings
	return views[0], nil
}
