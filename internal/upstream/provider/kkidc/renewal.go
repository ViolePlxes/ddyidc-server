package kkidc

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"ddyidc/internal/upstream/provider/contracts"
)

const (
	pathQuoteRenew = "/api/v1/query_price/renew" // 5.3.2
	pathRenew      = "/api/v1/renew"             // 5.4.2
)

// The vendor has no payable renewal invoice: calling /renew charges the account
// balance immediately and extends the machine. The platform charges the customer
// first and only then asks the provider to pay, so the "invoice" here is a
// synthetic identity that remembers which machine and cycle to renew.
// RenewalInvoicePreparer is deliberately not implemented: an upstream charge must
// never happen before the customer has paid.
//
// The identity reaches billing records and can be shown back to a customer, so it
// uses a neutral prefix and carries the upstream instance id only base64 encoded:
// an invoice number must not advertise the supplier or its id format.
const renewalInvoicePrefix = "rv:"

func renewalInvoiceID(instanceID, cycle string, duration int64) string {
	encoded := base64.RawURLEncoding.EncodeToString([]byte(instanceID))
	return fmt.Sprintf("%s%s:%s:%d", renewalInvoicePrefix, encoded, cycle, duration)
}

func parseRenewalInvoiceID(id string) (instanceID, cycle string, duration int64, err error) {
	value, ok := strings.CutPrefix(strings.TrimSpace(id), renewalInvoicePrefix)
	if !ok {
		return "", "", 0, errors.New("续费账单标识无效")
	}
	// The encoded instance identifier cannot contain ':', so the cycle and the
	// duration are split from the right.
	last := strings.LastIndex(value, ":")
	if last <= 0 {
		return "", "", 0, errors.New("续费账单标识无效")
	}
	durationText := value[last+1:]
	head := value[:last]
	secondLast := strings.LastIndex(head, ":")
	if secondLast <= 0 {
		return "", "", 0, errors.New("续费账单标识无效")
	}
	encoded := head[:secondLast]
	cycle = head[secondLast+1:]
	decoded, decodeErr := base64.RawURLEncoding.DecodeString(encoded)
	if decodeErr != nil || len(decoded) == 0 {
		return "", "", 0, errors.New("续费账单标识无效")
	}
	instanceID = string(decoded)
	parsed, parseErr := strconv.ParseInt(durationText, 10, 64)
	if parseErr != nil || parsed <= 0 || strings.TrimSpace(instanceID) == "" {
		return "", "", 0, errors.New("续费账单标识无效")
	}
	if _, ok := cycleMonths(cycle); !ok {
		return "", "", 0, errors.New("续费账单周期无效")
	}
	return instanceID, cycle, parsed, nil
}

type renewPriceData struct {
	OriginalPrice flexFloat `json:"original_price"`
	PayPrice      flexFloat `json:"pay_price"`
}

// renewalPrice asks the vendor what one cycle costs for this instance. It never
// charges.
func (p *Provider) renewalPrice(ctx context.Context, instanceID string, months int) (original float64, cost float64, err error) {
	if !vendorMonths(months) {
		return 0, 0, errors.New("该商品暂不支持所选续费时长")
	}
	params := map[string]string{"instance_id": instanceID, "months": strconv.Itoa(months)}
	var data renewPriceData
	if err := p.call(ctx, pathQuoteRenew, params, &data); err != nil {
		return 0, 0, err
	}
	return data.OriginalPrice.Float(), data.PayPrice.Float(), nil
}

// RenewalQuotesByID reads the four supported cycles straight from the vendor. The
// customer price is the vendor list price; the agent cost stays internal and a
// cycle whose list price would undercut our cost is not offered.
func (p *Provider) RenewalQuotesByID(instanceID string) ([]contracts.RenewalQuote, error) {
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" {
		return nil, errors.New("实例编号无效")
	}
	ctx, cancel := p.withTimeout()
	defer cancel()
	quotes := make([]contracts.RenewalQuote, 0, len(billingCycles))
	for _, cycle := range billingCycles {
		original, cost, err := p.renewalPrice(ctx, instanceID, cycle.Months)
		if err != nil {
			return nil, err
		}
		if original <= 0 {
			continue
		}
		if cost > 0 && original < cost {
			continue
		}
		text := strconv.FormatFloat(original, 'f', 2, 64)
		quotes = append(quotes, contracts.RenewalQuote{
			Cycle:          cycle.Key,
			Label:          cycle.Label,
			Amount:         text,
			OriginalAmount: text,
			Duration:       int64(cycle.Months),
		})
	}
	if len(quotes) == 0 {
		return nil, errors.New("暂未获取到续费报价，请稍后重试")
	}
	return quotes, nil
}

func (p *Provider) RenewalQuotes(hostID int64) ([]contracts.RenewalQuote, error) {
	if err := identityError(hostID); err != nil {
		return nil, err
	}
	return p.RenewalQuotesByID(strconv.FormatInt(hostID, 10))
}

// CreateRenewalInvoiceByID prices the cycle again and returns the synthetic
// identity. It never charges: the money only moves in PayRenewalInvoice, after
// the platform has collected the customer's payment.
func (p *Provider) CreateRenewalInvoiceByID(instanceID, cycle string, duration int64) (string, string, error) {
	months, ok := cycleMonths(cycle)
	if !ok {
		return "", "", errors.New("该商品暂不支持所选计费周期")
	}
	if duration <= 0 {
		return "", "", errors.New("续费周期数无效")
	}
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" {
		return "", "", errors.New("实例编号无效")
	}
	ctx, cancel := p.withTimeout()
	defer cancel()
	_, cost, err := p.renewalPrice(ctx, instanceID, months)
	if err != nil {
		return "", "", err
	}
	if cost <= 0 {
		return "", "", errors.New("暂未获取到续费价格，请稍后重试")
	}
	return renewalInvoiceID(instanceID, cycle, duration), strconv.FormatFloat(cost, 'f', 2, 64), nil
}

func (p *Provider) CreateRenewalInvoice(hostID int64, cycle string, duration int64) (string, string, error) {
	if err := identityError(hostID); err != nil {
		return "", "", err
	}
	return p.CreateRenewalInvoiceByID(strconv.FormatInt(hostID, 10), cycle, duration)
}

// PayRenewalInvoice performs the single charged renewal call. The platform claims
// the renewal row before calling, so this runs at most once per renewal.
func (p *Provider) PayRenewalInvoice(invoiceID string) error {
	instanceID, cycle, _, err := parseRenewalInvoiceID(invoiceID)
	if err != nil {
		return err
	}
	months, ok := cycleMonths(cycle)
	if !ok {
		return errors.New("该商品暂不支持所选计费周期")
	}
	ctx, cancel := p.withTimeout()
	defer cancel()
	var data struct {
		EndTime string `json:"end_time"`
	}
	return p.call(ctx, pathRenew, map[string]string{
		"instance_id": instanceID,
		"months":      strconv.Itoa(months),
	}, &data)
}
