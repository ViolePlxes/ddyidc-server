//go:build integration

package wangsu

import (
	"context"
	"os"
	"testing"
	"time"

	"ddyidc/internal/cdnsell/provider"
)

// 任务书 14 节 M1 判定标准第 2 条：真实连通。
//
//	export WANGSU_AK=<ops/.secrets/wangsu.env 里的 AccessKeyId>
//	export WANGSU_SK=<ops/.secrets/wangsu.env 里的 AccessKeySecret>
//	go test ./internal/cdnsell/provider/wangsu/ -tags=integration -run TestConnection -v
//
// 凭据只从环境变量读，不打印、不落盘（任务书 8.3 红线）。
func TestConnection(t *testing.T) {
	accessKey := os.Getenv("WANGSU_AK")
	secretKey := os.Getenv("WANGSU_SK")
	if accessKey == "" || secretKey == "" {
		t.Skip("未设置 WANGSU_AK/WANGSU_SK，跳过网宿真实连通性测试")
	}
	client := New()
	account := provider.Account{AccessKey: accessKey, SecretKey: secretKey}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	started := time.Now()
	if err := client.TestConnection(ctx, account); err != nil {
		t.Fatalf("网宿连通性测试失败: %v", err)
	}
	t.Logf("TestConnection 通过，耗时 %s", time.Since(started).Round(time.Millisecond))

	list, err := client.listProperties(ctx, account, 20)
	if err != nil {
		t.Fatalf("查询加速项目列表失败: %v", err)
	}
	t.Logf("加速项目总数 count=%d，本页返回 %d 条", list.Count, len(list.Properties))
	for i, item := range list.Properties {
		if i >= 5 {
			break
		}
		version := 0
		var hostnames []string
		if item.ProductionVersion != nil {
			version = item.ProductionVersion.Version
			hostnames = item.ProductionVersion.Hostnames
		}
		t.Logf("  id=%s name=%s legacyType=%s latestVersion=%d productionVersion=%d hostnames=%v",
			item.ID, item.Name, item.LegacyType, item.LatestVersion, version, hostnames)
	}
}
