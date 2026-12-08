package cdnsell

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"ddyidc/internal/cdnsell/provider"
	"ddyidc/internal/cdnsell/provider/ksyun"
	"ddyidc/internal/cdnsell/provider/wangsu"
)

// 总开关关闭时（默认）网宿账号的任何调用都必须明确失败，
// 既不能假装成功，也不能悄悄落到金山链路上。
func TestWangsuDisabledFailsClosed(t *testing.T) {
	server := NewService(nil, nil, nil)
	route := server.providerFor(UpstreamAccount{Provider: "wangsu"})
	if _, ok := route.(disabledProvider); !ok {
		t.Fatalf("Enabled=false 时必须返回占位实现，实际 %T", route)
	}
	ctx := context.Background()
	account := provider.Account{AccessKey: "ak", SecretKey: "sk"}

	if err := route.TestConnection(ctx, account); !errors.Is(err, provider.ErrCapabilityNotOpen) {
		t.Fatalf("关闭时必须返回 ErrCapabilityNotOpen: %v", err)
	}
	if _, err := route.AddDomain(ctx, account, provider.DomainInput{Domain: "a.example.com"}); !errors.Is(err, provider.ErrCapabilityNotOpen) {
		t.Fatalf("AddDomain 必须被挡住: %v", err)
	}
	if _, err := route.GetDomain(ctx, account, "p1"); !errors.Is(err, provider.ErrCapabilityNotOpen) {
		t.Fatalf("GetDomain 必须被挡住: %v", err)
	}
	if err := route.DeployCertificate(ctx, account, "p1", "CERT", "KEY"); !errors.Is(err, provider.ErrCapabilityNotOpen) {
		t.Fatalf("DeployCertificate 必须被挡住: %v", err)
	}
}

// 打开开关后才真正构造网宿客户端；金山链路不受影响。
func TestWangsuEnabledRoutesToClient(t *testing.T) {
	server := NewService(nil, nil, nil, WithWangsu(WangsuOptions{Enabled: true, QPS: 2}))
	route := server.providerFor(UpstreamAccount{Provider: "wangsu"})
	if _, ok := route.(disabledProvider); ok {
		t.Fatal("Enabled=true 时不该再返回占位实现")
	}
	if want := reflect.TypeOf(wangsu.New()); reflect.TypeOf(route) != want {
		t.Fatalf("应当路由到网宿实现，实际 %T", route)
	}
	legacy := server.providerFor(UpstreamAccount{Provider: ""})
	if want := reflect.TypeOf(ksyun.New()); reflect.TypeOf(legacy) != want {
		t.Fatalf("存量金山账号必须仍路由到金山实现，实际 %T", legacy)
	}
}
