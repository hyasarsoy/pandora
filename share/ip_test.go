package chshare

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRemoteIP(t *testing.T) {
	testCases := []struct {
		Name           string
		TrustedProxies []string
		RemoteAddr     string
		XForwardedFor  string
		ExpectedIP     string
	}{
		{
			// Secure default: with no trusted proxies, X-Forwarded-For is
			// ignored and the socket peer is reported.
			Name:       "no header",
			RemoteAddr: "192.168.0.13:1234",
			ExpectedIP: "192.168.0.13",
		},
		{
			// A client cannot spoof its source with X-Forwarded-For when no
			// trusted proxy is configured.
			Name:          "spoofed xff ignored by default",
			RemoteAddr:    "203.0.113.7:5555",
			XForwardedFor: "8.8.8.8",
			ExpectedIP:    "203.0.113.7",
		},
		{
			// Even when the peer happens to be private, an untrusted peer's
			// forwarded header is not honored.
			Name:          "spoofed xff ignored for private peer",
			RemoteAddr:    "192.168.0.13:1234",
			XForwardedFor: "8.8.8.8",
			ExpectedIP:    "192.168.0.13",
		},
		{
			// Peer is a trusted proxy: honor X-Forwarded-For.
			Name:           "trusted proxy honors xff",
			TrustedProxies: []string{"10.0.0.0/8"},
			RemoteAddr:     "10.1.2.3:4444",
			XForwardedFor:  "8.8.8.8",
			ExpectedIP:     "8.8.8.8",
		},
		{
			// Chain of trusted proxies: return the closest address that is not
			// itself a trusted proxy.
			Name:           "trusted proxy chain returns closest untrusted",
			TrustedProxies: []string{"10.0.0.0/8"},
			RemoteAddr:     "10.1.2.3:4444",
			XForwardedFor:  "8.8.8.8, 10.9.9.9",
			ExpectedIP:     "8.8.8.8",
		},
		{
			// A forged inner hop cannot escape the trusted chain: the real
			// client is the closest untrusted address from the right.
			Name:           "forged inner hop does not win",
			TrustedProxies: []string{"10.0.0.0/8"},
			RemoteAddr:     "10.1.2.3:4444",
			XForwardedFor:  "1.1.1.1, 8.8.8.8",
			ExpectedIP:     "8.8.8.8",
		},
		{
			// Single trusted proxy by exact IP.
			Name:           "single trusted proxy ip",
			TrustedProxies: []string{"127.0.0.1"},
			RemoteAddr:     "127.0.0.1:9999",
			XForwardedFor:  "203.0.113.9",
			ExpectedIP:     "203.0.113.9",
		},
		{
			// Trusted proxy with no X-Forwarded-For falls back to the peer.
			Name:           "trusted proxy without xff",
			TrustedProxies: []string{"10.0.0.0/8"},
			RemoteAddr:     "10.1.2.3:4444",
			ExpectedIP:     "10.1.2.3",
		},
		{
			// Every forwarded hop is a trusted proxy: fall back to the peer.
			Name:           "all hops trusted falls back to peer",
			TrustedProxies: []string{"10.0.0.0/8"},
			RemoteAddr:     "10.1.2.3:4444",
			XForwardedFor:  "10.9.9.9, 10.8.8.8",
			ExpectedIP:     "10.1.2.3",
		},
	}
	for _, tc := range testCases {
		tc := tc
		t.Run(tc.Name, func(t *testing.T) {
			require.NoError(t, SetTrustedProxies(tc.TrustedProxies))
			t.Cleanup(func() { _ = SetTrustedProxies(nil) })

			req := httptest.NewRequest("GET", "/", nil)
			req.RemoteAddr = tc.RemoteAddr
			if tc.XForwardedFor != "" {
				req.Header.Set("X-Forwarded-For", tc.XForwardedFor)
			}

			assert.Equal(t, tc.ExpectedIP, RemoteIP(req))
		})
	}
}

func TestSetTrustedProxies(t *testing.T) {
	t.Cleanup(func() { _ = SetTrustedProxies(nil) })

	assert.NoError(t, SetTrustedProxies([]string{"10.0.0.0/8", "192.0.2.1", "  ", "fc00::/7"}))
	assert.Error(t, SetTrustedProxies([]string{"not-an-ip"}))
	assert.Error(t, SetTrustedProxies([]string{"10.0.0.0/33"}))
	assert.NoError(t, SetTrustedProxies(nil))
}

func TestIsHTTPS(t *testing.T) {
	testCases := []struct {
		Name           string
		TrustedProxies []string
		RemoteAddr     string
		TLS            bool
		Proto          string
		Expected       bool
	}{
		{Name: "plain http", RemoteAddr: "192.0.2.1:1234", Expected: false},
		{Name: "tls", RemoteAddr: "192.0.2.1:1234", TLS: true, Expected: true},
		{Name: "header from untrusted peer", RemoteAddr: "192.0.2.1:1234", Proto: "https", Expected: false},
		{Name: "header from trusted proxy", TrustedProxies: []string{"127.0.0.1"}, RemoteAddr: "127.0.0.1:1234", Proto: "https", Expected: true},
		{Name: "first value of a list", TrustedProxies: []string{"127.0.0.1"}, RemoteAddr: "127.0.0.1:1234", Proto: "https, http", Expected: true},
		{Name: "http from trusted proxy", TrustedProxies: []string{"127.0.0.1"}, RemoteAddr: "127.0.0.1:1234", Proto: "http", Expected: false},
	}
	for _, tc := range testCases {
		t.Run(tc.Name, func(t *testing.T) {
			require.NoError(t, SetTrustedProxies(tc.TrustedProxies))
			t.Cleanup(func() { _ = SetTrustedProxies(nil) })
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = tc.RemoteAddr
			if tc.TLS {
				r.TLS = &tls.ConnectionState{}
			}
			if tc.Proto != "" {
				r.Header.Set("X-Forwarded-Proto", tc.Proto)
			}
			assert.Equal(t, tc.Expected, IsHTTPS(r))
		})
	}
}

func TestParseNetworks(t *testing.T) {
	nets, err := ParseNetworks([]string{"10.0.0.0/8", " 192.0.2.7 ", "", "2001:db8::/32", "::1"})
	require.NoError(t, err)
	require.Len(t, nets, 4)

	for ip, want := range map[string]bool{
		"10.1.2.3":        true,
		"192.0.2.7":       true,
		"192.0.2.8":       false,
		"2001:db8::5":     true,
		"::1":             true,
		"127.0.0.1":       false,
		"not-an-ip":       false,
		"::ffff:10.0.0.1": true,
	} {
		assert.Equal(t, want, NetworksContain(nets, ip), ip)
	}

	_, err = ParseNetworks([]string{"10.0.0.0/33"})
	assert.Error(t, err)
	_, err = ParseNetworks([]string{"example.com"})
	assert.Error(t, err)
	assert.False(t, NetworksContain(nil, "10.0.0.1"))
}
