package api

import (
	"bytes"
	"context"
	"testing"
	"time"
)

func TestQuoteCacheRoundTripAndIsolation(t *testing.T) {
	ctx := context.Background()
	key := quoteCacheKey([]byte(`{"localProductId":"1","cycle":"monthly"}`))
	other := quoteCacheKey([]byte(`{"localProductId":"2","cycle":"monthly"}`))

	quoteCachePut(ctx, key, []byte(`{"total":"10.00"}`))

	got, ok := quoteCacheGet(ctx, key)
	if !ok || string(got) != `{"total":"10.00"}` {
		t.Fatalf("cache miss or wrong payload: %q %v", got, ok)
	}
	if _, ok := quoteCacheGet(ctx, other); ok {
		t.Fatal("a different configuration must not share the cached quote")
	}
}

func TestQuoteCacheExpires(t *testing.T) {
	ctx := context.Background()
	key := quoteCacheKey([]byte(`{"localProductId":"9","cycle":"monthly"}`))
	quoteCachePut(ctx, key, []byte(`{"total":"1.00"}`))

	quoteMemory.Lock()
	entry := quoteMemory.values[key]
	entry.expires = time.Now().Add(-time.Second)
	quoteMemory.values[key] = entry
	quoteMemory.Unlock()

	if _, ok := quoteCacheGet(ctx, key); ok {
		t.Fatal("an expired quote must not be served")
	}
}

func TestQuoteRateLimitBlocksBursts(t *testing.T) {
	ip := "203.0.113.77"
	ctx := context.Background()
	quoteRateMemory.Lock()
	delete(quoteRateMemory.buckets, ip)
	quoteRateMemory.Unlock()

	for attempt := 1; attempt <= quoteRateLimit; attempt++ {
		if !quoteRateAllowed(ctx, ip) {
			t.Fatalf("attempt %d was rejected before the limit", attempt)
		}
	}
	if quoteRateAllowed(ctx, ip) {
		t.Fatal("the request over the limit must be rejected")
	}
	if !quoteRateAllowed(ctx, "203.0.113.78") {
		t.Fatal("another client must keep its own budget")
	}
}

func TestQuoteCacheKeyIgnoresNothing(t *testing.T) {
	first := quoteCacheKey([]byte(`{"a":1}`))
	second := quoteCacheKey([]byte(`{"a":2}`))
	if bytes.Equal([]byte(first), []byte(second)) {
		t.Fatal("different bodies must hash differently")
	}
}
