package wangsu

import (
	"strconv"
	"strings"
	"sync"
	"time"
)

// versionCache 缓存「项目 + 版本」的配置详情。
//
// 任务书 6.4：syncDomainFromCloud 会逐个模块回读，同一个域名开通最多要 18 次配置读取，
// 加上建项目/部署/证书，单域名约 25 次调用；限频 300/5min 全账号共享，
// 不缓存就直接把限频打满。provider 不持有 Redis，所以用进程内 TTL 缓存，
// 写操作后按项目整体失效，保证读到的永远是刚写进去的配置。
type versionCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	now     func() time.Time
	entries map[string]versionCacheEntry
}

type versionCacheEntry struct {
	detail  versionDetail
	expires time.Time
}

func newVersionCache(ttl time.Duration, now func() time.Time) *versionCache {
	if now == nil {
		now = time.Now
	}
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	return &versionCache{ttl: ttl, now: now, entries: make(map[string]versionCacheEntry)}
}

func cacheKey(propertyID string, version int) string {
	return propertyID + "#" + strconv.Itoa(version)
}

func (c *versionCache) get(propertyID string, version int) (versionDetail, bool) {
	if c == nil {
		return versionDetail{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	key := cacheKey(propertyID, version)
	entry, ok := c.entries[key]
	if !ok {
		return versionDetail{}, false
	}
	if !c.now().Before(entry.expires) {
		delete(c.entries, key)
		return versionDetail{}, false
	}
	return entry.detail, true
}

func (c *versionCache) put(propertyID string, version int, detail versionDetail) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[cacheKey(propertyID, version)] = versionCacheEntry{detail: detail, expires: c.now().Add(c.ttl)}
}

// drop 按项目清理：任何写操作（建/改版本、部署、证书、删除、停用）后都必须调用，
// 否则下一次回读会拿到旧版本配置，把"已生效"误判成"未生效"。
func (c *versionCache) drop(propertyID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	prefix := propertyID + "#"
	for key := range c.entries {
		if strings.HasPrefix(key, prefix) {
			delete(c.entries, key)
		}
	}
}
