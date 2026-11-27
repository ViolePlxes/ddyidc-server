package remoteconsole

import (
	"encoding/base64"
	"net/url"
	"strings"
)

// Finance providers wrap the actual socket URL in a noVNC HTML URL.
//
// The vendor's own plugins decode the wrapper with
// `base64_decode(urldecode($url))` (public/plugins/reserver/mf_finance/
// controller/home/CloudController.php). Go's URL parsing already removes one
// percent-encoding layer, so a panel that percent-encodes the parameter twice
// (007 does, qkidc does not) still leaves escapes behind; unescaping once more
// reproduces the vendor behaviour without touching panes that send a single
// layer.
func unwrapNoVNC(raw, password string) (string, string, error) {
	u, e := url.Parse(raw)
	if e != nil {
		return "", "", ErrUpstreamUnavailable
	}
	if strings.HasSuffix(u.Path, "/novnc") {
		encoded := u.Query().Get("url")
		// Only unescape when escapes remain: url.QueryUnescape would turn a
		// literal "+" inside base64 into a space and corrupt the payload.
		if strings.Contains(encoded, "%") {
			if unescaped, err := url.QueryUnescape(encoded); err == nil {
				encoded = unescaped
			}
		}
		decoded, err := decodeSocketBase64(encoded)
		if err != nil {
			return "", "", ErrUpstreamUnavailable
		}
		target, e := url.Parse(string(decoded))
		if e != nil || (target.Scheme != "wss" && target.Scheme != "ws") || target.Host == "" {
			return "", "", ErrUpstreamUnavailable
		}
		if password == "" {
			password = u.Query().Get("password")
		}
		return target.String(), password, nil
	}
	return raw, password, nil
}

// Panels differ in padding and alphabet, so accept the shapes the vendor SDK
// itself produces instead of failing on a cosmetic encoding difference.
func decodeSocketBase64(value string) ([]byte, error) {
	value = strings.TrimSpace(value)
	for _, decode := range []func(string) ([]byte, error){
		base64.StdEncoding.DecodeString,
		base64.RawStdEncoding.DecodeString,
		base64.URLEncoding.DecodeString,
		base64.RawURLEncoding.DecodeString,
	} {
		if raw, err := decode(value); err == nil {
			return raw, nil
		}
	}
	return nil, ErrUpstreamUnavailable
}
