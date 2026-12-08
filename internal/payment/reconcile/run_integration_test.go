package reconcile

import (
	"context"
	"errors"
	"testing"
	"time"

	"ddyidc/internal/shared/testenv"

	"gorm.io/gorm"
)

// Run reads the recorded payments and stores every difference in the exception pool, so it needs
// a real schema: the unique key is what makes a re-run additive.
func reconcileDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := testenv.MySQL(t)
	statements := []string{
		"CREATE TABLE IF NOT EXISTS payment.payments(id BIGINT NOT NULL PRIMARY KEY,payment_no VARCHAR(64) NOT NULL) DEFAULT CHARSET=utf8mb4",
		"CREATE TABLE IF NOT EXISTS payment.reconcile_exceptions(id BIGINT NOT NULL PRIMARY KEY,run_id VARCHAR(32) NOT NULL,channel VARCHAR(16) NOT NULL,kind VARCHAR(24) NOT NULL,out_trade_no VARCHAR(64) NOT NULL DEFAULT '',channel_trade_no VARCHAR(64) NOT NULL DEFAULT '',local_amount BIGINT NOT NULL DEFAULT 0,channel_amount BIGINT NOT NULL DEFAULT 0,local_status VARCHAR(16) NOT NULL DEFAULT '',channel_status VARCHAR(16) NOT NULL DEFAULT '',status VARCHAR(16) NOT NULL DEFAULT 'open',resolved_by BIGINT NOT NULL DEFAULT 0,resolved_at DATETIME(3) NULL,note VARCHAR(255) NOT NULL DEFAULT '',created_at DATETIME(3) NOT NULL,updated_at DATETIME(3) NOT NULL,UNIQUE KEY uk_reconcile_line(run_id,kind,out_trade_no,channel_trade_no)) DEFAULT CHARSET=utf8mb4",
	}
	for _, statement := range statements {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func TestReconcileRunStoresFourClassesMySQL(t *testing.T) {
	db := reconcileDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 22, 0, 0, 0, time.UTC)
	// payments fixture needs the columns LocalLines reads
	if err := db.Exec("ALTER TABLE payment.payments ADD COLUMN biz_type VARCHAR(16) NOT NULL DEFAULT ''," +
		"ADD COLUMN biz_id BIGINT NOT NULL DEFAULT 0,ADD COLUMN order_id BIGINT NOT NULL DEFAULT 0," +
		"ADD COLUMN customer_id BIGINT NOT NULL DEFAULT 0,ADD COLUMN amount BIGINT NOT NULL DEFAULT 0," +
		"ADD COLUMN amount_fen BIGINT NOT NULL DEFAULT 0,ADD COLUMN channel VARCHAR(16) NOT NULL DEFAULT ''," +
		"ADD COLUMN out_trade_no VARCHAR(64) NOT NULL DEFAULT '',ADD COLUMN channel_trade_no VARCHAR(64) NOT NULL DEFAULT ''," +
		"ADD COLUMN status VARCHAR(16) NOT NULL DEFAULT '',ADD COLUMN created_at DATETIME(3) NOT NULL," +
		"ADD COLUMN updated_at DATETIME(3) NOT NULL").Error; err != nil {
		t.Fatal(err)
	}
	insert := "INSERT INTO payment.payments(id,payment_no,channel,out_trade_no,channel_trade_no,amount_fen,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)"
	for _, row := range [][]any{
		{1, "P1", "wechat", "T-1", "C-1", 4000, "paid", at, at},
		{2, "P2", "wechat", "T-2", "", 4000, "paid", at, at},
		{3, "P3", "wechat", "T-3", "C-3", 4000, "paid", at, at},
		{4, "P4", "wechat", "T-4", "C-4", 4000, "paid", at, at},
	} {
		if err := db.Exec(insert, row...).Error; err != nil {
			t.Fatal(err)
		}
	}
	statement := []Line{
		{OutTradeNo: "T-1", ChannelTradeNo: "C-1", AmountCents: 4000, Status: "paid"},
		{OutTradeNo: "T-3", ChannelTradeNo: "C-3", AmountCents: 4001, Status: "paid"},
		{OutTradeNo: "T-4", ChannelTradeNo: "C-4", AmountCents: 4000, Status: "refunded"},
		{OutTradeNo: "T-9", ChannelTradeNo: "C-9", AmountCents: 9000, Status: "paid"},
	}
	result, err := Run(ctx, db, "wechat", "20261207T2200", statement, at)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Exceptions) != 4 || result.Stored != 4 || result.Open != 4 {
		t.Fatalf("result = %+v, want four stored and open exceptions", result)
	}

	// A repeated run is additive, never duplicated.
	again, err := Run(ctx, db, "wechat", "20261207T2200", statement, at)
	if err != nil {
		t.Fatal(err)
	}
	if again.Stored != 0 || again.Open != 4 {
		t.Fatalf("re-run stored=%d open=%d, want 0 and 4", again.Stored, again.Open)
	}

	var exceptionID int64
	if err := db.Raw("SELECT id FROM payment.reconcile_exceptions WHERE kind='amount_mismatch' LIMIT 1").Scan(&exceptionID).Error; err != nil {
		t.Fatal(err)
	}
	resolved, err := Resolve(ctx, db, exceptionID, 42, "已按渠道流水补记", at)
	if err != nil || !resolved {
		t.Fatalf("resolve changed=%v err=%v", resolved, err)
	}
	if resolved, err = Resolve(ctx, db, exceptionID, 42, "重复处理", at); err != nil || resolved {
		t.Fatalf("second resolve changed=%v err=%v, want false", resolved, err)
	}
	open, err := Open(ctx, db, "20261207T2200")
	if err != nil || open != 3 {
		t.Fatalf("open after resolve = %d err=%v, want 3", open, err)
	}
}

func TestReconcileRunRequiresIdentifiers(t *testing.T) {
	if _, err := Run(context.Background(), nil, "wechat", "run", nil, time.Now()); !errors.Is(err, ErrInvalidRun) {
		t.Fatalf("nil db error = %v", err)
	}
	if _, err := Run(context.Background(), nil, "", "run", nil, time.Now()); !errors.Is(err, ErrInvalidRun) {
		t.Fatalf("empty channel error = %v", err)
	}
}
