package kkidc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"ddyidc/internal/upstream/provider/contracts"
)

const pathBuy = "/api/v1/buy" // 5.4.1

// procurementBudget bounds the whole open. The buy call itself is a charged single
// attempt: a timeout is an unknown outcome, not a failure to retry.
const procurementBudget = 90 * time.Second

// convergenceBudget bounds the post-purchase poll that waits for the machine to
// reach "running". It never fails the procurement: the money is already spent.
const (
	convergenceAttempts = 6
	convergenceInterval = 5 * time.Second
)

// CreateOrderContext is the platform entry point: the caller's cancellation is
// kept, but the procurement gets its own budget.
func (p *Provider) CreateOrderContext(ctx context.Context, order contracts.OrderInfo) (*contracts.UpstreamOrderResult, error) {
	scoped := *p
	scoped.instanceContext = ctx
	return scoped.createOrder(order)
}

// CreateOrder is the compatibility entry point with the same single-write policy;
// it never mutates the shared provider used by readers.
func (p *Provider) CreateOrder(order contracts.OrderInfo) (*contracts.UpstreamOrderResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), procurementBudget)
	defer cancel()
	scoped := *p
	scoped.instanceContext = ctx
	return scoped.createOrder(order)
}

// CreateHost would create a machine without an order, which is exactly the second
// charge this module forbids. Provisioning runs entirely through CreateOrder.
func (p *Provider) CreateHost(int64) error {
	return errors.New("该商品不支持单独建机，请通过下单开通")
}

// clientToken is the vendor's duplicate guard. It must be unique, alphanumeric
// and at most 64 characters, and the vendor keeps it only briefly, so the value
// is derived from our own ids to stay identical across retries of the same unit.
func clientToken(order contracts.OrderInfo) string {
	base := strings.TrimSpace(order.DownstreamHostID)
	if base == "" {
		base = strings.TrimSpace(order.OrderID)
	}
	var b strings.Builder
	b.WriteString("dy")
	for _, r := range base {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			b.WriteRune(r)
		}
		if b.Len() >= 64 {
			break
		}
	}
	if b.Len() <= 2 {
		b.WriteString(strconv.FormatInt(time.Now().UnixNano(), 10))
	}
	return b.String()
}

type buyResponse struct {
	Identifiers []string
}

// decodeBuy reads the documented array of instance identifiers. The vendor has
// shipped both a bare string array and an object array, so both are accepted and
// anything else is an unusable answer, never a success.
func decodeBuy(raw json.RawMessage) ([]string, error) {
	var identifiers []string
	if json.Unmarshal(raw, &identifiers) == nil {
		cleaned := make([]string, 0, len(identifiers))
		for _, item := range identifiers {
			if id := strings.TrimSpace(item); id != "" {
				cleaned = append(cleaned, id)
			}
		}
		if len(cleaned) > 0 {
			return cleaned, nil
		}
	}
	var objects []struct {
		InstanceID string `json:"instance_id"`
	}
	if json.Unmarshal(raw, &objects) == nil && len(objects) > 0 {
		out := make([]string, 0, len(objects))
		for _, item := range objects {
			if id := strings.TrimSpace(item.InstanceID); id != "" {
				out = append(out, id)
			}
		}
		if len(out) > 0 {
			return out, nil
		}
	}
	return nil, errors.New("开通结果待确认，请联系客服核对")
}

// createOrder opens exactly one machine.
//
// The order of operations matters for money:
//  1. price the exact configuration and compare it with the customer's signed
//     procurement ceiling;
//  2. persist the "payment" checkpoint so a lost answer is recorded as a
//     procurement attempt instead of being silently retried;
//  3. send buy once;
//  4. record the machine identity;
//  5. poll briefly for the running state, without ever failing the purchase.
//
// The account has no balance endpoint, so a funding rejection can only be read
// from the buy answer; it is classified as insufficient_balance and never retried.
func (p *Provider) createOrder(order contracts.OrderInfo) (result *contracts.UpstreamOrderResult, failure error) {
	stage := "validation"
	defer func() {
		if failure != nil {
			failure = contracts.ClassifyProcurementFailure(stage, failure)
		}
	}()
	checkpoint := func(next, invoice, host string) error {
		stage = next
		if order.Checkpoint == nil {
			return nil
		}
		if err := order.Checkpoint(next, invoice, host); err != nil {
			return &contracts.ProcurementFailure{Stage: next, Code: "checkpoint_failed", Cause: err}
		}
		return nil
	}
	if order.ProductID <= 0 || order.Quantity <= 0 || order.Cycle == "" {
		return nil, errors.New("商品、数量与计费周期为必填项")
	}
	if order.Quantity != 1 {
		return nil, errors.New("该商品仅支持单台开通")
	}
	months, ok := cycleMonths(order.Cycle)
	if !ok {
		return nil, errors.New("该商品暂不支持所选计费周期")
	}
	password := strings.TrimSpace(order.Password)
	if password != "" {
		if err := ValidPassword(password); err != nil {
			return nil, err
		}
	}

	ctx := p.baseContext()
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, procurementBudget)
		defer cancel()
	}

	if err := checkpoint("quote", "", ""); err != nil {
		return nil, err
	}
	plans, err := p.linePlans(ctx, order.ProductID)
	if err != nil {
		return nil, err
	}
	reference, ok := referencePlan(plans.Plans)
	if !ok {
		return nil, contracts.ErrProductUnavailable
	}
	_, images, err := p.lineImages(ctx, order.ProductID)
	if err != nil {
		return nil, err
	}
	selected, err := p.selectionFromValues(plans, reference, order.ConfigOptions, images)
	if err != nil {
		return nil, err
	}
	quoted, cost, err := p.quoteOnce(ctx, selected, months)
	if err != nil {
		return nil, err
	}
	if quoted <= 0 {
		return nil, &contracts.ProcurementFailure{Stage: "quote", Code: "quote_invalid"}
	}
	if cost > 0 && quoted < cost {
		return nil, errors.New("商品成本高于售价，已阻止销售，请联系管理员")
	}
	if ceiling := strings.TrimSpace(order.ProcurementCeiling); ceiling != "" {
		limit, parseErr := strconv.ParseFloat(ceiling, 64)
		if parseErr != nil || limit <= 0 || quoted > limit+0.0001 {
			return nil, &contracts.ProcurementFailure{Stage: "quote", Code: "budget_exceeded"}
		}
	}
	encrypted := ""
	if password != "" {
		encrypted, err = EncryptSecret(password, p.Supplier.Secret)
		if err != nil {
			return nil, err
		}
	}
	params, err := selected.buyParams(months, clientToken(order), encrypted)
	if err != nil {
		return nil, err
	}

	if err := checkpoint("payment", "", ""); err != nil {
		return nil, err
	}
	response, err := p.callRaw(ctx, pathBuy, params)
	if err != nil {
		return nil, classifyChargedWrite(err)
	}
	identifiers, decodeErr := decodeBuy(response.Data)
	if decodeErr != nil || len(identifiers) == 0 {
		// The request was written and the answer is unusable: an uncertain
		// charge, never a "nothing happened".
		return nil, &contracts.ProcurementFailure{Stage: "payment", Code: "invalid_response", RequestWritten: true, FirstByte: true}
	}
	instanceID := strings.TrimSpace(identifiers[0])
	if instanceID == "" {
		return nil, &contracts.ProcurementFailure{Stage: "payment", Code: "invalid_response", RequestWritten: true, FirstByte: true}
	}
	if err := checkpoint("paid", instanceID, instanceID); err != nil {
		return nil, err
	}
	p.waitForRunning(ctx, instanceID)
	return &contracts.UpstreamOrderResult{
		// The vendor issues no separate order number for a machine; the instance
		// identity is the only durable reference.
		OrderID: instanceID,
		Status:  "active",
		HostID:  instanceID,
		Cost:    cost,
	}, nil
}

// waitForRunning polls the instance until it reports running. A refusal or a
// timeout is ignored on purpose: the machine is already bought and the platform
// keeps converging it through its own lifecycle sync.
func (p *Provider) waitForRunning(ctx context.Context, instanceID string) {
	for attempt := 0; attempt < convergenceAttempts; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(convergenceInterval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		info, err := p.instanceInfo(ctx, instanceID)
		if err != nil {
			continue
		}
		switch powerOf(info.Status.Int()) {
		case "running", "stopped", "expired", "deleted", "fault":
			return
		}
	}
}

var _ = fmt.Sprintf
