package ai

import (
	"context"
	"encoding/json"
	"os"
	"sync"
	"testing"
	"time"

	schemamode "ddyidc/internal/shared/schema"
	"ddyidc/internal/shared/testenv"
)

// 并发不超卖：1000 个并发请求同时结算，额度累计必须精确等于明细之和。
// 与 TestAIModuleDatabase 一样需要 FOUNDATION_MYSQL_SOCKET。
func TestQuotaConcurrentSettlementMySQL(t *testing.T) {
	if os.Getenv("FOUNDATION_MYSQL_SOCKET") == "" {
		t.Skip("requires FOUNDATION_MYSQL_SOCKET isolated database")
	}
	db := testenv.MySQL(t)
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	// 生产连接池有上限；压测也按上限跑，避免把"连接数打满"误判成额度问题。
	pool.SetMaxOpenConns(32)
	pool.SetMaxIdleConns(16)
	ctx := context.Background()
	if err := db.Exec("CREATE DATABASE IF NOT EXISTS `system` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci").Error; err != nil {
		t.Fatal(err)
	}
	schemamode.EnableMigrations()
	provider := newFakeProvider()
	now := time.Date(2026, 12, 3, 11, 0, 0, 0, time.Local)
	service := NewService(db, Options{
		Key:      []byte("0123456789abcdef0123456789abcdef"),
		Quota:    NewDBQuotaCounter(db),
		Now:      func() time.Time { return now },
		Provider: func(Settings) (Provider, error) { return provider, nil },
	})
	if err := service.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	resetAIState(t, db)
	enabled := true
	ak, sk := "AK-CONCURRENCY", "SK-CONCURRENCY"
	if _, err := service.SaveSettings(ctx, SettingsPatch{
		Enabled: &enabled, AK: &ak, SK: &sk, InferBaseURL: stringPtr("https://infer.example"),
		ModelMap: json.RawMessage(`{"gpt-4o-mini":"model_001"}`),
	}); err != nil {
		t.Fatal(err)
	}
	plan, err := service.SavePlan(ctx, 1, "127.0.0.1", PlanInput{
		Name: "并发测试", MonthlyTokens: 1_000_000, Price: Yuan(0), OverPricePer1K: 1_000_000,
		ModelScope: json.RawMessage(`["model_001"]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := service.OpenAccount(ctx, 1, "127.0.0.1", OpenAccountInput{UID: 3001, PlanID: plan.ID})
	if err != nil {
		t.Fatal(err)
	}

	// 1) 1000 个不同 request_id 并发结算，每个 5 token。
	proxyReq, err := service.AuthorizeProxy(ctx, key.Plaintext, "203.0.113.9", "", []byte(`{"model":"gpt-4o-mini"}`))
	if err != nil {
		t.Fatal(err)
	}
	const workers = 1000
	const tokensPerRequest = 5
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			request := proxyReq
			request.RequestID = newRequestID()
			if _, err := service.Settle(context.Background(), request,
				Usage{PromptTokens: 2, CompletionTokens: 3, TotalTokens: tokensPerRequest, Source: UsageFromUpstream}, 200, 1, 5); err != nil {
				errs <- err
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("settle failed: %v", err)
	}
	account, err := service.accountByUID(ctx, 3001)
	if err != nil {
		t.Fatal(err)
	}
	want := int64(workers * tokensPerRequest)
	if account.QuotaUsed != want {
		t.Fatalf("quota oversold/undercounted: got %d want %d", account.QuotaUsed, want)
	}
	var logged int64
	if err := db.Table(usageTable).Where("uid=?", 3001).Count(&logged).Error; err != nil {
		t.Fatal(err)
	}
	if logged != workers {
		t.Fatalf("usage rows: %d want %d", logged, workers)
	}

	// 2) 同一个 request_id 并发重放 50 次：只允许记一次、只计一次费。
	const replays = 50
	sharedID := "req_fixed_replay"
	var wg2 sync.WaitGroup
	for i := 0; i < replays; i++ {
		wg2.Add(1)
		go func() {
			defer wg2.Done()
			request := proxyReq
			request.RequestID = sharedID
			_, _ = service.Settle(context.Background(), request,
				Usage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2, Source: UsageFromUpstream}, 200, 1, 2)
		}()
	}
	wg2.Wait()
	account, err = service.accountByUID(ctx, 3001)
	if err != nil {
		t.Fatal(err)
	}
	if account.QuotaUsed != want+2 {
		t.Fatalf("replay counted twice: got %d want %d", account.QuotaUsed, want+2)
	}
	var replayRows int64
	if err := db.Table(usageTable).Where("request_id=?", sharedID).Count(&replayRows).Error; err != nil {
		t.Fatal(err)
	}
	if replayRows != 1 {
		t.Fatalf("replay rows: %d", replayRows)
	}
}
