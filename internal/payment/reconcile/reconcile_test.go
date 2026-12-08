package reconcile

import (
	"errors"
	"testing"
)

func TestCompareReportsEveryDifferenceClass(t *testing.T) {
	local := []Line{
		{OutTradeNo: "L-1", ChannelTradeNo: "C-1", AmountCents: 4000, Status: "paid"}, // matches
		{OutTradeNo: "L-2", AmountCents: 4000, Status: "paid"},                        // channel only missing
		{OutTradeNo: "L-3", ChannelTradeNo: "C-3", AmountCents: 4000, Status: "paid"}, // amount differs
		{OutTradeNo: "L-4", ChannelTradeNo: "C-4", AmountCents: 4000, Status: "paid"}, // status differs
	}
	channel := []Line{
		{OutTradeNo: "L-1", ChannelTradeNo: "C-1", AmountCents: 4000, Status: "paid"},
		{OutTradeNo: "L-3", ChannelTradeNo: "C-3", AmountCents: 4001, Status: "paid"},
		{OutTradeNo: "L-4", ChannelTradeNo: "C-4", AmountCents: 4000, Status: "refunded"},
		{OutTradeNo: "C-ONLY", ChannelTradeNo: "C-9", AmountCents: 9000, Status: "paid"},
	}

	exceptions, err := Compare(local, channel)
	if err != nil {
		t.Fatal(err)
	}
	byKind := map[Kind]Exception{}
	for _, exception := range exceptions {
		byKind[exception.Kind] = exception
	}
	if len(exceptions) != 4 {
		t.Fatalf("exceptions = %+v, want four differences", exceptions)
	}
	if byKind[KindLocalOnly].OutTradeNo != "L-2" {
		t.Fatalf("local_only = %+v", byKind[KindLocalOnly])
	}
	if byKind[KindChannelOnly].OutTradeNo != "C-ONLY" || byKind[KindChannelOnly].ChannelAmount != 9000 {
		t.Fatalf("channel_only = %+v", byKind[KindChannelOnly])
	}
	if byKind[KindAmountMismatch].LocalAmount != 4000 || byKind[KindAmountMismatch].ChannelAmount != 4001 {
		t.Fatalf("amount_mismatch = %+v", byKind[KindAmountMismatch])
	}
	if byKind[KindStatusMismatch].LocalStatus != "paid" || byKind[KindStatusMismatch].ChannelStatus != "refunded" {
		t.Fatalf("status_mismatch = %+v", byKind[KindStatusMismatch])
	}
}

func TestCompareAcceptsBalancedBooks(t *testing.T) {
	line := Line{OutTradeNo: "L-1", ChannelTradeNo: "C-1", AmountCents: 4000, Status: "paid"}
	exceptions, err := Compare([]Line{line}, []Line{line})
	if err != nil {
		t.Fatal(err)
	}
	if len(exceptions) != 0 {
		t.Fatalf("exceptions = %+v, want none", exceptions)
	}
	if exceptions, err := Compare(nil, nil); err != nil || len(exceptions) != 0 {
		t.Fatalf("empty comparison = %+v err=%v", exceptions, err)
	}
}

func TestCompareRejectsLinesWithoutTradeNumber(t *testing.T) {
	if _, err := Compare([]Line{{AmountCents: 1}}, nil); !errors.Is(err, ErrInvalidLine) {
		t.Fatalf("missing local trade number error = %v", err)
	}
	if _, err := Compare(nil, []Line{{AmountCents: 1}}); !errors.Is(err, ErrInvalidLine) {
		t.Fatalf("missing channel trade number error = %v", err)
	}
}
