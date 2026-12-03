package ai

import (
	"context"
	"errors"
	"testing"

	balance "ddyidc/internal/billing/balance"
)

type fakeChanger struct {
	requests []balance.ChangeRequest
	result   *balance.Transaction
	err      error
}

func (f *fakeChanger) Change(_ context.Context, r balance.ChangeRequest) (*balance.Transaction, error) {
	f.requests = append(f.requests, r)
	return f.result, f.err
}

func TestBalanceSinkMapsChargeRequest(t *testing.T) {
	changer := &fakeChanger{result: &balance.Transaction{TxNo: "tx_20261203"}}
	sink := NewBalanceSinkWith(changer)
	result, err := sink.Charge(context.Background(), ChargeRequest{
		UID: 2001, BillID: 99, Period: "2026-12", BillType: BillTypeOver,
		Amount: Yuan(150), RequestID: "ai:2001:2026-12:overage", Notes: "AI 超额用量",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Charged || result.Reference != "tx_20261203" {
		t.Fatalf("result: %+v", result)
	}
	if len(changer.requests) != 1 {
		t.Fatalf("requests: %d", len(changer.requests))
	}
	req := changer.requests[0]
	if req.CustomerID != 2001 || req.Type != "ai_usage_pay" || req.Amount != "-1.50" {
		t.Fatalf("customer/type/amount: %+v", req)
	}
	if req.RefType != "ai_bill" || req.RefID != 99 || req.Channel != "ai" {
		t.Fatalf("ref: %+v", req)
	}
	if req.RequestID != "ai:2001:2026-12:overage" {
		t.Fatalf("request id: %s", req.RequestID)
	}
}

func TestBalanceSinkZeroAmountSkipsEngine(t *testing.T) {
	changer := &fakeChanger{result: &balance.Transaction{TxNo: "unused"}}
	sink := NewBalanceSinkWith(changer)
	result, err := sink.Charge(context.Background(), ChargeRequest{UID: 2001, BillID: 1, Amount: 0, RequestID: "x"})
	if err != nil || !result.Charged {
		t.Fatalf("zero amount: %+v %v", result, err)
	}
	if len(changer.requests) != 0 {
		t.Fatal("zero amount must not touch the balance engine")
	}
}

func TestBalanceSinkPropagatesEngineError(t *testing.T) {
	changer := &fakeChanger{err: balance.ErrInsufficient}
	sink := NewBalanceSinkWith(changer)
	if _, err := sink.Charge(context.Background(), ChargeRequest{
		UID: 2001, BillID: 7, Amount: Yuan(100), RequestID: "ai:2001:2026-12:plan",
	}); !errors.Is(err, balance.ErrInsufficient) {
		t.Fatalf("error must surface for arrears handling: %v", err)
	}
}

func TestBalanceSinkRejectsIncompleteRequest(t *testing.T) {
	sink := NewBalanceSinkWith(&fakeChanger{})
	for _, req := range []ChargeRequest{
		{UID: 0, BillID: 1, Amount: Yuan(1), RequestID: "x"},
		{UID: 1, BillID: 0, Amount: Yuan(1), RequestID: "x"},
		{UID: 1, BillID: 1, Amount: Yuan(1), RequestID: " "},
	} {
		if _, err := sink.Charge(context.Background(), req); err == nil {
			t.Fatalf("incomplete request accepted: %+v", req)
		}
	}
}
