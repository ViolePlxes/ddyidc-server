package instance

import (
	"context"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	orderstate "ddyidc/internal/order/repository"
	"ddyidc/internal/shared/snowflake"

	"gorm.io/gorm"
)

// An unpaid renewal must not block the instance forever. Tencent Cloud and Alibaba Cloud
// close an unpaid order on a timer; 智简魔方 deletes unpaid renewals after 24h. We cancel the
// order and the renewal instead of deleting anything, so the audit trail survives.
const (
	renewalExpiryTTLDefault = 2 * time.Hour
	renewalExpiryBatch      = 50
	renewalExpiryReason     = "未支付超时自动关闭"
	renewalExpiryEnv        = "DDYIDC_RENEWAL_EXPIRY_TTL"
)

// renewalExpiryTTL reads the operator override once per sweep so a long TTL can be set
// without a release (for example DDYIDC_RENEWAL_EXPIRY_TTL=24h).
func renewalExpiryTTL() time.Duration {
	raw := strings.TrimSpace(os.Getenv(renewalExpiryEnv))
	if raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed > 0 {
			return parsed
		}
	}
	return renewalExpiryTTLDefault
}

// overdueRenewalQuery selects renewals that have been waiting for payment longer than the TTL.
// Both pre-invoice and supplier-invoiced renewals are included: an invoice we never paid is
// exactly the state that used to block the instance.
func overdueRenewalQuery(db *gorm.DB, now time.Time) *gorm.DB {
	return db.Model(&Renewal{}).
		Where("state IN ?", []string{"unpaid", "invoiced_verified"}).
		Where("created_at <= ?", now.Add(-renewalExpiryTTL())).
		Order("created_at ASC, id ASC").
		Limit(renewalExpiryBatch)
}

// expireUnpaidRenewals closes overdue renewals so the instance can be renewed again. It never
// touches a paid or already-terminal renewal and never retries a supplier call.
func (s *Service) expireUnpaidRenewals(ctx context.Context) int {
	if s.db == nil {
		return 0
	}
	var rows []Renewal
	if err := overdueRenewalQuery(s.db.WithContext(ctx), time.Now()).Find(&rows).Error; err != nil {
		logRenewalExpiryFailure("scan", err)
		return 0
	}
	expired := 0
	for _, row := range rows {
		if ctx.Err() != nil {
			break
		}
		if err := s.expireRenewal(ctx, row); err != nil {
			logRenewalExpiryFailure("cancel", err)
			continue
		}
		expired++
	}
	return expired
}

// expireRenewal cancels one overdue renewal inside a transaction: the order first (through the
// shared transition helper so invoice state stays consistent), then the renewal row, then an
// audit entry other operators can find.
func (s *Service) expireRenewal(ctx context.Context, row Renewal) error {
	now := time.Now().UTC()
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var current Renewal
		if err := tx.Where("id=?", row.ID).Take(&current).Error; err != nil {
			return err
		}
		if current.State != "unpaid" && current.State != "invoiced_verified" {
			return nil
		}
		if !current.CreatedAt.Before(now.Add(-renewalExpiryTTL())) {
			return nil
		}
		cancelled, err := orderstate.CancelPendingTx(tx, current.OrderID, current.CustomerID, renewalExpiryReason, now)
		if err != nil {
			return err
		}
		if !cancelled {
			// Paid, refunded or already cancelled meanwhile: leave the renewal alone so a
			// concurrent payment is never overwritten.
			return nil
		}
		update := tx.Model(&Renewal{}).
			Where("id=? AND state IN ?", current.ID, []string{"unpaid", "invoiced_verified"}).
			Updates(map[string]any{"state": "cancelled", "last_error": renewalExpiryReason, "updated_at": now})
		if update.Error != nil {
			return update.Error
		}
		if update.RowsAffected != 1 {
			return nil
		}
		notes := renewalExpiryReason
		if current.InvoiceID != "" {
			notes += "（供应商发票 " + current.InvoiceID + " 需人工核实是否作废）"
		}
		return tx.Table("system.todo_audits").Create(map[string]any{
			"id":          snowflake.GenID(),
			"request_id":  "RENEWAL-EXPIRY:" + strconv.FormatInt(current.ID, 10),
			"kind":        "renewals",
			"source":      "instance",
			"object_id":   current.InstanceID,
			"action":      "auto_cancel_unpaid",
			"admin_id":    0,
			"operator_ip": "",
			"notes":       notes,
			"created_at":  now,
		}).Error
	})
}

func logRenewalExpiryFailure(stage string, err error) {
	if err == nil {
		return
	}
	log.Printf("RENEWAL expiry %s failed: %v", stage, err)
}
