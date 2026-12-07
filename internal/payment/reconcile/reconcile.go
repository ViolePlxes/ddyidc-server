// Package reconcile compares the payment rows we recorded against a channel statement and stores
// every difference in payment.reconcile_exceptions. Comparison is pure: the caller supplies both
// sides, so the same code serves an imported file, a downloaded statement or a test fixture.
package reconcile

import (
	"context"
	"errors"
	"sort"
	"time"

	"ddyidc/internal/shared/snowflake"

	"gorm.io/gorm"
)

// Kind is the class of difference found for one trade.
type Kind string

const (
	KindLocalOnly      Kind = "local_only"
	KindChannelOnly    Kind = "channel_only"
	KindAmountMismatch Kind = "amount_mismatch"
	KindStatusMismatch Kind = "status_mismatch"
)

// ErrInvalidLine reports a line without the trade number both sides are keyed by.
var ErrInvalidLine = errors.New("对账行缺少交易号")

// Line is one side of the comparison. AmountCents is signed cents and Status is the side's own
// vocabulary ("paid", "refunded", "closed" locally; the channel's status text as received).
type Line struct {
	OutTradeNo     string
	ChannelTradeNo string
	AmountCents    int64
	Status         string
}

// Exception is one stored difference.
type Exception struct {
	Kind           Kind
	OutTradeNo     string
	ChannelTradeNo string
	LocalAmount    int64
	ChannelAmount  int64
	LocalStatus    string
	ChannelStatus  string
}

// Compare reports every difference between the local rows and the channel statement. Both sides
// are keyed by the platform trade number, which is what the channel echoes back on payment.
func Compare(local, channel []Line) ([]Exception, error) {
	if len(local) == 0 && len(channel) == 0 {
		return nil, nil
	}
	index := func(lines []Line) (map[string]Line, error) {
		out := make(map[string]Line, len(lines))
		for _, line := range lines {
			if line.OutTradeNo == "" {
				return nil, ErrInvalidLine
			}
			out[line.OutTradeNo] = line
		}
		return out, nil
	}
	localIndex, err := index(local)
	if err != nil {
		return nil, err
	}
	channelIndex, err := index(channel)
	if err != nil {
		return nil, err
	}

	keys := make([]string, 0, len(localIndex)+len(channelIndex))
	for key := range localIndex {
		keys = append(keys, key)
	}
	for key := range channelIndex {
		if _, seen := localIndex[key]; !seen {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)

	out := make([]Exception, 0)
	for _, key := range keys {
		localLine, onLocal := localIndex[key]
		channelLine, onChannel := channelIndex[key]
		switch {
		case onLocal && !onChannel:
			out = append(out, Exception{Kind: KindLocalOnly, OutTradeNo: key, ChannelTradeNo: localLine.ChannelTradeNo, LocalAmount: localLine.AmountCents, LocalStatus: localLine.Status})
		case !onLocal && onChannel:
			out = append(out, Exception{Kind: KindChannelOnly, OutTradeNo: key, ChannelTradeNo: channelLine.ChannelTradeNo, ChannelAmount: channelLine.AmountCents, ChannelStatus: channelLine.Status})
		case localLine.AmountCents != channelLine.AmountCents:
			out = append(out, Exception{Kind: KindAmountMismatch, OutTradeNo: key, ChannelTradeNo: firstNonEmpty(channelLine.ChannelTradeNo, localLine.ChannelTradeNo), LocalAmount: localLine.AmountCents, ChannelAmount: channelLine.AmountCents, LocalStatus: localLine.Status, ChannelStatus: channelLine.Status})
		case localLine.Status != channelLine.Status:
			out = append(out, Exception{Kind: KindStatusMismatch, OutTradeNo: key, ChannelTradeNo: firstNonEmpty(channelLine.ChannelTradeNo, localLine.ChannelTradeNo), LocalAmount: localLine.AmountCents, ChannelAmount: channelLine.AmountCents, LocalStatus: localLine.Status, ChannelStatus: channelLine.Status})
		}
	}
	return out, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// Persist stores the run's exceptions. The unique key (run, kind, trade numbers) makes a re-run
// additive instead of duplicating rows.
func Persist(ctx context.Context, tx *gorm.DB, runID, channel string, exceptions []Exception, at time.Time) (int, error) {
	if tx == nil || runID == "" || channel == "" {
		return 0, ErrInvalidLine
	}
	at = at.UTC().Truncate(time.Millisecond)
	stored := 0
	for _, exception := range exceptions {
		res := tx.WithContext(ctx).Exec(
			"INSERT IGNORE INTO payment.reconcile_exceptions"+
				"(id,run_id,channel,kind,out_trade_no,channel_trade_no,local_amount,channel_amount,local_status,channel_status,status,resolved_by,resolved_at,note,created_at,updated_at) "+
				"VALUES(?,?,?,?,?,?,?,?,?,?,'open',0,NULL,'',?,?)",
			snowflake.GenID(), runID, channel, string(exception.Kind), exception.OutTradeNo,
			exception.ChannelTradeNo, exception.LocalAmount, exception.ChannelAmount,
			exception.LocalStatus, exception.ChannelStatus, at, at,
		)
		if res.Error != nil {
			return stored, res.Error
		}
		stored += int(res.RowsAffected)
	}
	return stored, nil
}

// Open counts the unresolved exceptions of a run, which is what an operator dashboard shows.
func Open(ctx context.Context, db *gorm.DB, runID string) (int64, error) {
	if db == nil {
		return 0, ErrInvalidLine
	}
	var count int64
	err := db.WithContext(ctx).Raw("SELECT COUNT(*) FROM payment.reconcile_exceptions WHERE run_id=? AND status='open'", runID).Scan(&count).Error
	return count, err
}
