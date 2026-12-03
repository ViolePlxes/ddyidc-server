package ai

import (
	"context"
	"fmt"
	"strings"

	balance "ddyidc/internal/billing/balance"
	"gorm.io/gorm"
)

// balanceChanger 只暴露余额引擎的 Change，便于单测注入。
type balanceChanger interface {
	Change(ctx context.Context, r balance.ChangeRequest) (*balance.Transaction, error)
}

// balanceSink 把 AI 月度账单接到平台余额：
//   - type=ai_usage_pay（billing 类型白名单已登记）
//   - channel=ai，refType=ai_bill，refId=账单 ID
//   - requestId 由模块生成且稳定（ai:<uid>:<period>:<type>），重放返回原流水
//
// 余额不足时余额引擎返回 ErrInsufficient，账单保持 failed，
// 账户在月结时转欠费停用；充值后由管理端重扣或下一轮结算自动恢复。
type balanceSink struct{ changer balanceChanger }

func NewBalanceSink(db *gorm.DB) BillingSink { return NewBalanceSinkWith(balance.New(db)) }

func NewBalanceSinkWith(changer balanceChanger) BillingSink { return &balanceSink{changer: changer} }

func (s *balanceSink) Charge(ctx context.Context, req ChargeRequest) (ChargeResult, error) {
	if req.Amount <= 0 {
		// 零元账单不触碰资金链路，直接视为已处理。
		return ChargeResult{Reference: "zero-amount", Charged: true}, nil
	}
	if req.UID <= 0 || req.BillID <= 0 || strings.TrimSpace(req.RequestID) == "" {
		return ChargeResult{}, fmt.Errorf("ai: 扣款参数不完整")
	}
	transaction, err := s.changer.Change(ctx, balance.ChangeRequest{
		CustomerID: req.UID,
		Type:       "ai_usage_pay",
		Amount:     "-" + req.Amount.String(),
		RefType:    "ai_bill",
		RefID:      req.BillID,
		Channel:    "ai",
		RequestID:  req.RequestID,
		Notes:      truncate(req.Notes, 200),
	})
	if err != nil {
		return ChargeResult{}, err
	}
	if transaction == nil {
		return ChargeResult{Charged: true}, nil
	}
	return ChargeResult{Reference: transaction.TxNo, Charged: true}, nil
}
