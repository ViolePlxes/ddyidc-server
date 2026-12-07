package reconcile

import (
	"context"
	"log"
	"time"

	"gorm.io/gorm"
)

// Local consistency kinds. They use the same pool as the channel comparison so an operator reads
// one queue, but the vocabulary stays short enough for the stored kind column.
const (
	KindPaymentWithoutOrder Kind = "payment_without_order"
	KindOrderWithoutPayment Kind = "order_without_payment"
	KindOrderWithoutBill    Kind = "order_without_bill"
)

// localChannel marks exceptions found by the platform itself rather than by a channel statement.
const localChannel = "local"

// consistencyWindow limits the sweep to recent business: older rows are historical and must not
// flood the pool on the first run.
const consistencyWindow = 30 * 24 * time.Hour

// consistencyQueries return the three self-checks. They read only settled state, so a payment
// still pending at the channel is never reported either way.
func consistencyQueries() []struct {
	kind  Kind
	query string
} {
	return []struct {
		kind  Kind
		query string
	}{
		{
			kind: KindPaymentWithoutOrder,
			query: "SELECT COALESCE(NULLIF(p.out_trade_no,''),p.payment_no) out_trade_no," +
				"COALESCE(p.channel_trade_no,'') channel_trade_no,p.amount_fen local_amount,0 channel_amount," +
				"p.status local_status,'' channel_status FROM payment.payments p " +
				"WHERE p.channel IN ('wechat','alipay') AND p.status='paid' AND p.biz_type='order'" +
				" AND p.created_at>=? AND NOT EXISTS(SELECT 1 FROM `order`.orders o WHERE o.id=p.biz_id AND o.status IN (2,5,6))",
		},
		{
			kind: KindOrderWithoutPayment,
			query: "SELECT o.order_no out_trade_no,'' channel_trade_no,o.pay_amount local_amount,0 channel_amount," +
				"'paid' local_status,'' channel_status FROM `order`.orders o " +
				"WHERE o.status IN (2,5,6) AND o.pay_type<>3 AND o.paid_at>=?" +
				" AND NOT EXISTS(SELECT 1 FROM payment.payments p WHERE p.biz_type='order' AND p.biz_id=o.id" +
				" AND p.channel IN ('wechat','alipay') AND p.status IN ('paid','refunded'))",
		},
		{
			kind: KindOrderWithoutBill,
			query: "SELECT o.order_no out_trade_no,'' channel_trade_no,o.pay_amount local_amount,0 channel_amount," +
				"'paid' local_status,'' channel_status FROM `order`.orders o " +
				"WHERE o.status IN (2,5,6) AND o.paid_at>=?" +
				" AND NOT EXISTS(SELECT 1 FROM billing.bill_items b WHERE b.order_id=o.id)",
		},
	}
}

// RunLocalConsistency compares the platform against itself: a settled channel payment must have a
// paid order, a paid order must have its channel payment, and every paid order must have bill
// lines. It is the daily job that keeps working when no channel statement is available.
func RunLocalConsistency(ctx context.Context, db *gorm.DB, runID string, at time.Time) (Result, error) {
	result := Result{RunID: runID, Channel: localChannel}
	if db == nil || runID == "" {
		return result, ErrInvalidRun
	}
	since := at.UTC().Add(-consistencyWindow)
	exceptions := make([]Exception, 0)
	for _, check := range consistencyQueries() {
		var rows []struct {
			OutTradeNo     string
			ChannelTradeNo string
			LocalAmount    int64
			ChannelAmount  int64
			LocalStatus    string
			ChannelStatus  string
		}
		if err := db.WithContext(ctx).Raw(check.query, since).Scan(&rows).Error; err != nil {
			return result, err
		}
		for _, row := range rows {
			exceptions = append(exceptions, Exception{
				Kind:           check.kind,
				OutTradeNo:     row.OutTradeNo,
				ChannelTradeNo: row.ChannelTradeNo,
				LocalAmount:    row.LocalAmount,
				ChannelAmount:  row.ChannelAmount,
				LocalStatus:    row.LocalStatus,
				ChannelStatus:  row.ChannelStatus,
			})
		}
	}
	result.Compared = len(exceptions)
	if len(exceptions) > 0 {
		tx := db.WithContext(ctx).Begin()
		if tx.Error != nil {
			return result, tx.Error
		}
		stored, err := Persist(ctx, tx, runID, localChannel, exceptions, at)
		if err != nil {
			tx.Rollback()
			return result, err
		}
		if err := tx.Commit().Error; err != nil {
			return result, err
		}
		result.Stored = stored
	}
	open, err := Open(ctx, db, runID)
	if err != nil {
		return result, err
	}
	result.Open = open
	return result, nil
}

// StartDailyConsistency runs the self-check once per day. A finished run for the day is skipped,
// so a restart never duplicates the pool.
func StartDailyConsistency(ctx context.Context, db *gorm.DB) {
	if db == nil {
		return
	}
	ticker := time.NewTicker(6 * time.Hour)
	defer ticker.Stop()
	run := func() {
		at := time.Now().UTC()
		runID := "local-" + at.Format("20060102")
		var existing int64
		if err := db.WithContext(ctx).Raw("SELECT COUNT(*) FROM payment.reconcile_exceptions WHERE run_id=?", runID).Scan(&existing).Error; err != nil {
			log.Printf("RECONCILE consistency probe failed: %v", err)
			return
		}
		if existing > 0 {
			return
		}
		result, err := RunLocalConsistency(ctx, db, runID, at)
		if err != nil {
			log.Printf("RECONCILE consistency run failed: %v", err)
			return
		}
		if result.Stored > 0 {
			log.Printf("RECONCILE consistency run %s stored %d difference(s)", runID, result.Stored)
		}
	}
	// First sweep shortly after boot, then six-hourly; the run id keeps one pool per day.
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Minute):
		run()
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}
