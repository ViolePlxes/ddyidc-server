package adminread

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	balance "ddyidc/internal/billing/balance"
	ordersvc "ddyidc/internal/order/service"
	"ddyidc/internal/shared/snowflake"
	"ddyidc/pkg/auth"
	"github.com/zeromicro/go-zero/rest"
	"gorm.io/gorm"
)

// ProxyOrderer is the customer order service. The proxy endpoint only sequences
// the customer's own calls — create order, optional balance credit through the
// existing admin adjustment path, balance payment — so pricing, the quote gate,
// provisioning and every ledger rule stay exactly as the customer flow has them.
type ProxyOrderer interface {
	CreateOrder(ctx context.Context, customerID int64, input *ordersvc.CreateOrderInput) (*ordersvc.OrderView, error)
	PayBalance(ctx context.Context, customerID, orderID int64) (*ordersvc.OrderView, error)
}

type proxyOrderHandler struct {
	handler
	orders ProxyOrderer
}

type proxyOrderInput struct {
	ProductID     string `json:"productId"`
	SpecID        string `json:"specId"`
	DurationMonth int    `json:"durationMonth"`
	Quantity      int    `json:"quantity"`
	BillingCycle  string `json:"billingCycle"`
	Mode          string `json:"mode"`
	Notes         string `json:"notes"`
	RequestID     string `json:"requestId"`
}

// RegisterProxyOrders exposes "place this order for the customer" as an admin
// action on top of the unchanged customer order service.
func RegisterProxyOrders(server *rest.Server, db *gorm.DB, jwt *auth.Manager, orders ProxyOrderer) {
	h := &proxyOrderHandler{handler: handler{db: db, auth: jwt}, orders: orders}
	server.AddRoutes([]rest.Route{{Method: http.MethodPost, Path: "/admin/v1/clients/:id/proxy-order", Handler: h.create}})
}

func (h *proxyOrderHandler) create(w http.ResponseWriter, r *http.Request) {
	customerID, ok := h.detailID(w, r)
	if !ok {
		return
	}
	actor, name, e := h.balanceActor(r)
	if e != nil {
		writeError(w, 403, "管理员会话无效")
		return
	}
	var in proxyOrderInput
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384))
	dec.DisallowUnknownFields()
	if e = dec.Decode(&in); e != nil {
		writeError(w, 400, "下单参数格式错误")
		return
	}
	in.ProductID = strings.TrimSpace(in.ProductID)
	in.Notes = strings.TrimSpace(in.Notes)
	in.RequestID = strings.TrimSpace(in.RequestID)
	if in.RequestID == "" {
		in.RequestID = r.Header.Get("Idempotency-Key")
	}
	if in.Mode != "balance" && in.Mode != "credit_then_balance" {
		writeError(w, 400, "请选择直接余额扣款或先加款再扣款")
		return
	}
	if in.ProductID == "" || in.DurationMonth < 1 || in.DurationMonth > 36 || in.Quantity < 1 || in.Quantity > 10 {
		writeError(w, 400, "商品、时长与数量不合法")
		return
	}
	if len(in.Notes) < 2 || len([]rune(in.Notes)) > 500 {
		writeError(w, 400, "请填写 2–500 字的代客下单原因")
		return
	}
	if len(in.RequestID) < 8 || len(in.RequestID) > 64 {
		writeError(w, 400, "幂等键无效")
		return
	}
	var customer struct{ Username string }
	if e = h.db.WithContext(r.Context()).Table("customer.customers").Select("username").Where("id=? AND status=1 AND deleted_at IS NULL", customerID).Take(&customer).Error; e != nil {
		writeError(w, 400, "用户不存在或已停用")
		return
	}
	view, e := h.orders.CreateOrder(r.Context(), customerID, &ordersvc.CreateOrderInput{
		ProductID: in.ProductID, SpecID: in.SpecID, DurationMonth: in.DurationMonth,
		Quantity: in.Quantity, BillingCycle: in.BillingCycle, Remark: in.Notes, RequestID: in.RequestID,
	})
	if e != nil {
		writeError(w, 400, e.Error())
		return
	}
	orderID, e := parseIDString(view.ID)
	if e != nil {
		writeError(w, 500, "订单编号异常")
		return
	}
	credited := false
	if in.Mode == "credit_then_balance" {
		if !hasBalancePermission(r.Context(), h.db, actor, "adjust") {
			writeError(w, 403, "没有余额调增权限，无法先加款再扣款")
			return
		}
		amount := balance.Money(view.PayAmount)
		if view.PayAmount <= 0 {
			writeError(w, 409, "订单金额异常，未执行加款")
			return
		}
		if _, e = balance.New(h.db).Change(r.Context(), balance.ChangeRequest{
			CustomerID: customerID, Type: "manual_credit", Amount: amount.String(),
			RefType: "customer", RefID: customerID, Channel: "admin_manual",
			RequestID: "proxy-order-credit-" + in.RequestID, AdminID: actor, AdminName: name,
			OperatorIP: requestIP(r), Notes: "代客下单预充值：" + in.Notes,
		}); e != nil {
			writeError(w, 400, "加款失败："+e.Error())
			return
		}
		credited = true
	}
	paid, e := h.orders.PayBalance(r.Context(), customerID, orderID)
	if e != nil {
		writeError(w, 400, "余额支付失败："+e.Error())
		return
	}
	if e = h.db.WithContext(r.Context()).Table("customer.admin_customer_audits").Create(map[string]any{
		"id": snowflake.GenID(), "customer_id": customerID, "admin_id": actor, "admin_name": name,
		"action": "proxy_order", "fields": "order=" + view.OrderNo + ";mode=" + in.Mode + ";credited=" + boolText(credited) + ";notes=" + in.Notes,
		"operator_ip": requestIP(r), "created_at": time.Now(),
	}).Error; e != nil {
		writeError(w, 500, "订单已提交，但审计记录失败，请人工登记")
		return
	}
	writeJSON(w, map[string]any{
		"orderId": paid.ID, "orderNo": paid.OrderNo, "payAmount": paid.PayAmount,
		"status": paid.Status, "paid": paid.Status >= 1, "credited": credited,
	})
}

func parseIDString(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "0" {
		return 0, errors.New("订单编号为空")
	}
	var value int64
	for _, ch := range raw {
		if ch < '0' || ch > '9' {
			return 0, errors.New("订单编号非法")
		}
		value = value*10 + int64(ch-'0')
	}
	return value, nil
}

func boolText(v bool) string {
	if v {
		return "true"
	}
	return "false"
}
