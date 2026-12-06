package api

import (
	"context"
	"crypto/sha256"
	repository "ddyidc/internal/product/repository"
	"ddyidc/internal/upstream/provider/contracts"
	"ddyidc/internal/upstream/service"
	"ddyidc/pkg/cache"
	"ddyidc/pkg/clientip"
	"ddyidc/pkg/db"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"
)

func (h *Handler) orderPage(w http.ResponseWriter, r *http.Request) {
	localID, err := strconv.ParseInt(r.URL.Query().Get("localProductId"), 10, 64)
	if err != nil || localID <= 0 {
		respond(w, nil, fmt.Errorf("商品参数无效"))
		return
	}
	product, err := repository.NewRepository(db.G).FindPublicByID(r.Context(), localID)
	if err != nil || product.SupplierID == "" || product.UpstreamProductID <= 0 {
		respond(w, nil, fmt.Errorf("商品配置暂不可用"))
		return
	}
	page, err := h.Store.GetOrderPage(product.SupplierID, product.UpstreamProductID)
	if err != nil || page == nil {
		respond(w, nil, fmt.Errorf("商品配置暂不可用"))
		return
	}
	respond(w, publicOrderPage(page), nil)
}

// Copy the cached provider response into a customer-facing allowlist.
func publicOrderPage(page *contracts.OrderPage) map[string]any {
	product := page.Product
	return map[string]any{"product": map[string]any{"id": strconv.Itoa(product.ID), "name": product.Name, "description": product.Description, "price": product.Price, "cycle": product.Cycle, "payType": product.PayType, "currencyCode": product.CurrencyCode, "setupFee": product.SetupFee, "stock": product.Stock, "trialEnabled": product.TrialEnabled, "trialPrice": product.TrialPrice}, "dataCenters": page.DataCenters, "images": page.Images, "imageGroups": page.ImageGroups, "customFields": page.CustomFields, "configOptions": page.ConfigOptions, "cycles": page.Cycles, "networkTypes": page.NetworkTypes}
}

const (
	quoteCacheTTL   = 60 * time.Second
	quoteRateWindow = time.Minute
	quoteRateLimit  = 60
)

// Public quotes hit a real supplier, so identical configurations share a short cache and each
// client IP is limited. The cache also flattens supplier latency, which would otherwise let a
// visitor fingerprint which upstream a product belongs to.
var quoteMemory = struct {
	sync.Mutex
	values map[string]quoteMemoryEntry
}{values: map[string]quoteMemoryEntry{}}

type quoteMemoryEntry struct {
	quote   []byte
	expires time.Time
}

func quoteCacheKey(body []byte) string {
	sum := sha256.Sum256(body)
	return "ddyidc:public:quote:" + hex.EncodeToString(sum[:])
}

func quoteCacheGet(ctx context.Context, key string) ([]byte, bool) {
	if cache.RDB != nil {
		raw, err := cache.RDB.Get(ctx, key).Bytes()
		if err == nil && len(raw) > 0 {
			return raw, true
		}
		return nil, false
	}
	quoteMemory.Lock()
	defer quoteMemory.Unlock()
	entry, ok := quoteMemory.values[key]
	if !ok || time.Now().After(entry.expires) {
		delete(quoteMemory.values, key)
		return nil, false
	}
	return entry.quote, true
}

func quoteCachePut(ctx context.Context, key string, value []byte) {
	if len(value) == 0 {
		return
	}
	if cache.RDB != nil {
		_ = cache.RDB.Set(ctx, key, value, quoteCacheTTL).Err()
		return
	}
	quoteMemory.Lock()
	defer quoteMemory.Unlock()
	if len(quoteMemory.values) > 4096 {
		quoteMemory.values = map[string]quoteMemoryEntry{}
	}
	quoteMemory.values[key] = quoteMemoryEntry{quote: value, expires: time.Now().Add(quoteCacheTTL)}
}

var quoteRateMemory = struct {
	sync.Mutex
	buckets map[string]quoteRateBucket
}{buckets: map[string]quoteRateBucket{}}

type quoteRateBucket struct {
	count   int
	resetAt time.Time
}

func quoteRateAllowed(ctx context.Context, ip string) bool {
	if ip == "" {
		return true
	}
	if cache.RDB != nil {
		key := "ddyidc:public:quote:rate:" + ip
		count, err := cache.RDB.Incr(ctx, key).Result()
		if err != nil {
			return true
		}
		if count == 1 {
			_ = cache.RDB.Expire(ctx, key, quoteRateWindow).Err()
		}
		return count <= quoteRateLimit
	}
	quoteRateMemory.Lock()
	defer quoteRateMemory.Unlock()
	now := time.Now()
	bucket := quoteRateMemory.buckets[ip]
	if now.After(bucket.resetAt) {
		bucket = quoteRateBucket{resetAt: now.Add(quoteRateWindow)}
	}
	bucket.count++
	quoteRateMemory.buckets[ip] = bucket
	if len(quoteRateMemory.buckets) > 8192 {
		quoteRateMemory.buckets = map[string]quoteRateBucket{ip: bucket}
	}
	return bucket.count <= quoteRateLimit
}

func (h *Handler) quote(w http.ResponseWriter, r *http.Request) {
	body, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if e != nil {
		respond(w, nil, fmt.Errorf("报价参数无效"))
		return
	}
	key := quoteCacheKey(body)
	if cached, ok := quoteCacheGet(r.Context(), key); ok {
		var hit service.RetailQuote
		if json.Unmarshal(cached, &hit) == nil {
			respond(w, &hit, nil)
			return
		}
	}
	if !quoteRateAllowed(r.Context(), clientip.FromRequest(r)) {
		respond(w, nil, fmt.Errorf("请求过于频繁，请稍后再试"))
		return
	}
	var in service.QuoteInput
	if e := json.Unmarshal(body, &in); e != nil {
		respond(w, nil, fmt.Errorf("报价参数无效"))
		return
	}
	localID, e := strconv.ParseInt(in.LocalProductID, 10, 64)
	if e != nil || localID <= 0 {
		respond(w, nil, fmt.Errorf("商品无效"))
		return
	}
	if _, e = repository.NewRepository(db.G).FindPublicByID(r.Context(), localID); e != nil {
		respond(w, nil, fmt.Errorf("商品不存在或已下架"))
		return
	}
	q, e := h.Store.Quote(r.Context(), in)
	if e != nil {
		respond(w, nil, e)
		return
	}
	if raw, marshalErr := json.Marshal(q); marshalErr == nil {
		quoteCachePut(r.Context(), key, raw)
	}
	respond(w, q, nil)
}
