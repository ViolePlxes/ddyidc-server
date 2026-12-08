package ledger

import (
	"context"
	"errors"
	"testing"
	"time"

	"ddyidc/internal/shared/testenv"

	"gorm.io/gorm"
)

// The ledger is only useful if a repeated callback cannot double-charge and a reversal cannot be
// applied twice. Both guarantees live in the schema, so they are asserted against a real database.
func ledgerFixture(t *testing.T) *gorm.DB {
	t.Helper()
	db := testenv.MySQL(t)
	for _, statement := range []string{
		"CREATE TABLE IF NOT EXISTS billing.bills(id BIGINT UNSIGNED NOT NULL PRIMARY KEY,bill_no VARCHAR(32) NOT NULL,customer_id BIGINT UNSIGNED NOT NULL,period CHAR(6) NOT NULL,total_amount BIGINT DEFAULT 0,paid_amount BIGINT DEFAULT 0,status TINYINT UNSIGNED DEFAULT 1,generated_at DATETIME NULL,due_at DATETIME NULL,paid_at DATETIME NULL,created_at DATETIME NOT NULL,updated_at DATETIME NOT NULL,UNIQUE KEY uk_bill_no(bill_no),UNIQUE KEY uk_customer_period(customer_id,period))",
		"CREATE TABLE IF NOT EXISTS billing.bill_items(id BIGINT NOT NULL PRIMARY KEY,bill_id BIGINT NOT NULL DEFAULT 0,customer_id BIGINT NOT NULL DEFAULT 0,order_id BIGINT NOT NULL DEFAULT 0,order_item_id BIGINT NOT NULL DEFAULT 0,kind VARCHAR(24) NOT NULL DEFAULT '',instance_id BIGINT NOT NULL DEFAULT 0,product_name VARCHAR(128) NOT NULL DEFAULT '',duration BIGINT NOT NULL DEFAULT 0,amount BIGINT NOT NULL DEFAULT 0,ref_reversal_of BIGINT NOT NULL DEFAULT 0,created_at DATETIME(3) NOT NULL,updated_at DATETIME(3) NOT NULL,UNIQUE KEY uk_bill_item_source(kind,order_id,order_item_id),KEY idx_bill_item_customer(customer_id,created_at),KEY idx_bill_item_reversal(ref_reversal_of))",
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func TestLedgerAppendIsIdempotentMySQL(t *testing.T) {
	db := ledgerFixture(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	entry := Entry{CustomerID: 880001, Kind: KindRenewal, OrderID: 990001, OrderItemID: 770001, InstanceID: 660001, ProductName: "襄阳云服务器-A型", Duration: 2592000, AmountCents: 4000}

	if created, err := Append(ctx, db, entry, at); err != nil || !created {
		t.Fatalf("first append created=%v err=%v", created, err)
	}
	if created, err := Append(ctx, db, entry, at); err != nil || created {
		t.Fatalf("duplicate append created=%v err=%v, want created=false", created, err)
	}

	items, err := Items(ctx, db, 880001, "202612")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].AmountCents != 4000 || items[0].Kind != KindRenewal {
		t.Fatalf("items = %+v", items)
	}
	if total := Sum(items); total != 4000 {
		t.Fatalf("period total = %d, want 4000", total)
	}
}

func TestLedgerReverseOnceMySQL(t *testing.T) {
	db := ledgerFixture(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC)
	entry := Entry{CustomerID: 880002, Kind: KindPurchase, OrderID: 990002, OrderItemID: 770002, InstanceID: 660002, ProductName: "襄阳云服务器-B型", Duration: 2592000, AmountCents: 9000}
	if _, err := Append(ctx, db, entry, at); err != nil {
		t.Fatal(err)
	}
	items, err := Items(ctx, db, 880002, "")
	if err != nil || len(items) != 1 {
		t.Fatalf("seed items=%+v err=%v", items, err)
	}
	var originalID int64
	if err := db.Raw("SELECT id FROM billing.bill_items WHERE customer_id=? AND kind=?", 880002, string(KindPurchase)).Scan(&originalID).Error; err != nil {
		t.Fatal(err)
	}

	if _, err := Reverse(ctx, db, originalID, 10000, "超额冲正", at); !errors.Is(err, ErrExceedsOriginal) {
		t.Fatalf("over-reversal error = %v, want ErrExceedsOriginal", err)
	}
	reversalID, err := Reverse(ctx, db, originalID, 9000, "客户取消", at)
	if err != nil || reversalID == 0 {
		t.Fatalf("reversal id=%d err=%v", reversalID, err)
	}
	if _, err := Reverse(ctx, db, originalID, 100, "重复冲正", at); !errors.Is(err, ErrAlreadyReversed) {
		t.Fatalf("second reversal error = %v, want ErrAlreadyReversed", err)
	}

	items, err = Items(ctx, db, 880002, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || Sum(items) != 0 {
		t.Fatalf("after reversal items=%+v total=%d, want a balanced zero", items, Sum(items))
	}
}
