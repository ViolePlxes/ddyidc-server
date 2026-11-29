package kkidc

import (
	"context"
	"errors"
	"strconv"

	"ddyidc/internal/upstream/provider/contracts"
)

type priceData struct {
	OriginalPrice flexFloat `json:"original_price"`
	PayPrice      flexFloat `json:"pay_price"`
	DiscountType  flexFloat `json:"discount_type"`
	Discount      flexFloat `json:"discount"`
}

// quoteOnce prices one machine. original_price is the vendor list price (the
// customer-facing amount) and pay_price is what our agent account is charged.
func (p *Provider) quoteOnce(ctx context.Context, sel selection, months int) (original float64, cost float64, err error) {
	params, err := sel.quoteParams(months)
	if err != nil {
		return 0, 0, err
	}
	var data priceData
	if err := p.call(ctx, pathQuote, params, &data); err != nil {
		return 0, 0, err
	}
	return data.OriginalPrice.Float(), data.PayPrice.Float(), nil
}

// quoteMonths prices one cycle and refuses a configuration whose list price
// would undercut our own cost.
func (p *Provider) quoteMonths(ctx context.Context, sel selection, months int) (float64, error) {
	original, cost, err := p.quoteOnce(ctx, sel, months)
	if err != nil {
		return 0, err
	}
	if original <= 0 {
		return 0, errors.New("暂未获取到有效报价，请稍后重试")
	}
	if cost > 0 && original < cost {
		// A list price below our own cost would mean a loss-making sale; refuse
		// instead of quietly selling at the lower number.
		return 0, errors.New("商品成本高于售价，已阻止销售，请联系管理员")
	}
	return original, nil
}

// Quote never mutates a cart or a machine: it only asks the vendor for the price
// of the exact configuration the customer is looking at.
func (p *Provider) Quote(ctx context.Context, in contracts.QuoteRequest) (*contracts.QuoteResult, error) {
	months, ok := cycleMonths(in.Cycle)
	if !ok {
		return nil, errors.New("该商品暂不支持所选计费周期")
	}
	if in.Quantity != 1 {
		return nil, errors.New("该商品仅支持单台购买")
	}
	ctx, cancel := context.WithTimeout(ctx, requestBudget)
	defer cancel()
	plans, err := p.linePlans(ctx, in.ProductID)
	if err != nil {
		return nil, err
	}
	reference, ok := referencePlan(plans.Plans)
	if !ok {
		return nil, contracts.ErrProductUnavailable
	}
	_, images, err := p.lineImages(ctx, in.ProductID)
	if err != nil {
		return nil, err
	}
	selected, err := p.selectionFromValues(plans, reference, in.ConfigOptions, images)
	if err != nil {
		return nil, err
	}
	amount, err := p.quoteMonths(ctx, selected, months)
	if err != nil {
		return nil, err
	}
	text := strconv.FormatFloat(amount, 'f', 2, 64)
	return &contracts.QuoteResult{Total: text, RenewalUnit: text, SetupUnit: "0.00", Currency: "CNY"}, nil
}
