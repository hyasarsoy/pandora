package chserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/proximile/proxiport/server/chconfig"
	"github.com/proximile/proxiport/server/pairing"
	chshare "github.com/proximile/proxiport/share"
)

func TestAllowedNetworksMiddleware(t *testing.T) {
	newListener := func(allowed []string, withPairing bool) *APIListener {
		cfg := &chconfig.Config{}
		nets, err := chshare.ParseNetworks(allowed)
		require.NoError(t, err)
		cfg.API.AllowedNetworksParsed = nets
		al := &APIListener{Server: &Server{config: cfg}}
		al.Logger = testLog
		if withPairing {
			pcfg := pairing.Config{Enabled: true}
			require.NoError(t, pcfg.ParseAndValidate(t.TempDir()))
			al.pairingService = pairing.New(pcfg, nil, nil)
		}
		return al
	}
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	do := func(al *APIListener, method, path, remote string) int {
		req := httptest.NewRequest(method, path, nil)
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		al.allowedNetworksMiddleware(ok).ServeHTTP(rec, req)
		return rec.Code
	}

	open := newListener(nil, true)
	assert.Equal(t, http.StatusOK, do(open, http.MethodGet, "/api/v1/status", "203.0.113.9:1000"), "no list, no restriction")

	al := newListener([]string{"10.0.0.0/8", "192.0.2.7"}, true)
	assert.Equal(t, http.StatusOK, do(al, http.MethodGet, "/api/v1/status", "10.1.2.3:1000"))
	assert.Equal(t, http.StatusOK, do(al, http.MethodPost, "/api/v1/login", "192.0.2.7:1000"))
	assert.Equal(t, http.StatusForbidden, do(al, http.MethodPost, "/api/v1/login", "203.0.113.9:1000"))
	assert.Equal(t, http.StatusForbidden, do(al, http.MethodGet, "/", "203.0.113.9:1000"))
	assert.Equal(t, http.StatusForbidden, do(al, http.MethodPost, "/api/v1/pairing", "203.0.113.9:1000"), "creating a code needs the allowed networks")

	// The machines being paired fetch their scripts from anywhere.
	assert.Equal(t, http.StatusOK, do(al, http.MethodGet, "/pairing/abcdefghijkm", "203.0.113.9:1000"))
	assert.Equal(t, http.StatusOK, do(al, http.MethodGet, "/pairing/releases/v1.0.0/checksums.txt", "203.0.113.9:1000"))
	assert.Equal(t, http.StatusForbidden, do(al, http.MethodPost, "/pairing/abcdefghijkm", "203.0.113.9:1000"))
	assert.Equal(t, http.StatusForbidden, do(al, http.MethodGet, "/pairing/../api/v1/status", "203.0.113.9:1000"))
	assert.Equal(t, http.StatusForbidden, do(al, http.MethodGet, "/pairingx", "203.0.113.9:1000"))

	// Without the built-in service there is nothing to exempt.
	noPairing := newListener([]string{"10.0.0.0/8"}, false)
	assert.Equal(t, http.StatusForbidden, do(noPairing, http.MethodGet, "/pairing/abcdefghijkm", "203.0.113.9:1000"))

	// X-Forwarded-For only counts from a trusted proxy.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	req.RemoteAddr = "203.0.113.9:1000"
	req.Header.Set("X-Forwarded-For", "10.1.2.3")
	rec := httptest.NewRecorder()
	al.allowedNetworksMiddleware(ok).ServeHTTP(rec, req)
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

// HSTS is only sent over HTTPS; X-Forwarded-Proto counts from a trusted proxy only.
func TestSecurityHeadersHSTS(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {})
	hsts := func(remote, proto string) string {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = remote
		if proto != "" {
			req.Header.Set("X-Forwarded-Proto", proto)
		}
		rec := httptest.NewRecorder()
		securityHeadersMiddleware(ok).ServeHTTP(rec, req)
		return rec.Header().Get("Strict-Transport-Security")
	}
	require.NoError(t, chshare.SetTrustedProxies([]string{"127.0.0.1"}))
	t.Cleanup(func() { _ = chshare.SetTrustedProxies(nil) })

	assert.Empty(t, hsts("203.0.113.9:1000", ""))
	assert.Empty(t, hsts("203.0.113.9:1000", "https"), "a client cannot claim https")
	assert.NotEmpty(t, hsts("127.0.0.1:1000", "https"))
}
