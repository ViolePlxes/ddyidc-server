package refundworkflow

import (
	balance "ddyidc/internal/billing/balance"
	"encoding/json"
	"errors"
	"time"
)

var ErrInput = errors.New("退款参数不完整或无效")
var ErrConflict = errors.New("退款对象、计费依据或业务状态已变化，请刷新后核查")
var ErrEntitlement = errors.New("待开通、开通中或异常状态的服务不能完成退款；已删除的实例可以照常退款")
var ErrRefundCeiling = errors.New("该订单可退金额已用尽：本笔与同订单其他退款相加会超过实付金额，请核对后重新提交")
var ErrCalculation = errors.New("计费周期或费用明细不完整，请先核查原始账单，不能估算退款")
var ErrPolicy = errors.New("退款只允许后台审核后退入账户余额，不允许自动退款或登记外部退款完成")

// periodEvidenceError is a more specific ErrCalculation: callers that only know
// ErrCalculation keep refusing, while the review screen can name the cause.
type periodEvidenceError struct{ message string }

func (e periodEvidenceError) Error() string        { return e.message }
func (e periodEvidenceError) Is(target error) bool { return target == ErrCalculation }

// ErrRenewalUnverified: a paid renewal of this machine has not been verified as
// delivered, so the service period cannot be split between orders yet.
var ErrRenewalUnverified error = periodEvidenceError{"该机器有已付款但尚未核实交付结果的续费，请先核对续费结果后再处理退款，不能估算退款"}

// ErrPeriodMismatch: a period is longer than the billing cycle it was paid for,
// which means part of it was paid by another, unaccounted order. Capping it at
// the cycle length would silently refund nothing for the extra time.
var ErrPeriodMismatch error = periodEvidenceError{"服务起止时间超出所付计费周期，可能包含未核实的续费，请核对续费结果后重新申请，不能估算退款"}

type Period struct {
	BillingDays      int64         `json:"billingDays,omitempty"`
	BillingCycle     string        `json:"billingCycle,omitempty"`
	InstanceID       int64         `json:"instanceId,string"`
	OwnershipVersion int64         `json:"ownershipVersion"`
	RenewalID        int64         `json:"renewalId,string,omitempty"`
	EntitlementStart *time.Time    `json:"entitlementStartAt,omitempty"`
	EntitlementEnd   *time.Time    `json:"entitlementEndAt,omitempty"`
	Paid             balance.Money `json:"paidAmount"`
	Start            *time.Time    `json:"startAt,omitempty"`
	End              *time.Time    `json:"endAt,omitempty"`
	Unstarted        bool          `json:"unstarted"`
}
type Snapshot struct {
	Paid            balance.Money `json:"paidAmount"`
	BalancePaid     balance.Money `json:"balancePaid"`
	MinimumSetup    balance.Money `json:"minimumSetupAmount"`
	MinimumHandling balance.Money `json:"minimumHandlingAmount"`
	Periods         []Period      `json:"periods"`
	Warnings        []string      `json:"warnings"`
}
type Request struct {
	ApplicationID int64           `gorm:"primaryKey" json:"applicationId,string"`
	Source        string          `json:"source"`
	ObjectID      int64           `json:"objectId,string"`
	CustomerID    int64           `json:"customerId,string"`
	RequestID     string          `json:"-"`
	Snapshot      json.RawMessage `gorm:"type:json" json:"snapshot"`
	CreatedAt     time.Time       `json:"createdAt"`
}

func (Request) TableName() string { return "payment.todo_refund_requests" }

// Every field is required: the reviewing administrator confirms zero explicitly
// when the original bill has no such charge. Gift credit is never refundable.
type Fees struct {
	Setup        string `json:"setup"`
	Installation string `json:"installation"`
	Handling     string `json:"handling"`
	Gift         string `json:"gift"`
	Traffic      string `json:"traffic"`
	ValueAdded   string `json:"valueAdded"`
	Evidence     string `json:"evidence"`
}
type Calculation struct {
	Policy    string        `json:"policy"`
	AppliedAt time.Time     `json:"appliedAt"`
	Paid      balance.Money `json:"paidAmount"`
	Fees      Fees          `json:"fees"`
	Periods   []PeriodQuote `json:"periods"`
	Unused    balance.Money `json:"unusedServiceAmount"`
	Refund    balance.Money `json:"refundAmount"`
}
type PeriodQuote struct {
	Period
	TotalDays               int64         `json:"totalDays"`
	UsedDays                int64         `json:"usedDays"`
	RemainingDays           int64         `json:"remainingDays"`
	PartialDayDeductionDays int64         `json:"partialDayDeductionDays"`
	Service                 balance.Money `json:"serviceAmount"`
	Refund                  balance.Money `json:"unusedServiceAmount"`
}
