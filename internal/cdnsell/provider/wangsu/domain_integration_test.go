//go:build integration

package wangsu

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"ddyidc/internal/cdnsell/provider"
)

// 真实域名生命周期验收（M2）：
//
//	WANGSU_AK / WANGSU_SK      ← ops/.secrets/wangsu.env
//	WANGSU_TEST_DOMAIN         ← 自己可控、随时可删的测试域名（例：m2probe.example.com）
//	WANGSU_TEST_ORIGIN         ← 可选，默认借用宿主机回源
//	WANGSU_TEST_ORIGIN_HOST    ← 可选，默认用测试域名
//
// 跑完必须把上游项目删干净：失败路径也会尝试清理（t.Cleanup）。
func TestLiveDomainLifecycle(t *testing.T) {
	accessKey, secretKey := os.Getenv("WANGSU_AK"), os.Getenv("WANGSU_SK")
	hostname := strings.ToLower(strings.TrimSpace(os.Getenv("WANGSU_TEST_DOMAIN")))
	if accessKey == "" || secretKey == "" || hostname == "" {
		t.Skip("未设置 WANGSU_AK/WANGSU_SK/WANGSU_TEST_DOMAIN，跳过真实域名生命周期测试")
	}
	origin := strings.TrimSpace(os.Getenv("WANGSU_TEST_ORIGIN"))
	if origin == "" {
		origin = "1.2.3.4"
	}
	client := New()
	account := provider.Account{AccessKey: accessKey, SecretKey: secretKey}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()

	propertyID, err := client.AddDomain(ctx, account, provider.DomainInput{
		Domain: hostname, BusinessType: "web", Region: "mainland",
		OriginType: "ip", OriginHost: origin, OriginProtocol: "http",
	})
	if err != nil {
		t.Fatalf("AddDomain 失败: %v", err)
	}
	t.Logf("建项目成功 propertyId=%s（验证已通过、部署已触发）", propertyID)
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cleanCancel()
		if err := client.RemoveDomain(cleanCtx, account, propertyID); err != nil {
			t.Logf("清理失败，请手工检查上游项目 %s: %v", propertyID, err)
			return
		}
		t.Logf("清理完成：上游项目已删除")
	})

	deadline := time.Now().Add(3 * time.Minute)
	status := ""
	for time.Now().Before(deadline) {
		info, err := client.GetDomain(ctx, account, propertyID)
		if err != nil {
			t.Fatalf("GetDomain 失败: %v", err)
		}
		status = info["status"].(string)
		t.Logf("轮询状态: %s（domain=%v cname=%v）", status, info["domain"], info["cname"])
		if status == statusOnline {
			for _, key := range []string{"domain", "serviceNo", "cname", "status", "businessType", "region", "originType", "originProtocol", "originHost"} {
				if _, ok := info[key]; !ok {
					t.Fatalf("GetDomain 缺少 key %q", key)
				}
			}
			if info["domain"] != hostname {
				t.Fatalf("domain 回读不一致: %v", info["domain"])
			}
			break
		}
		time.Sleep(5 * time.Second)
	}
	if status != statusOnline {
		t.Fatalf("3 分钟内未上线，最后状态 %s", status)
	}

	if err := client.RemoveDomain(ctx, account, propertyID); err != nil {
		t.Fatalf("RemoveDomain 失败: %v", err)
	}
	if _, err := client.GetDomain(ctx, account, propertyID); !errors.Is(err, provider.ErrDomainNotFound) {
		t.Fatalf("删除后 GetDomain 必须返回 ErrDomainNotFound，实际 %v", err)
	}
	t.Logf("删除后 GetDomain 返回 ErrDomainNotFound，链路闭环")
}

// 真实配置下发验收（M3）：改缓存规则/回源 Host/TLS/HTTP2，再回读比对。
// 回读结果必须与本地载荷逐字段一致，否则 cdnsell 会把这次下发判成失败。
func TestLiveConfigUpdate(t *testing.T) {
	accessKey, secretKey := os.Getenv("WANGSU_AK"), os.Getenv("WANGSU_SK")
	hostname := strings.ToLower(strings.TrimSpace(os.Getenv("WANGSU_TEST_DOMAIN")))
	if accessKey == "" || secretKey == "" || hostname == "" {
		t.Skip("未设置 WANGSU_AK/WANGSU_SK/WANGSU_TEST_DOMAIN，跳过真实配置下发测试")
	}
	origin := strings.TrimSpace(os.Getenv("WANGSU_TEST_ORIGIN"))
	if origin == "" {
		origin = "1.2.3.4"
	}
	client := New()
	account := provider.Account{AccessKey: accessKey, SecretKey: secretKey}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	propertyID, err := client.AddDomain(ctx, account, provider.DomainInput{
		Domain: hostname, BusinessType: "web", Region: "mainland",
		OriginType: "ip", OriginHost: origin, OriginProtocol: "http",
	})
	if err != nil {
		t.Fatalf("AddDomain 失败: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cleanCancel()
		if err := client.RemoveDomain(cleanCtx, account, propertyID); err != nil {
			t.Logf("清理失败，请手工检查上游项目 %s: %v", propertyID, err)
		}
	})
	if err := waitOnline(t, ctx, client, account, propertyID); err != nil {
		t.Fatalf("等待上线失败: %v", err)
	}

	cases := []struct {
		module string
		local  map[string]any
	}{
		{"cache_rules", map[string]any{"rules": []any{
			map[string]any{"type": "directory", "value": "/static/", "enabled": true, "seconds": float64(7200), "respectOrigin": false},
			map[string]any{"type": "file_suffix", "value": "json", "enabled": true, "seconds": float64(0), "respectOrigin": true},
			map[string]any{"type": "exact", "value": "/no-cache.html", "enabled": false, "seconds": float64(0), "respectOrigin": false},
		}}},
		{"origin_host", map[string]any{"followRequestDomain": false, "host": "origin.example.com"}},
		{"tls_version", map[string]any{"versions": []any{"1.2", "1.3"}}},
		{"http2", map[string]any{"enabled": true}},
	}
	for _, tc := range cases {
		local := jsonRoundTrip(tc.local)
		if err := client.SetDomainConfig(ctx, account, propertyID, tc.module, local); err != nil {
			t.Fatalf("SetDomainConfig(%s) 失败: %v", tc.module, err)
		}
		cloud, err := client.GetDomainConfig(ctx, account, propertyID, tc.module)
		if err != nil {
			t.Fatalf("GetDomainConfig(%s) 失败: %v", tc.module, err)
		}
		if diff := configDiff(local, cloud); len(diff) != 0 {
			t.Fatalf("%s 回读与本地载荷不一致: %v\nlocal=%v\ncloud=%v", tc.module, diff, local, cloud)
		}
		t.Logf("%s 下发+回读一致（版本已递增并触发部署）", tc.module)
	}
}

func waitOnline(t *testing.T, ctx context.Context, client *Client, account provider.Account, propertyID string) error {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		info, err := client.GetDomain(ctx, account, propertyID)
		if err != nil {
			return err
		}
		if info["status"] == statusOnline {
			return nil
		}
		time.Sleep(5 * time.Second)
	}
	return errors.New("3 分钟内未上线")
}

// 真实用量与刷新验收（M4）：
//
//	WANGSU_LIVE_DOMAIN ← 已经在线、可以刷新的域名（会对其提交一次刷新任务）
func TestLiveUsageAndRefresh(t *testing.T) {
	accessKey, secretKey := os.Getenv("WANGSU_AK"), os.Getenv("WANGSU_SK")
	hostname := strings.ToLower(strings.TrimSpace(os.Getenv("WANGSU_LIVE_DOMAIN")))
	if accessKey == "" || secretKey == "" || hostname == "" {
		t.Skip("未设置 WANGSU_AK/WANGSU_SK/WANGSU_LIVE_DOMAIN，跳过真实用量与刷新测试")
	}
	client := New()
	account := provider.Account{AccessKey: accessKey, SecretKey: secretKey}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	end := time.Now().UTC().Truncate(5 * time.Minute).Add(-15 * time.Minute)
	start := end.Add(-30 * time.Minute)
	points, err := client.GetUsage(ctx, account, provider.Domain{ServiceNo: "unused", Hostname: hostname}, start, end)
	if err != nil {
		t.Fatalf("GetUsage 失败: %v", err)
	}
	if len(points) != 6 {
		t.Fatalf("30 分钟应当返回 6 个 5 分钟窗口，实际 %d", len(points))
	}
	var total int64
	expected := start
	for _, point := range points {
		if !point.Start.Equal(expected) || !point.End.Equal(expected.Add(5*time.Minute)) {
			t.Fatalf("窗口不连续: %v", point)
		}
		expected = point.End
		total += point.Bytes
	}
	t.Logf("用量窗口 6 个，合计 %d 字节（%s ~ %s）", total, start.Format(time.RFC3339), end.Format(time.RFC3339))

	taskID, err := client.SubmitRefresh(ctx, account, cdnsellRefreshFile, []string{"https://" + hostname + "/ddyidc-refresh-probe.txt"})
	if err != nil {
		t.Fatalf("SubmitRefresh 失败: %v", err)
	}
	t.Logf("刷新任务已提交: %s", taskID)
	progress, err := client.GetRefreshProgress(ctx, account, taskID)
	if err != nil {
		t.Fatalf("GetRefreshProgress 失败: %v", err)
	}
	t.Logf("刷新进度: %v", progress)
	if progress["taskId"] != taskID {
		t.Fatalf("进度返回的任务 ID 不一致: %v", progress)
	}
}
