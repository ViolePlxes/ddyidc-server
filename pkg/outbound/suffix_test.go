package outbound

import (
	"errors"
	"net/netip"
	"testing"
)

func suffixPolicy(t *testing.T, suffixes ...string) *Policy {
	t.Helper()
	p, err := New(Config{PrivateCIDRs: []string{"127.0.0.1/32"}, HostSuffixes: suffixes})
	if err != nil {
		t.Fatalf("policy: %v", err)
	}
	p.private = []netip.Prefix{}
	return p
}

func TestHostSuffixAllowsOneInstanceLabel(t *testing.T) {
	p := suffixPolicy(t, ".ecs-console.example")
	if err := p.address("69-165-68-5.ecs-console.example", "443"); err != nil {
		t.Fatalf("per-instance console host must be allowed: %v", err)
	}
	if err := p.address("69-165-68-5.ECS-CONSOLE.EXAMPLE", "443"); err != nil {
		t.Fatalf("host matching is case-insensitive: %v", err)
	}
	if err := p.address("69_165.ecs-console.example", "443"); !errors.Is(err, ErrDenied) {
		t.Fatalf("an invalid label must not match")
	}
}

func TestHostSuffixRefusesWiderMatches(t *testing.T) {
	p := suffixPolicy(t, ".ecs-console.example")
	for _, host := range []string{
		"ecs-console.example",                       // the suffix itself
		"a.b.ecs-console.example",                   // two labels
		"evil.ecs-console.example.attacker.example", // suffix not at the end
		"instance.other.example",                    // unrelated host
		"",                                          // empty
	} {
		if err := p.address(host, "443"); !errors.Is(err, ErrDenied) {
			t.Fatalf("host %q must be denied", host)
		}
	}
}

func TestHostSuffixRefusesPortsOutsideThePolicy(t *testing.T) {
	p := suffixPolicy(t, ".ecs-console.example")
	if err := p.address("69-165-68-5.ecs-console.example", "8443"); !errors.Is(err, ErrDenied) {
		t.Fatal("a port outside the policy must be denied even for an allowed host")
	}
}

func TestHostSuffixConfigRejectsWildcards(t *testing.T) {
	for _, suffix := range []string{"*.ecs-console.example", ".com", ".", ".example.", "ecs-console.example"} {
		if _, err := New(Config{HostSuffixes: []string{suffix}}); !errors.Is(err, ErrDenied) {
			t.Fatalf("suffix %q must be refused", suffix)
		}
	}
	if _, err := New(Config{HostSuffixes: []string{".ecs-console.example"}}); err != nil {
		t.Fatalf("a plain dotted suffix must be accepted: %v", err)
	}
}

func TestWithoutSuffixesThePolicyIsUnchanged(t *testing.T) {
	p, err := New(Config{Hosts: []string{"api.example"}})
	if err != nil {
		t.Fatalf("policy: %v", err)
	}
	if err := p.address("api.example", "443"); err != nil {
		t.Fatalf("exact host must stay allowed: %v", err)
	}
	if err := p.address("69-1-2-3.api.example", "443"); !errors.Is(err, ErrDenied) {
		t.Fatal("an exact allowlist must not widen on its own")
	}
}
