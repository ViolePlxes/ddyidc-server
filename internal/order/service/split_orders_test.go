package order

import (
	dom "ddyidc/internal/order/domain"
	"testing"
	"time"
)

// 一次买两台 78 元 → 两张 39 元的订单，各自独立退款、续费、开票。
func TestSplitOrderLinesCreatesOneOrderPerMachine(t *testing.T) {
	orderRow := &dom.Order{OrderNo: "DDY-ORIGINAL", CustomerID: 7, TotalAmount: 7800, SetupFee: 0, PayAmount: 7800, Status: dom.OrderStatusPending, CreatedAt: time.Now()}
	item := &dom.OrderItem{ProductID: 42, ProductName: "香港云服务器", Qty: 2, UnitPrice: 3900, Subtotal: 7800}

	orders, items := splitOrderLines(orderRow, item)
	if len(orders) != 2 || len(items) != 2 {
		t.Fatalf("want 2 orders, got %d/%d", len(orders), len(items))
	}
	var sum int64
	for index, row := range orders {
		if items[index].Qty != 1 {
			t.Fatalf("line %d still holds %d machines", index, items[index].Qty)
		}
		if row.TotalAmount != 3900 || row.PayAmount != 3900 || items[index].Subtotal != 3900 {
			t.Fatalf("line %d amount wrong: order=%d pay=%d line=%d", index, row.TotalAmount, row.PayAmount, items[index].Subtotal)
		}
		if row.CouponAmount != 0 || row.CouponID != nil {
			t.Fatalf("line %d kept a coupon", index)
		}
		if items[index].OrderID != 0 {
			t.Fatalf("line %d pre-bound an order id", index)
		}
		sum += row.PayAmount
	}
	if sum != orderRow.TotalAmount {
		t.Fatalf("split total %d != original %d", sum, orderRow.TotalAmount)
	}
}

// 除不尽时由最后一张吸收余数，总额永远等于原单。
func TestSplitOrderLinesAbsorbsRemainder(t *testing.T) {
	orderRow := &dom.Order{TotalAmount: 10000, SetupFee: 100, PayAmount: 10000, Status: dom.OrderStatusPending}
	item := &dom.OrderItem{ProductName: "x", Qty: 3, UnitPrice: 3333, Subtotal: 10000}

	orders, _ := splitOrderLines(orderRow, item)
	if len(orders) != 3 {
		t.Fatalf("want 3 orders, got %d", len(orders))
	}
	var total, setup int64
	for _, row := range orders {
		total += row.TotalAmount
		setup += row.SetupFee
	}
	if total != 10000 || setup != 100 {
		t.Fatalf("remainder lost: total=%d setup=%d", total, setup)
	}
	if orders[2].TotalAmount <= orders[0].TotalAmount {
		t.Fatalf("last line should absorb the remainder: %d vs %d", orders[2].TotalAmount, orders[0].TotalAmount)
	}
}

// 只有一台时保持原样，不产生额外订单。
func TestSplitOrderLinesKeepsSingleMachine(t *testing.T) {
	orderRow := &dom.Order{OrderNo: "DDY-1", TotalAmount: 3900, PayAmount: 3900, Status: dom.OrderStatusPending}
	item := &dom.OrderItem{ProductName: "x", Qty: 1, UnitPrice: 3900, Subtotal: 3900}

	orders, items := splitOrderLines(orderRow, item)
	if len(orders) != 1 || len(items) != 1 {
		t.Fatalf("single machine must stay one order")
	}
	if orders[0].TotalAmount != 3900 || items[0].Qty != 1 || items[0].Subtotal != 3900 {
		t.Fatalf("single machine line changed: %+v", orders[0])
	}
}
