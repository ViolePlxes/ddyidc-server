package ai

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

// QuotaCounter 是额度计数的可替换实现。约定：
//   - 它是"当期已用"的唯一写入方，账户行 ai_account.quota_used 必须同步落库；
//   - 只按请求完成后的实际 token 累加，不做预留，因此不存在预留泄漏；
//   - Add 返回本期累计值，供超额判断与告警使用。
type QuotaCounter interface {
	Add(ctx context.Context, uid int64, period string, tokens int64) (int64, error)
	Get(ctx context.Context, uid int64, period string) (int64, error)
	Reset(ctx context.Context, uid int64, period string) error
}

const quotaKeyPrefix = "ai:quota:"

// RedisQuotaCounter 用 Redis 做跨实例计数，并把累计值同步进 ai_account。
type RedisQuotaCounter struct {
	client *redis.Client
	db     *gorm.DB
}

func NewRedisQuotaCounter(db *gorm.DB, client *redis.Client) *RedisQuotaCounter {
	return &RedisQuotaCounter{client: client, db: db}
}

func (c *RedisQuotaCounter) Add(ctx context.Context, uid int64, period string, tokens int64) (int64, error) {
	if c == nil || c.client == nil {
		return 0, fmt.Errorf("ai: redis 未初始化")
	}
	key := quotaCacheKey(uid, period)
	total, err := c.client.IncrBy(ctx, key, tokens).Result()
	if err != nil {
		return 0, err
	}
	if total == tokens {
		// 首次写入时设置过期，避免 Redis 键无限增长。
		_ = c.client.Expire(ctx, key, 40*24*time.Hour).Err()
	}
	if c.db != nil {
		if err := c.db.WithContext(ctx).Table(accountTable).Where("uid=?", uid).
			Update("quota_used", gorm.Expr("quota_used + ?", tokens)).Error; err != nil {
			return total, err
		}
	}
	return total, nil
}

func (c *RedisQuotaCounter) Get(ctx context.Context, uid int64, period string) (int64, error) {
	if c == nil || c.client == nil {
		return 0, fmt.Errorf("ai: redis 未初始化")
	}
	value, err := c.client.Get(ctx, quotaCacheKey(uid, period)).Int64()
	if err == redis.Nil {
		return 0, nil
	}
	return value, err
}

func (c *RedisQuotaCounter) Reset(ctx context.Context, uid int64, period string) error {
	if c == nil || c.client == nil {
		return nil
	}
	return c.client.Del(ctx, quotaCacheKey(uid, period)).Err()
}

func quotaCacheKey(uid int64, period string) string {
	return quotaKeyPrefix + itoa64(uid) + ":" + period
}

// DBQuotaCounter 直接用 ai_account.quota_used 计数，单实例部署可用；
// 多实例时并发计数的原子性依赖数据库行更新，仍然是准确的。
type DBQuotaCounter struct{ db *gorm.DB }

func NewDBQuotaCounter(db *gorm.DB) *DBQuotaCounter { return &DBQuotaCounter{db: db} }

func (c *DBQuotaCounter) Add(ctx context.Context, uid int64, period string, tokens int64) (int64, error) {
	if c == nil || c.db == nil {
		return 0, fmt.Errorf("ai: db 未初始化")
	}
	if err := c.db.WithContext(ctx).Table(accountTable).
		Where("uid=? AND period=?", uid, period).
		Update("quota_used", gorm.Expr("quota_used + ?", tokens)).Error; err != nil {
		return 0, err
	}
	return c.Get(ctx, uid, period)
}

func (c *DBQuotaCounter) Get(ctx context.Context, uid int64, period string) (int64, error) {
	if c == nil || c.db == nil {
		return 0, fmt.Errorf("ai: db 未初始化")
	}
	var used int64
	err := c.db.WithContext(ctx).Table(accountTable).Select("quota_used").
		Where("uid=? AND period=?", uid, period).Scan(&used).Error
	return used, err
}

func (c *DBQuotaCounter) Reset(ctx context.Context, uid int64, period string) error { return nil }

// forPeriod 把时间归一为账期字符串（服务器本地时区，与账单口径一致）。
func forPeriod(now time.Time) string { return now.Format("2006-01") }

// nextResetAt 返回下个月 1 日 00:00。
func nextResetAt(now time.Time) time.Time {
	return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(0, 1, 0)
}

// periodStart 把账期 "YYYY-MM" 解析为当月 1 日 00:00（服务器本地时区）。
func periodStart(period string) time.Time {
	start, err := time.ParseInLocation("2006-01", period, time.Local)
	if err != nil {
		return time.Time{}
	}
	return start
}
