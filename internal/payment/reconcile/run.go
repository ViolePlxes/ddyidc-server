package reconcile

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

// ErrInvalidRun reports a run without the identifiers a stored exception is keyed by.
var ErrInvalidRun = errors.New("对账批次参数无效")

// Result is what one reconciliation run changed.
type Result struct {
	RunID      string      `json:"runId"`
	Channel    string      `json:"channel"`
	Compared   int         `json:"compared"`
	Exceptions []Exception `json:"exceptions"`
	Stored     int         `json:"stored"`
	Open       int64       `json:"open"`
}

// LocalLines loads the payments we recorded for one channel, keyed by the trade number the
// channel echoes back. Only settled states take part: pending rows are not the channel's business
// yet and closed rows are expected to be absent from a statement.
func LocalLines(ctx context.Context, db *gorm.DB, channel string) ([]Line, error) {
	if db == nil || channel == "" {
		return nil, ErrInvalidRun
	}
	type row struct {
		OutTradeNo     string
		ChannelTradeNo string
		Amount         int64
		Status         string
	}
	var rows []row
	err := db.WithContext(ctx).Raw(
		"SELECT COALESCE(NULLIF(out_trade_no,''),payment_no) out_trade_no,"+
			"COALESCE(channel_trade_no,'') channel_trade_no,"+
			"COALESCE(NULLIF(amount_fen,0),amount) amount,status "+
			"FROM payment.payments WHERE channel=? AND status IN ('paid','refunded')",
		channel,
	).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]Line, 0, len(rows))
	for _, item := range rows {
		out = append(out, Line{
			OutTradeNo:     item.OutTradeNo,
			ChannelTradeNo: item.ChannelTradeNo,
			AmountCents:    item.Amount,
			Status:         item.Status,
		})
	}
	return out, nil
}

// Run compares one channel statement against the recorded payments and stores every difference.
// The caller supplies the statement lines, so an imported file, a downloaded statement and a test
// fixture all take the same path.
func Run(ctx context.Context, db *gorm.DB, channel, runID string, statement []Line, at time.Time) (Result, error) {
	result := Result{RunID: runID, Channel: channel}
	if db == nil || channel == "" || runID == "" {
		return result, ErrInvalidRun
	}
	local, err := LocalLines(ctx, db, channel)
	if err != nil {
		return result, err
	}
	exceptions, err := Compare(local, statement)
	if err != nil {
		return result, err
	}
	result.Compared = len(local) + len(statement)
	result.Exceptions = exceptions
	stored := 0
	if len(exceptions) > 0 {
		committed := false
		tx := db.WithContext(ctx).Begin()
		if tx.Error != nil {
			return result, tx.Error
		}
		defer func() {
			if !committed {
				tx.Rollback()
			}
		}()
		stored, err = Persist(ctx, tx, runID, channel, exceptions, at)
		if err != nil {
			return result, err
		}
		if err := tx.Commit().Error; err != nil {
			return result, err
		}
		committed = true
	}
	result.Stored = stored
	open, err := Open(ctx, db, runID)
	if err != nil {
		return result, err
	}
	result.Open = open
	return result, nil
}

// Resolve closes one exception. The operator id and note keep the decision auditable.
func Resolve(ctx context.Context, db *gorm.DB, id, adminID int64, note string, at time.Time) (bool, error) {
	if db == nil || id <= 0 || adminID <= 0 || note == "" {
		return false, ErrInvalidRun
	}
	at = at.UTC().Truncate(time.Millisecond)
	res := db.WithContext(ctx).Exec(
		"UPDATE payment.reconcile_exceptions SET status='resolved',resolved_by=?,resolved_at=?,note=?,updated_at=? WHERE id=? AND status='open'",
		adminID, at, note, at, id,
	)
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected == 1, nil
}
