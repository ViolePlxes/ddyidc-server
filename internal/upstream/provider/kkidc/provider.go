package kkidc

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"ddyidc/internal/upstream/provider/contracts"
)

// Provider is one supplier account. A copy made with WithInstanceContext shares
// the same credentials and pacing and adds the caller's deadline.
type Provider struct {
	Supplier contracts.Supplier

	api             *Client
	instanceContext context.Context
}

func New(s contracts.Supplier) *Provider {
	p := &Provider{Supplier: s}
	if base, err := normalizeBase(s.URL); err == nil {
		client := newClient(strings.TrimSpace(s.Token), s.Secret)
		client.BaseURL = base
		client.MinInterval = callInterval
		p.api = client
	}
	return p
}

// Auth validates the account and both credentials with a read-only call. It is
// the connection test shown in the supplier page. The vendor publishes no balance
// endpoint, so the catalogue is the only honest probe.
func (p *Provider) Auth() error {
	ctx, cancel := p.withTimeout()
	defer cancel()
	_, err := p.lines(ctx)
	return err
}

// GetBalance is deliberately absent: the vendor documents no balance endpoint, so
// this adapter does not implement BalanceProvider. The supplier page reports
// "上游不支持余额查询" instead of a number that was never read.

// The Provider-level host operations below are retained for contract
// compatibility. The platform performs every customer-visible action through
// ExecuteInstanceAction and every renewal through RenewalProvider, so these stay
// thin wrappers over the same vendor calls.

func (p *Provider) SuspendHost(hostID int64, _ string) error {
	if err := identityError(hostID); err != nil {
		return err
	}
	ctx, cancel := p.withTimeout()
	defer cancel()
	// The vendor has no "suspended" state; a suspended service is a stopped one.
	return p.control(ctx, strconv.FormatInt(hostID, 10), 2)
}

func (p *Provider) UnsuspendHost(hostID int64) error {
	if err := identityError(hostID); err != nil {
		return err
	}
	ctx, cancel := p.withTimeout()
	defer cancel()
	return p.control(ctx, strconv.FormatInt(hostID, 10), 1)
}

// TerminateHost releases capacity upstream. The endpoint exists only in the
// vendor's own plugin and is undocumented, so it stays closed until
// destroyVerified is set after a live verification: a wrong call would cancel a
// machine the customer already paid for.
func (p *Provider) TerminateHost(hostID int64) error {
	if err := identityError(hostID); err != nil {
		return err
	}
	ctx, cancel := p.withTimeout()
	defer cancel()
	_, err := p.terminate(ctx, strconv.FormatInt(hostID, 10))
	return err
}

func (p *Provider) RebootHost(hostID int64) error {
	if err := identityError(hostID); err != nil {
		return err
	}
	ctx, cancel := p.withTimeout()
	defer cancel()
	return p.control(ctx, strconv.FormatInt(hostID, 10), 3)
}

func (p *Provider) ReinstallHost(hostID int64, imageID string) error {
	if err := identityError(hostID); err != nil {
		return err
	}
	_, err := p.ExecuteInstanceAction(hostID, contracts.InstanceActionInput{Action: "reinstall", ImageID: imageID})
	return err
}

// RenewHost is kept for contract compatibility. The platform renews through
// CreateRenewalInvoice/PayRenewalInvoice so an upstream charge never happens
// before the customer has paid.
func (p *Provider) RenewHost(hostID int64, cycle string) (*contracts.RenewResult, error) {
	if err := identityError(hostID); err != nil {
		return nil, err
	}
	months, ok := cycleMonths(cycle)
	if !ok {
		return nil, errors.New("该商品暂不支持所选计费周期")
	}
	ctx, cancel := p.withTimeout()
	defer cancel()
	var data struct {
		EndTime string `json:"end_time"`
	}
	if err := p.call(ctx, pathRenew, map[string]string{
		"instance_id": strconv.FormatInt(hostID, 10),
		"months":      strconv.Itoa(months),
	}, &data); err != nil {
		return nil, err
	}
	return &contracts.RenewResult{Status: "active", DueTime: strings.TrimSpace(data.EndTime)}, nil
}

// UpgradeHost belongs to the second phase: the vendor sells CPU/memory, bandwidth,
// protection and disk upgrades as separate charged endpoints, and the customer
// flow for them is not part of this module's first release.
func (p *Provider) UpgradeHost(int64, contracts.UpgradeConfig) (*contracts.UpgradeResult, error) {
	return nil, errors.New("实例升级暂未开放")
}

// The vendor publishes no signed callback: the module polls instead of accepting
// unverifiable payloads.
func (p *Provider) VerifyWebhook(string, []byte) bool { return false }

func (p *Provider) ParseWebhook([]byte) (*contracts.WebhookEvent, error) {
	return nil, errors.New("该服务不提供签名回调，实例状态由平台轮询同步")
}
