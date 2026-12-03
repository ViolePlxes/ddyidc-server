package ai

import (
	"context"
	"net/url"
	"strconv"
	"testing"

	"ddyidc/pkg/outbound"
)

// allowLoopback 只在本包测试里放宽出站策略：允许 127.0.0.1 的 httptest 端口。
// 生产策略由 config.yaml 的 outbound.hosts 控制，测试结束后复位。
func allowLoopback(t *testing.T, rawURL string) {
	t.Helper()
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatal(err)
	}
	if err := outbound.Configure(outbound.Config{PrivateCIDRs: []string{"127.0.0.1/32"}, Ports: []int{port}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = outbound.Configure(outbound.Config{}) })
}

func newTestContext(t *testing.T) context.Context {
	t.Helper()
	return context.Background()
}
