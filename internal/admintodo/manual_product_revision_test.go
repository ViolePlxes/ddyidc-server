package admintodo

import (
	"os"
	"strings"
	"testing"
)

func readGoSource(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(body)
}

// The dismissal key must survive a reconciler heartbeat: a background loop rewrites
// updated_at on an uncertain upgrade every couple of minutes, and the work item must not return
// after an operator dismissed it.
func TestRevisionFingerprintIgnoresHeartbeat(t *testing.T) {
	revision := manualProductRevisionSQL()

	if strings.Contains(revision, "MAX(updated_at)") || strings.Contains(revision, "DATE_FORMAT") {
		t.Fatalf("revision still depends on timestamps: %s", revision)
	}
	// Six sources, plus the bounded durable-task key, all fold into the same hash.
	if count := strings.Count(revision, "SUM(CRC32("); count != 6 {
		t.Fatalf("revision must fingerprint six sources, got %d", count)
	}
	if !strings.Contains(revision, "CRC32(COALESCE(s.payload,''))") {
		t.Fatal("durable tasks must be keyed by a bounded payload digest")
	}
	for _, stateColumn := range []string{"COALESCE(s.status,'')", "COALESCE(s.state,'')", "COALESCE(s.delivery_status,'')"} {
		if !strings.Contains(revision, stateColumn) {
			t.Fatalf("revision is missing the %s fingerprint", stateColumn)
		}
	}
	// Every subquery must qualify its columns, otherwise a correlated id becomes ambiguous.
	if strings.Contains(revision, "CONCAT(id,") || strings.Contains(revision, "MAX(id)") {
		t.Fatalf("revision still references an unqualified id")
	}
	if !strings.Contains(revision, "SHA2(") {
		t.Fatalf("revision must stay a hash: %s", revision)
	}
}

// Clearing and re-reading a work item must derive the same revision: the queue stores it on
// dismissal and compares it on the next click, so a second builder would silently re-open rows.
func TestRevisionUsedByBothPaths(t *testing.T) {
	actions := readGoSource(t, "manual_product_actions.go")
	queries := readGoSource(t, "queries.go")
	if !strings.Contains(actions, "manualProductRevisionSQL()") {
		t.Fatal("dismissal path no longer builds the revision")
	}
	if !strings.Contains(queries, "manualProductRevisionSQL") {
		t.Fatal("queue projection no longer builds the revision")
	}
	// The fingerprint lives in the helper named by the dismissal path, nowhere else.
	if !strings.Contains(actions, "func manualProductRevisionSQL() string") {
		t.Fatal("the fingerprint builder must stay in manual_product_actions.go")
	}
	if strings.Contains(queries, "SUM(CRC32(") {
		t.Fatal("queries.go must call the builder instead of duplicating it")
	}
}
