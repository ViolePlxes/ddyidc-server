package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	schemamode "ddyidc/internal/shared/schema"
	"ddyidc/internal/shared/testenv"
	"gorm.io/gorm"
)

// fakeProvider 在数据库集成测试里替身上游：只验证本地账务与状态机，
// 真实 HTTP/签名由 provider 层测试覆盖。
type fakeProvider struct {
	keys    map[string]UpstreamKey
	nextID  int
	quotas  map[string]QuotaSpec
	llms    []string
	failKey bool
}

func newFakeProvider() *fakeProvider {
	return &fakeProvider{keys: map[string]UpstreamKey{}, quotas: map[string]QuotaSpec{}}
}

func (f *fakeProvider) Models(context.Context) ([]ModelOption, error) {
	return []ModelOption{{ModelID: "model_001", Name: "GPT-4o mini"}}, nil
}

func (f *fakeProvider) CreateKey(_ context.Context, spec KeySpec) (string, error) {
	if f.failKey {
		return "", &ProviderError{HTTPStatus: 502, Code: "FAIL", Message: "forced"}
	}
	f.nextID++
	id := fmt.Sprintf("api-%d", f.nextID)
	enabled := spec.Enabled == nil || *spec.Enabled
	f.keys[id] = UpstreamKey{ID: id, Name: spec.Name, Key: "tk_" + id, Enabled: enabled,
		IPAllowlist: spec.IPAllowlist, LLMID: spec.LLMID, ExpiresAt: "2027-12-31T00:00:00Z"}
	return id, nil
}

func (f *fakeProvider) GetKey(_ context.Context, id string) (UpstreamKey, error) {
	key, ok := f.keys[id]
	if !ok {
		return UpstreamKey{}, &ProviderError{HTTPStatus: 404, Code: "NOT_FOUND", Message: "missing"}
	}
	return key, nil
}

func (f *fakeProvider) ListKeys(context.Context, int, int) ([]UpstreamKey, int, error) {
	rows := make([]UpstreamKey, 0, len(f.keys))
	for _, key := range f.keys {
		rows = append(rows, key)
	}
	return rows, len(rows), nil
}

func (f *fakeProvider) UpdateKey(_ context.Context, id string, spec KeySpec) error {
	key, ok := f.keys[id]
	if !ok {
		return &ProviderError{HTTPStatus: 404, Code: "NOT_FOUND", Message: "missing"}
	}
	if spec.ExpiresAt != nil {
		key.ExpiresAt = spec.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z")
	}
	if spec.Enabled != nil {
		key.Enabled = *spec.Enabled
	}
	if spec.IPAllowlist != nil {
		key.IPAllowlist = spec.IPAllowlist
	}
	f.keys[id] = key
	return nil
}

func (f *fakeProvider) DeleteKey(_ context.Context, id string) error {
	if _, ok := f.keys[id]; !ok {
		return &ProviderError{HTTPStatus: 404, Code: "NOT_FOUND", Message: "missing"}
	}
	delete(f.keys, id)
	return nil
}

func (f *fakeProvider) CreateLLM(_ context.Context, spec LLMSpec) (string, error) {
	f.llms = append(f.llms, spec.Name)
	return "llm-1", nil
}

func (f *fakeProvider) ListLLMs(context.Context) ([]UpstreamLLM, error) { return nil, nil }

func (f *fakeProvider) DeleteLLM(context.Context, string) error { return nil }

func (f *fakeProvider) CreateQuota(_ context.Context, spec QuotaSpec) (string, error) {
	id := "quota-1"
	f.quotas[id] = spec
	return id, nil
}

func (f *fakeProvider) UpdateQuota(_ context.Context, id string, rules []QuotaRule) error {
	if _, ok := f.quotas[id]; !ok {
		return errors.New("quota missing")
	}
	return nil
}

func (f *fakeProvider) ListQuotas(context.Context, int, int) ([]UpstreamQuota, int, error) {
	return nil, 0, nil
}

func (f *fakeProvider) DeleteQuota(context.Context, string) error { return nil }

type fakeSink struct {
	charged []ChargeRequest
	fail    bool
}

func (f *fakeSink) Charge(_ context.Context, req ChargeRequest) (ChargeResult, error) {
	if f.fail {
		return ChargeResult{}, errors.New("balance insufficient")
	}
	f.charged = append(f.charged, req)
	return ChargeResult{Reference: "tx_" + req.RequestID, Charged: true}, nil
}

// 需要隔离 MySQL：FOUNDATION_MYSQL_SOCKET=/tmp/ddyidc-foundation-xxx/mysql.sock
func TestAIModuleDatabase(t *testing.T) {
	if os.Getenv("FOUNDATION_MYSQL_SOCKET") == "" {
		t.Skip("requires FOUNDATION_MYSQL_SOCKET isolated database")
	}
	db := testenv.MySQL(t)
	ctx := context.Background()
	if err := db.Exec("CREATE DATABASE IF NOT EXISTS `system` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci").Error; err != nil {
		t.Fatal(err)
	}
	schemamode.EnableMigrations()
	provider := newFakeProvider()
	sink := &fakeSink{}
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.Local)
	service := NewService(db, Options{
		Key:      []byte("0123456789abcdef0123456789abcdef"),
		Quota:    NewDBQuotaCounter(db),
		Billing:  sink,
		Now:      func() time.Time { return now },
		Provider: func(Settings) (Provider, error) { return provider, nil },
	})
	if err := service.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	resetAIState(t, db)
	enabled := true
	ak, sk := "AK-TEST", "SK-TEST"
	if _, err := service.SaveSettings(ctx, SettingsPatch{
		Enabled: &enabled, AK: &ak, SK: &sk, InferBaseURL: stringPtr("https://infer.example"),
		ModelMap: json.RawMessage(`{"gpt-4o-mini":"model_001"}`), Markup: stringPtr("1.2000"),
	}); err != nil {
		t.Fatal(err)
	}
	plan, err := service.SavePlan(ctx, 1, "127.0.0.1", PlanInput{
		Name: "入门版", MonthlyTokens: 20, Price: Yuan(100), OverPricePer1K: 10_000,
		ModelScope: json.RawMessage(`["model_001"]`), Sort: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	account, key, err := service.OpenAccount(ctx, 1, "127.0.0.1", OpenAccountInput{UID: 2001, PlanID: plan.ID})
	if err != nil {
		t.Fatal(err)
	}
	if account.Status != AccountActive || key == nil || key.Plaintext == "" {
		t.Fatalf("account: %+v key: %+v", account, key)
	}
	if _, ok := provider.quotas["quota-1"]; !ok {
		t.Fatal("monthly quota must be created upstream")
	}

	proxyReq, err := service.AuthorizeProxy(ctx, key.Plaintext, "203.0.113.9", "", []byte(`{"model":"gpt-4o-mini"}`))
	if err != nil {
		t.Fatal(err)
	}
	if proxyReq.UpstreamModel != "model_001" {
		t.Fatalf("model mapping: %s", proxyReq.UpstreamModel)
	}
	if _, err := service.Settle(ctx, proxyReq, Usage{PromptTokens: 10, CompletionTokens: 15, TotalTokens: 25, Source: UsageFromUpstream}, 200, 5, 120); err != nil {
		t.Fatal(err)
	}
	reloaded, err := service.accountByUID(ctx, 2001)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.QuotaUsed != 25 {
		t.Fatalf("quota_used: %d", reloaded.QuotaUsed)
	}
	// 超出套餐 5 token，应产生售价（10_000 微元/1k → 50 微元）。
	var log UsageLog
	if err := db.Table(usageTable).Where("uid=?", 2001).Take(&log).Error; err != nil {
		t.Fatal(err)
	}
	if log.Billed != 250 {
		t.Fatalf("billed: %d", log.Billed)
	}
	if err := service.RunHourlyBilling(ctx); err != nil {
		t.Fatal(err)
	}
	var daily UsageDaily
	if err := db.Table(usageDailyTable).Where("uid=?", 2001).Take(&daily).Error; err != nil {
		t.Fatal(err)
	}
	if daily.TotalTokens != 25 || daily.Requests != 1 {
		t.Fatalf("daily: %+v", daily)
	}

	// 跨月结算：套餐 1.00 元 + 超额；扣款成功且账期切到当前月。
	now = time.Date(2027, 1, 2, 9, 0, 0, 0, time.Local)
	if err := db.Table(accountTable).Where("uid=?", 2001).Updates(map[string]any{
		"period": "2026-12", "quota_used": 25, "reset_at": time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.RunMonthlyClose(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sink.charged) != 2 {
		t.Fatalf("expected plan+overage charge, got %d", len(sink.charged))
	}
	closed, err := service.accountByUID(ctx, 2001)
	if err != nil {
		t.Fatal(err)
	}
	if closed.Period != "2027-01" || closed.QuotaUsed != 0 || closed.Status != AccountActive {
		t.Fatalf("after close: %+v", closed)
	}
	var bills []Bill
	if err := db.Table(billTable).Where("uid=?", 2001).Find(&bills).Error; err != nil {
		t.Fatal(err)
	}
	if len(bills) != 2 || bills[0].Status != BillCharged {
		t.Fatalf("bills: %+v", bills)
	}

	// 对账：上游与本地一致 → ok；出现"有人用 AK 私自建"的 Key → diff 告警。
	result, err := service.RunReconcile(ctx, 1, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "ok" {
		t.Fatalf("reconcile: %+v", result)
	}
	provider.keys["api-rogue"] = UpstreamKey{ID: "api-rogue", Name: "someone-elses-key", Enabled: true}
	result, err = service.RunReconcile(ctx, 1, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "diff" || len(result.UpstreamOnly) != 1 || result.UpstreamOnly[0].Managed {
		t.Fatalf("reconcile diff: %+v", result)
	}
	delete(provider.keys, "api-rogue")

	// 停用 Key 后代理入口必须 401。
	if _, err := service.UpdateKey(ctx, 2001, key.Key.ID, UpdateKeyInput{Status: intPtr(KeyDisabled)}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.AuthorizeProxy(ctx, key.Plaintext, "203.0.113.9", "", []byte(`{"model":"gpt-4o-mini"}`)); err == nil {
		t.Fatal("disabled key must be rejected")
	}

	// 删除 Key：上游 Key 同步删除，本地软删。
	if err := service.DeleteKey(ctx, 2001, key.Key.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := provider.keys[key.Key.UpstreamKeyID]; ok {
		t.Fatal("upstream key must be deleted")
	}
	var remaining int64
	if err := db.Table(keyTable).Where("uid=? AND deleted=0", 2001).Count(&remaining).Error; err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("key not deleted: %d", remaining)
	}
	// 已软删的 Key 再次删除 → 404。
	if err := service.DeleteKey(ctx, 2001, key.Key.ID); err == nil {
		t.Fatal("soft-deleted key must report not found")
	}
	// 上游漂移（本地有、上游无）时删除必须收敛，不能被 404 卡住。
	drifted, err := service.CreateKey(ctx, 2001, CreateKeyInput{Name: "漂移 Key"})
	if err != nil {
		t.Fatal(err)
	}
	delete(provider.keys, drifted.Key.UpstreamKeyID)
	if err := service.DeleteKey(ctx, 2001, drifted.Key.ID); err != nil {
		t.Fatalf("missing upstream key must not block local delete: %v", err)
	}
}

func stringPtr(value string) *string { return &value }
func intPtr(value int) *int          { return &value }

// resetAIState 清空 ai_* 数据并重置设置，避免同一 MySQL 实例上的测试互相污染。
func resetAIState(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, table := range []string{usageTable, usageDailyTable, quotaSyncTable, billTable, keyTable, accountTable, planTable, reconcileTable, auditTable} {
		if err := db.Exec("DELETE FROM " + table).Error; err != nil {
			t.Fatalf("reset %s: %v", table, err)
		}
	}
	if err := db.Exec("UPDATE " + settingsTable + " SET enabled=0, ak_encrypted='', sk_encrypted='', " +
		"infer_base_url='', infer_path='/v1/chat/completions', infer_auth_header='Authorization', " +
		"infer_auth_prefix='Bearer ', markup='1.0000', model_map='{}', overage_enabled=1, notify_channels='{}' WHERE id=1").Error; err != nil {
		t.Fatalf("reset settings: %v", err)
	}
}
