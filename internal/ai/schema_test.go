package ai

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// schema.sql 与迁移文件必须字节一致，防止模块 DDL 与生产迁移漂移。
func TestSchemaMatchesMigration(t *testing.T) {
	module, err := os.ReadFile("schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	migration, err := os.ReadFile("../../internal/shared/migrations/sql/076_ai_module.sql")
	if err != nil {
		t.Fatal(err)
	}
	normalize := func(raw []byte) string { return strings.ReplaceAll(string(raw), "\r\n", "\n") }
	if normalize(module) != normalize(migration) {
		t.Fatal("schema.sql differs from 076_ai_module.sql; regenerate the migration")
	}
}

// 所有表必须是 ai_ 前缀且在 system 库内，保证可整体拆卸。
func TestSchemaTablesArePrefixed(t *testing.T) {
	raw, err := os.ReadFile("schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	expression := regexp.MustCompile("CREATE TABLE IF NOT EXISTS `([a-z]+)`\\.`([a-z_]+)`")
	matches := expression.FindAllStringSubmatch(string(raw), -1)
	if len(matches) < 10 {
		t.Fatalf("unexpected table count: %d", len(matches))
	}
	seen := make([]string, 0, len(matches))
	for _, match := range matches {
		if match[1] != "system" {
			t.Fatalf("table %s must live in system schema", match[1])
		}
		if !strings.HasPrefix(match[2], "ai_") {
			t.Fatalf("table %s must use ai_ prefix", match[2])
		}
		seen = append(seen, match[2])
	}
	sort.Strings(seen)
	want := []string{
		"ai_account", "ai_admin_audits", "ai_bills", "ai_key", "ai_plan",
		"ai_quota_sync", "ai_reconcile_records", "ai_settings",
		"ai_usage_daily", "ai_usage_log",
	}
	if strings.Join(seen, ",") != strings.Join(want, ",") {
		t.Fatalf("tables: %v", seen)
	}
}

// 敏感字段列名必须存在，避免有人改成明文列。
func TestSchemaHasEncryptedColumns(t *testing.T) {
	raw, err := os.ReadFile("schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{"ak_encrypted", "sk_encrypted", "key_hash", "upstream_key_encrypted"} {
		if !strings.Contains(string(raw), "`"+column+"`") {
			t.Fatalf("missing security column %s", column)
		}
	}
	if strings.Contains(string(raw), "`key_value`") || strings.Contains(string(raw), "`upstream_key_value` ") {
		t.Fatal("plaintext key columns are forbidden")
	}
}
