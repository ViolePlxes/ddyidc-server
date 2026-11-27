package remoteconsole

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

// qkidc sends the socket URL percent-encoded once, so Go's URL parsing already
// restores clean base64; the extra unescape the vendor performs is a no-op here.
func singleEncodedWrapper(t *testing.T, target, password string) string {
	t.Helper()
	encoded := base64.StdEncoding.EncodeToString([]byte(target))
	return "https://supplier.example/dcim/novnc?" + url.Values{"url": {encoded}, "password": {password}}.Encode()
}

// 007 percent-encodes the parameter twice, so one escape layer survives Go's URL
// parsing (`%3D` remains). The vendor decodes with base64_decode(urldecode(...)),
// and our decoder must reproduce that.
func doubleEncodedWrapper(target, password string) string {
	encoded := base64.StdEncoding.EncodeToString([]byte(target))
	once := url.QueryEscape(encoded)
	twice := strings.ReplaceAll(once, "%", "%25")
	return "https://supplier.example/dcim/novnc?url=" + twice + "&password=" + password
}

func TestFinanceNoVNCUnwrapBothPanelEncodings(t *testing.T) {
	target := "wss://console.example/socket?token=test"
	cases := []struct {
		name string
		raw  string
	}{
		{"qkidc-single-encoded", singleEncodedWrapper(t, target, "example-pass")},
		{"007-double-encoded", doubleEncodedWrapper(target, "example-pass")},
		{"no-padding", "https://supplier.example/dcim/novnc?url=" + strings.TrimRight(base64.StdEncoding.EncodeToString([]byte(target)), "=") + "&password=example-pass"},
		{"url-safe", "https://supplier.example/dcim/novnc?url=" + base64.URLEncoding.EncodeToString([]byte(target)) + "&password=example-pass"},
	}
	for _, c := range cases {
		got, pass, e := unwrapNoVNC(c.raw, "")
		if e != nil || got != target {
			t.Fatalf("%s: not decoded (err=%v got=%q)", c.name, e, got)
		}
		if pass != "example-pass" {
			t.Fatalf("%s: password from query not used (got %q)", c.name, pass)
		}
	}
}

func TestFinanceNoVNCUnwrapRejectsAndStaysOpaque(t *testing.T) {
	if _, _, e := unwrapNoVNC("https://supplier.example/dcim/novnc?url=bad", ""); e == nil {
		t.Fatal("invalid encoding accepted")
	}
	got, _, e := unwrapNoVNC(singleEncodedWrapper(t, "wss://console.example/socket?token=test", "example-pass"), "")
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(got, "password=") {
		t.Fatal("password leaked into socket URL")
	}
	// Failures must stay sentinel errors: the wrapper — and therefore the upstream
	// host and password — may never surface in an error string.
	for _, raw := range []string{
		"https://supplier.example/dcim/novnc?url=" + base64.StdEncoding.EncodeToString([]byte("http://insecure.example/socket")),
		"https://supplier.example/dcim/novnc?url=%25%25%25&password=example-pass",
	} {
		if _, _, e := unwrapNoVNC(raw, ""); e != nil && strings.Contains(e.Error(), "supplier.example") {
			t.Fatal("error message exposes the upstream wrapper")
		}
	}
}

func TestFinanceSessionNeverExposesUpstream(t *testing.T) {
	wrapper := doubleEncodedWrapper("wss://secret-upstream.example/websockify?ticket=private", "vnc-secret")
	target, password, e := unwrapNoVNC(wrapper, "")
	if e != nil {
		t.Fatal(e)
	}
	session := &RemoteSession{Type: "novnc", URL: "/console/instance/1/vnc?token=abc", upstream: target, password: password}
	encoded, err := json.Marshal(session)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"secret-upstream.example", "websockify", "vnc-secret", "ticket=private"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("session JSON exposed %q", forbidden)
		}
	}
}
