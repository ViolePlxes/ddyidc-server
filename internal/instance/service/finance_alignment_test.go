package instance

import (
	"context"
	"errors"
	"strings"
	"testing"

	dom "ddyidc/internal/instance/domain"
)

// The refusal must name the real blocking record while still matching the sentinel,
// because callers branch on ErrTradingLocked and customers read the message.
func TestTradingLockCarriesSpecificReason(t *testing.T) {
	renewal := tradingLock("该实例有一笔续费正在核对，暂不能执行该操作，请联系客服")
	if !errors.Is(renewal, ErrTradingLocked) {
		t.Fatal("sentinel lost: callers would stop recognising the lock")
	}
	if !strings.Contains(renewal.Error(), "续费") {
		t.Fatalf("reason lost: %q", renewal.Error())
	}
	if strings.Contains(renewal.Error(), "挂牌") {
		t.Fatalf("renewal block reported as a listing: %q", renewal.Error())
	}
	for _, message := range []string{
		"该实例正在交易市场挂牌，需先下架后再操作",
		"该实例正在转让处理中，暂不能执行该操作",
	} {
		if err := tradingLock(message); !errors.Is(err, ErrTradingLocked) || err.Error() != message {
			t.Fatalf("lock copy not preserved: %v", err)
		}
	}
}

// Without a resolved supplier the finance bypass stays off, so an unknown or failing
// lookup keeps the platform locks for every other integration.
func TestFinanceAlignedHostFailsClosed(t *testing.T) {
	service := &Service{}
	if service.financeAlignedHost(context.Background(), &dom.Host{}) {
		t.Fatal("finance bypass must stay off when the supplier cannot be resolved")
	}
	id := int64(0)
	if service.financeAlignedHost(context.Background(), &dom.Host{UpstreamProviderID: &id}) {
		t.Fatal("finance bypass must stay off for a zero supplier id")
	}
}
