package reconcile

import (
	"context"
	"testing"
	"time"

	"ddyidc/internal/shared/testenv"
)

// The self-check must find the three drift classes on a real schema: a settled channel payment
// without a paid order, a paid order without its channel payment, and a paid order without bill
// lines.
func TestLocalConsistencyFindsDriftMySQL(t *testing.T) {
	db := testenv.MySQL(t)
	at := time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)
	statements := []string{
		"CREATE TABLE IF NOT EXISTS `order`.orders(id BIGINT NOT NULL PRIMARY KEY,order_no VARCHAR(64) NOT NULL,status TINYINT NOT NULL,pay_type TINYINT NOT NULL DEFAULT 0,pay_amount BIGINT NOT NULL DEFAULT 0,paid_at DATETIME(3) NULL) DEFAULT CHARSET=utf8mb4",
		"CREATE TABLE IF NOT EXISTS billing.bill_items(id BIGINT NOT NULL PRIMARY KEY,customer_id BIGINT NOT NULL DEFAULT 0,order_id BIGINT NOT NULL DEFAULT 0,order_item_id BIGINT NOT NULL DEFAULT 0,kind VARCHAR(24) NOT NULL DEFAULT '',instance_id BIGINT NOT NULL DEFAULT 0,product_name VARCHAR(128) NOT NULL DEFAULT '',duration VARCHAR(32) NULL,amount BIGINT NOT NULL DEFAULT 0,ref_reversal_of BIGINT NOT NULL DEFAULT 0,created_at DATETIME(3) NOT NULL,updated_at DATETIME(3) NOT NULL,UNIQUE KEY uk_bill_item_source(kind,order_id,order_item_id)) DEFAULT CHARSET=utf8mb4",
		"CREATE TABLE IF NOT EXISTS payment.payments(id BIGINT NOT NULL PRIMARY KEY,payment_no VARCHAR(64) NOT NULL,biz_type VARCHAR(16) NOT NULL DEFAULT '',biz_id BIGINT NOT NULL DEFAULT 0,channel VARCHAR(16) NOT NULL DEFAULT '',out_trade_no VARCHAR(64) NOT NULL DEFAULT '',channel_trade_no VARCHAR(64) NOT NULL DEFAULT '',amount BIGINT NOT NULL DEFAULT 0,amount_fen BIGINT NOT NULL DEFAULT 0,status VARCHAR(16) NOT NULL DEFAULT '',created_at DATETIME(3) NOT NULL,updated_at DATETIME(3) NOT NULL) DEFAULT CHARSET=utf8mb4",
		"CREATE TABLE IF NOT EXISTS payment.reconcile_exceptions(id BIGINT NOT NULL PRIMARY KEY,run_id VARCHAR(32) NOT NULL,channel VARCHAR(16) NOT NULL,kind VARCHAR(24) NOT NULL,out_trade_no VARCHAR(64) NOT NULL DEFAULT '',channel_trade_no VARCHAR(64) NOT NULL DEFAULT '',local_amount BIGINT NOT NULL DEFAULT 0,channel_amount BIGINT NOT NULL DEFAULT 0,local_status VARCHAR(16) NOT NULL DEFAULT '',channel_status VARCHAR(16) NOT NULL DEFAULT '',status VARCHAR(16) NOT NULL DEFAULT 'open',resolved_by BIGINT NOT NULL DEFAULT 0,resolved_at DATETIME(3) NULL,note VARCHAR(255) NOT NULL DEFAULT '',created_at DATETIME(3) NOT NULL,updated_at DATETIME(3) NOT NULL,UNIQUE KEY uk_reconcile_line(run_id,kind,out_trade_no,channel_trade_no)) DEFAULT CHARSET=utf8mb4",
	}
	for _, statement := range statements {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}

	// a) settled channel payment whose order is still unpaid
	if err := db.Exec("INSERT INTO payment.payments(id,payment_no,biz_type,biz_id,channel,out_trade_no,channel_trade_no,amount,amount_fen,status,created_at,updated_at) VALUES(1,'P1','order',101,'wechat','T-1','C-1',0,4000,'paid',?,?)", at, at).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO `order`.orders(id,order_no,status,pay_type,pay_amount,paid_at) VALUES(101,'O-1',1,2,4000,NULL)").Error; err != nil {
		t.Fatal(err)
	}
	// b) paid order (non balance) without a channel payment
	if err := db.Exec("INSERT INTO `order`.orders(id,order_no,status,pay_type,pay_amount,paid_at) VALUES(102,'O-2',2,2,4000,?)", at).Error; err != nil {
		t.Fatal(err)
	}
	// c) paid order without bill lines
	if err := db.Exec("INSERT INTO `order`.orders(id,order_no,status,pay_type,pay_amount,paid_at) VALUES(103,'O-3',2,3,4000,?)", at).Error; err != nil {
		t.Fatal(err)
	}

	result, err := RunLocalConsistency(context.Background(), db, "local-20261208", at)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[Kind]int{}
	for _, exception := range result.Exceptions {
		kinds[exception.Kind]++
	}
	if kinds[KindPaymentWithoutOrder] != 1 || kinds[KindOrderWithoutPayment] != 1 || kinds[KindOrderWithoutBill] != 1 {
		t.Fatalf("kinds = %+v, want one of each drift class", kinds)
	}
	if result.Stored != 3 || result.Open != 3 {
		t.Fatalf("stored=%d open=%d, want 3 and 3", result.Stored, result.Open)
	}

	// bill lines close the third class; the rest stay visible
	if err := db.Exec("INSERT INTO billing.bill_items(id,customer_id,order_id,order_item_id,kind,product_name,duration,amount,created_at,updated_at) VALUES(9,1,103,0,'purchase','测试',NULL,4000,?,?)", at, at).Error; err != nil {
		t.Fatal(err)
	}
	again, err := RunLocalConsistency(context.Background(), db, "local-20261208", at)
	if err != nil {
		t.Fatal(err)
	}
	if again.Stored != 0 || again.Open != 3 {
		t.Fatalf("re-run stored=%d open=%d, want 0 and 3", again.Stored, again.Open)
	}
}
