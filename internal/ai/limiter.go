package ai

import (
	"context"
	"sync"
	"time"
)

// upstreamLimiter 是进程内的上游调用闸门：令牌桶限速 + 连续失败熔断。
// 单账号限频 300 次 / 5 分钟，配置按 1/s 留余量；多实例部署时由分布式锁外的
// 保守配置承担，宁慢不撞限。
type upstreamLimiter struct {
	mu           sync.Mutex
	interval     time.Duration
	next         time.Time
	consecutive  int
	openUntil    time.Time
	now          func() time.Time
	breakerLimit int
	breakerFor   time.Duration
}

func newUpstreamLimiter(qps int, now func() time.Time) *upstreamLimiter {
	if now == nil {
		now = time.Now
	}
	if qps <= 0 {
		qps = 1
	}
	return &upstreamLimiter{interval: time.Second / time.Duration(qps), now: now, breakerLimit: 5, breakerFor: 60 * time.Second}
}

func (l *upstreamLimiter) open() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.now().Before(l.openUntil)
}

// wait 阻塞到允许发下一次请求；ctx 取消立即返回。
func (l *upstreamLimiter) wait(ctx context.Context) error {
	l.mu.Lock()
	if now := l.now(); now.Before(l.openUntil) {
		remaining := l.openUntil.Sub(now)
		l.mu.Unlock()
		return wrapError(503, ErrUpstreamFailed, "上游服务暂时不可用，请稍后重试", &breakerOpenError{remaining})
	}
	slot := l.next
	if slot.Before(l.now()) {
		slot = l.now()
	}
	l.next = slot.Add(l.interval)
	l.mu.Unlock()
	delay := slot.Sub(l.now())
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return wrapError(499, ErrUpstreamTimeout, "请求已取消", ctx.Err())
	case <-timer.C:
		return nil
	}
}

type breakerOpenError struct{ remaining time.Duration }

func (e *breakerOpenError) Error() string { return "upstream circuit open for " + e.remaining.String() }

// observe 记录调用结果；连续 5 次失败熔断 60 秒。
func (l *upstreamLimiter) observe(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err == nil {
		l.consecutive = 0
		return
	}
	l.consecutive++
	if l.consecutive >= l.breakerLimit {
		l.openUntil = l.now().Add(l.breakerFor)
		l.consecutive = 0
	}
}
