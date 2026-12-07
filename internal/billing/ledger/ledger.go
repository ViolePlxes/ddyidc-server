// Package ledger appends immutable billing lines. A line is never updated or deleted: a refund or
// a correction is a negative line that points at the original, which keeps an auditable trail
// instead of rewriting history.
package ledger

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"ddyidc/internal/shared/snowflake"

	"gorm.io/gorm"
)

// Kind is the business event a line belongs to.
type Kind string

const (
	KindPurchase Kind = "purchase"
	KindRenewal  Kind = "renewal"
	KindUpgrade  Kind = "upgrade"
	KindRefund   Kind = "refund"
	KindRecharge Kind = "recharge"
	KindAdjust   Kind = "adjust"
)

var (
	// ErrInvalidEntry reports an entry the ledger refuses to store.
	ErrInvalidEntry = errors.New("账单条目无效")
	// ErrAlreadyReversed reports a second reversal for the same line.
	ErrAlreadyReversed = errors.New("该账单行已冲正")
	// ErrExceedsOriginal reports a reversal larger than the line it corrects.
	ErrExceedsOriginal = errors.New("冲正金额不能超过原账单行")
)

// Entry is one appended line. AmountCents is signed: a charge is positive, its reversal negative.
type Entry struct {
	CustomerID  int64
	Kind        Kind
	OrderID     int64
	OrderItemID int64
	InstanceID  int64
	ProductName string
	Duration    int64
	AmountCents int64
	Note        string
	CreatedAt   time.Time
	ReversalOf  int64
}

func billItemsTable() string { return "billing.bill_items" }
func billsTable() string     { return "billing.bills" }

// PeriodOf returns the natural month a line belongs to.
func PeriodOf(at time.Time) string { return at.UTC().Format("200601") }

func validate(entry Entry) error {
	if entry.CustomerID <= 0 || entry.Kind == "" || entry.AmountCents == 0 {
		return ErrInvalidEntry
	}
	if entry.OrderID <= 0 && entry.InstanceID <= 0 {
		return ErrInvalidEntry
	}
	return nil
}

// Append stores one line and reports whether it was new. The unique key on
// (kind, order_id, order_item_id) turns a repeated callback into a no-op instead of a duplicate
// charge, which is the whole reason the ledger may be written from any payment path.
func Append(ctx context.Context, tx *gorm.DB, entry Entry, at time.Time) (bool, error) {
	if tx == nil {
		return false, ErrInvalidEntry
	}
	if err := validate(entry); err != nil {
		return false, err
	}
	at = at.UTC().Truncate(time.Millisecond)
	id := snowflake.GenID()
	res := tx.WithContext(ctx).Exec(
		"INSERT IGNORE INTO "+billItemsTable()+
			"(id,bill_id,customer_id,order_id,order_item_id,kind,instance_id,product_name,duration,amount,ref_reversal_of,created_at,updated_at) "+
			"VALUES(?,0,?,?,?,?,?,?,?,?,0,?,?)",
		id, entry.CustomerID, entry.OrderID, entry.OrderItemID, string(entry.Kind), entry.InstanceID,
		entry.ProductName, entry.Duration, entry.AmountCents, at, at,
	)
	if res.Error != nil {
		return false, res.Error
	}
	if res.RowsAffected == 0 {
		return false, nil
	}
	if err := touchBill(ctx, tx, entry, at); err != nil {
		// The line is already stored; a missing rollup must not fail the payment path.
		log.Printf("LEDGER rollup failed for customer %d: %v", entry.CustomerID, err)
	}
	return true, nil
}

// touchBill keeps the monthly bill row in step with its lines so a customer can read a period.
func touchBill(ctx context.Context, tx *gorm.DB, entry Entry, at time.Time) error {
	period := PeriodOf(at)
	billNo := fmt.Sprintf("B%s-%d", period, entry.CustomerID)
	return tx.WithContext(ctx).Exec(
		"INSERT INTO "+billsTable()+"(id,bill_no,customer_id,period,total_amount,paid_amount,status,generated_at,created_at,updated_at) "+
			"VALUES(?,?,?,?,0,0,2,?,?,?) ON DUPLICATE KEY UPDATE updated_at=VALUES(updated_at)",
		snowflake.GenID(), billNo, entry.CustomerID, period, at, at, at,
	).Error
}

// Reverse appends the negative line that corrects originalID. The original row stays untouched.
func Reverse(ctx context.Context, tx *gorm.DB, originalID, amountCents int64, reason string, at time.Time) (int64, error) {
	if tx == nil || originalID <= 0 || amountCents <= 0 || reason == "" {
		return 0, ErrInvalidEntry
	}
	var original struct {
		CustomerID  int64
		OrderID     int64
		OrderItemID int64
		InstanceID  int64
		ProductName string
		Duration    int64
		Amount      int64
	}
	if err := tx.WithContext(ctx).Raw(
		"SELECT customer_id,order_id,order_item_id,instance_id,product_name,duration,amount FROM "+billItemsTable()+" WHERE id=?",
		originalID,
	).Scan(&original).Error; err != nil {
		return 0, err
	}
	if original.CustomerID == 0 {
		return 0, ErrInvalidEntry
	}
	if original.Amount <= 0 || amountCents > original.Amount {
		return 0, ErrExceedsOriginal
	}
	var existing int64
	if err := tx.WithContext(ctx).Raw(
		"SELECT COUNT(*) FROM "+billItemsTable()+" WHERE ref_reversal_of=?", originalID,
	).Scan(&existing).Error; err != nil {
		return 0, err
	}
	if existing > 0 {
		return 0, ErrAlreadyReversed
	}
	at = at.UTC().Truncate(time.Millisecond)
	id := snowflake.GenID()
	if err := tx.WithContext(ctx).Exec(
		"INSERT INTO "+billItemsTable()+
			"(id,bill_id,customer_id,order_id,order_item_id,kind,instance_id,product_name,duration,amount,ref_reversal_of,created_at,updated_at) "+
			"VALUES(?,0,?,?,?,?,?,?,?,?,?,?,?)",
		id, original.CustomerID, original.OrderID, original.OrderItemID, string(KindAdjust),
		original.InstanceID, original.ProductName, original.Duration, -amountCents, originalID, at, at,
	).Error; err != nil {
		return 0, err
	}
	return id, nil
}

// Items reads one customer period ordered by creation time.
func Items(ctx context.Context, db *gorm.DB, customerID int64, period string) ([]Entry, error) {
	if db == nil || customerID <= 0 {
		return nil, ErrInvalidEntry
	}
	type row struct {
		Kind        string
		OrderID     int64
		OrderItemID int64
		InstanceID  int64
		ProductName string
		Duration    int64
		Amount      int64
		ReversalOf  int64
		CreatedAt   time.Time
	}
	var rows []row
	base := "SELECT kind,order_id,order_item_id,instance_id,product_name,duration,amount,ref_reversal_of,created_at FROM " + billItemsTable() + " WHERE customer_id=?"
	var err error
	if period == "" {
		err = db.WithContext(ctx).Raw(base+" ORDER BY created_at,id", customerID).Scan(&rows).Error
	} else {
		err = db.WithContext(ctx).Raw(base+" AND DATE_FORMAT(created_at,'%Y%m')=? ORDER BY created_at,id", customerID, period).Scan(&rows).Error
	}
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(rows))
	for _, r := range rows {
		out = append(out, Entry{
			CustomerID: customerID, Kind: Kind(r.Kind), OrderID: r.OrderID, OrderItemID: r.OrderItemID,
			InstanceID: r.InstanceID, ProductName: r.ProductName, Duration: r.Duration,
			AmountCents: r.Amount, ReversalOf: r.ReversalOf, CreatedAt: r.CreatedAt,
		})
	}
	return out, nil
}

// Sum returns the signed period total in cents.
func Sum(entries []Entry) int64 {
	var total int64
	for _, entry := range entries {
		total += entry.AmountCents
	}
	return total
}
