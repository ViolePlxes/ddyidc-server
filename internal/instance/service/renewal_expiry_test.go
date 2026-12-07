package instance

import (
	"strings"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

// dryRunDB builds a gorm handle that renders SQL without connecting, so the sweep's predicate
// can be asserted without an isolated MySQL instance.
func dryRunDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(mysql.New(mysql.Config{
		DSN:                       "ddyidc:fixture@tcp(127.0.0.1:1)/instance?charset=utf8mb4",
		SkipInitializeWithVersion: true,
	}), &gorm.Config{DryRun: true, DisableAutomaticPing: true})
	if err != nil {
		t.Fatalf("dry-run gorm: %v", err)
	}
	return db
}

func TestOverdueRenewalQueryTargetsUnpaidAndInvoicedRenewals(t *testing.T) {
	t.Setenv(renewalExpiryEnv, "")
	now := time.Date(2026, 12, 7, 20, 0, 0, 0, time.UTC)

	stmt := overdueRenewalQuery(dryRunDB(t), now).Session(&gorm.Session{DryRun: true}).Find(&[]Renewal{}).Statement
	sql := stmt.SQL.String()

	for _, want := range []string{
		"state IN",
		"created_at <= ?",
		"ORDER BY created_at ASC, id ASC",
		"LIMIT",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("sweep query lost %q: %s", want, sql)
		}
	}
	// The sweep must cover both the pre-invoice and the supplier-invoiced state.
	states := []string{}
	var cutoff time.Time
	for _, value := range stmt.Vars {
		switch typed := value.(type) {
		case string:
			states = append(states, typed)
		case time.Time:
			cutoff = typed
		case []string:
			states = append(states, typed...)
		}
	}
	if strings.Join(states, ",") != "unpaid,invoiced_verified" {
		t.Fatalf("sweep states = %v, want [unpaid invoiced_verified] (sql: %s)", states, sql)
	}
	if !cutoff.Equal(now.Add(-renewalExpiryTTLDefault)) {
		t.Fatalf("cutoff = %v, want %v", cutoff, now.Add(-renewalExpiryTTLDefault))
	}
}

func TestRenewalExpiryTTLHonoursOverride(t *testing.T) {
	t.Setenv(renewalExpiryEnv, "24h")
	if got := renewalExpiryTTL(); got != 24*time.Hour {
		t.Fatalf("ttl = %v, want 24h", got)
	}

	t.Setenv(renewalExpiryEnv, "not-a-duration")
	if got := renewalExpiryTTL(); got != renewalExpiryTTLDefault {
		t.Fatalf("invalid override fell back to %v, want %v", got, renewalExpiryTTLDefault)
	}

	t.Setenv(renewalExpiryEnv, "-5m")
	if got := renewalExpiryTTL(); got != renewalExpiryTTLDefault {
		t.Fatalf("negative override fell back to %v, want %v", got, renewalExpiryTTLDefault)
	}
}

// A terminal renewal must never be picked up again.
func TestOverdueRenewalQueryExcludesTerminalStates(t *testing.T) {
	t.Setenv(renewalExpiryEnv, "")
	stmt := overdueRenewalQuery(dryRunDB(t), time.Now()).Session(&gorm.Session{DryRun: true}).Find(&[]Renewal{}).Statement
	sql := stmt.SQL.String()
	for _, forbidden := range []string{"completed", "cancelled", "paying", "verifying"} {
		if strings.Contains(sql, forbidden) {
			t.Fatalf("sweep query references %q: %s", forbidden, sql)
		}
	}
}
