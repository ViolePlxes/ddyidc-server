package instance

import (
	"context"
	dom "ddyidc/internal/instance/domain"
	repo "ddyidc/internal/instance/repository"
	"ddyidc/internal/shared/snowflake"
	"ddyidc/internal/upstream/provider/contracts"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type ImportInput struct {
	ProductID          string `json:"productId"`
	UpstreamInstanceID string `json:"upstreamInstanceId"`
}

func (s *Service) ImportProducts(ctx context.Context) ([]repo.ImportProduct, error) {
	r, ok := s.repo.(repo.ImportRepository)
	if !ok {
		return nil, ErrUnsupported
	}
	return r.ImportProducts(ctx)
}
func (s *Service) Import(ctx context.Context, customerID int64, in ImportInput) (*dom.Host, error) {
	actor, adminID := actionActor(ctx, customerID)
	if actor != 2 || adminID <= 0 {
		return nil, ErrForbidden
	}
	productID, e := strconv.ParseInt(in.ProductID, 10, 64)
	if e != nil || productID <= 0 {
		return nil, errors.New("请选择已对接产品")
	}
	// A supplier instance id is not required to be numeric: kkidc prints identifiers
	// such as "kk-3f…", and the adapter bridge (hostDetail) resolves either shape.
	instanceID := strings.TrimSpace(in.UpstreamInstanceID)
	if !validInstanceIdentity(instanceID) {
		return nil, errors.New("请输入有效的实例编号（不是商品 ID）")
	}
	r, ok := s.repo.(repo.ImportRepository)
	if !ok {
		return nil, ErrUnsupported
	}
	products, e := r.ImportProducts(ctx)
	if e != nil {
		return nil, e
	}
	var product *repo.ImportProduct
	for i := range products {
		if products[i].ID == productID {
			if product != nil {
				return nil, errors.New("产品存在多个对接关系，请先修正")
			}
			product = &products[i]
		}
	}
	if product == nil {
		return nil, errors.New("产品未对接或供应商已停用")
	}
	p, e := s.providers.ProviderFor(strconv.FormatInt(product.SupplierID, 10))
	if e != nil {
		return nil, errors.New("供应商配置不可用")
	}
	upstream, ok := p.(contracts.InstanceProvider)
	if !ok {
		return nil, ErrUnsupported
	}
	detail, e := hostDetail(upstream, instanceID)
	if e != nil {
		return nil, fmt.Errorf("读取实例信息失败：%w", e)
	}
	if detail == nil || strings.TrimSpace(detail.ID) != instanceID {
		return nil, errors.New("实例信息校验未通过，未保存")
	}
	if detail.ProductID != strconv.FormatInt(product.UpstreamProductID, 10) {
		return nil, errors.New("实例所属商品与所选产品不一致，未保存")
	}
	snapshot := snapshotFromUpstream(detail)
	// The imported machine has no purchase order, so the renewal price cannot
	// come from the order history; ask the supplier while the operator waits and
	// store it, otherwise the console keeps showing "未同步" for the fee.
	if rp, ok := p.(contracts.RenewalProvider); ok {
		if quotes, quoteErr := hostRenewalQuotes(rp, instanceID); quoteErr == nil {
			applyRenewalQuoteToSnapshot(snapshot, quotes, detail.BillingCycle)
		}
	}
	raw, e := json.Marshal(snapshot)
	if e != nil {
		return nil, e
	}
	now := time.Now()
	id := snowflake.GenID()
	host := &dom.Host{ID: id, InstanceNo: "IMP" + strconv.FormatInt(id, 10), CustomerID: customerID, ProductID: product.ID, ProductName: product.Name, ModuleType: product.ModuleType, ConfigSnapshot: string(raw), Status: statusCode(detail.Status, 1), UpstreamProviderID: &product.SupplierID, UpstreamInstanceID: detail.ID, PrimaryIP: detail.PrimaryIP, SubnetMask: detail.SubnetMask, Gateway: detail.Gateway, OperatingSystem: detail.OperatingSystem, PowerStatus: detail.PowerStatus, ActivatedAt: detail.ActivatedAt, ExpiresAt: detail.ExpiresAt, LastSyncedAt: &now, CreatedAt: now, UpdatedAt: now}
	return r.SaveImported(ctx, host, adminID, *product)
}
func snapshotFromUpstream(detail *contracts.InstanceDetail) map[string]any {
	config := map[string]any{}
	for i, item := range detail.Config {
		config[fmt.Sprintf("upstream_%s_%d", item.ID, i)] = map[string]any{"value": item.Value, "field": item.Field, "displayName": item.Name, "displayValue": item.Value, "position": i}
	}
	display := map[string]any{"hostname": detail.Hostname, "operatingSystem": detail.OperatingSystem, "billingCycle": detail.BillingCycle}
	if detail.Port != "" {
		display["port"] = detail.Port
	}
	return map[string]any{"configOptions": config, "hostname": detail.Hostname, "billingCycle": detail.BillingCycle, "listDisplay": display, "source": "upstream_import"}
}

// applyRenewalQuoteToSnapshot records the customer renewal price an imported
// machine has no order for. Without it the console shows "未同步" for the fee,
// because the list reads listDisplay.renewalAmount from the snapshot.
func applyRenewalQuoteToSnapshot(snapshot map[string]any, quotes []contracts.RenewalQuote, cycle string) bool {
	if len(quotes) == 0 {
		return false
	}
	pick := quotes[0]
	for _, quote := range quotes {
		if cycle != "" && quote.Cycle == cycle {
			pick = quote
			break
		}
	}
	if strings.TrimSpace(pick.OriginalAmount) == "" {
		return false
	}
	display, ok := snapshot["listDisplay"].(map[string]any)
	if !ok {
		return false
	}
	display["renewalAmount"] = pick.OriginalAmount
	if pick.Cycle != "" {
		display["billingCycle"] = pick.Cycle
		snapshot["billingCycle"] = pick.Cycle
	}
	return true
}
