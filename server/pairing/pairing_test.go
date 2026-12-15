package pairing

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeBans struct {
	bad    map[string]int
	banned bool
}

func (f *fakeBans) AddBadAttempt(key string) {
	if f.bad == nil {
		f.bad = map[string]int{}
	}
	f.bad[key]++
}

func (f *fakeBans) IsBanned(string) bool { return f.banned }

func testConfig(t *testing.T) Config {
	t.Helper()
	cfg := Config{Enabled: true}
	require.NoError(t, cfg.ParseAndValidate(t.TempDir()))
	return cfg
}

func testDeposit() Deposit {
	return Deposit{
		ConnectURL:  "https://pandora.example.com:8080",
		Fingerprint: "SHA256:abc",
		ClientID:    "web-01",
		Password:    "secret",
		BaseURL:     "https://pandora.example.com",
	}
}

func newRouter(s *Service, baseURL string) *mux.Router {
	r := mux.NewRouter()
	s.RegisterRoutes(r, baseURL)
	return r
}

func get(t *testing.T, h http.Handler, path, userAgent string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = "192.0.2.10:4321"
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestConfigParseAndValidate(t *testing.T) {
	cfg := Config{Enabled: true}
	require.NoError(t, cfg.ParseAndValidate("/var/lib/proxiport"))
	assert.Equal(t, DefaultCodeTTL, cfg.CodeTTL)
	assert.Equal(t, "/var/lib/proxiport/releases", cfg.ReleasesDir)
	assert.Equal(t, DefaultReleaseRepo, cfg.ReleaseRepo)

	for _, bad := range []Config{
		{Enabled: true, CodeTTL: time.Second},
		{Enabled: true, CodeTTL: 2 * time.Hour},
		{Enabled: true, ReleaseTag: "latest"},
		{Enabled: true, ReleaseRepo: "owner/repo'; rm -rf /"},
	} {
		assert.Error(t, bad.ParseAndValidate("/data"), "%+v", bad)
	}

	disabled := Config{CodeTTL: time.Second}
	assert.NoError(t, disabled.ParseAndValidate(""))
}

func TestCodesAreSingleUseAndExpire(t *testing.T) {
	st := newStore()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	st.now = func() time.Time { return now }

	code, expires, err := st.add(testDeposit(), time.Minute)
	require.NoError(t, err)
	assert.Len(t, code, CodeLength)
	assert.Equal(t, now.Add(time.Minute), expires)
	for _, c := range code {
		assert.Contains(t, codeAlphabet, string(c))
	}

	d, ok := st.pop(code)
	require.True(t, ok)
	assert.Equal(t, "web-01", d.ClientID)
	_, ok = st.pop(code)
	assert.False(t, ok, "a code must not work twice")

	code, _, err = st.add(testDeposit(), time.Minute)
	require.NoError(t, err)
	now = now.Add(time.Minute)
	_, ok = st.pop(code)
	assert.False(t, ok, "an expired code must not work")
}

func TestStoreIsBounded(t *testing.T) {
	st := newStore()
	for i := 0; i < maxPendingCodes; i++ {
		_, _, err := st.add(testDeposit(), time.Minute)
		require.NoError(t, err)
	}
	_, _, err := st.add(testDeposit(), time.Minute)
	assert.ErrorIs(t, err, errTooManyCodes)
}

func TestNormalizeBaseURL(t *testing.T) {
	good := map[string]string{
		"https://pandora.example.com/":    "https://pandora.example.com",
		"https://pandora.example.com:443": "https://pandora.example.com:443",
		"http://192.0.2.1:3000":           "http://192.0.2.1:3000",
		"https://[2001:db8::1]:8443":      "https://[2001:db8::1]:8443",
	}
	for in, want := range good {
		got, err := NormalizeBaseURL(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got)
	}
	for _, bad := range []string{
		"", "ftp://example.com", "https://example.com/path", "https://user:pw@example.com",
		"https://example.com?x=1", "https://exa$(id)mple.com", "https://exa`id`.com", "https://ex\"ample.com",
	} {
		_, err := NormalizeBaseURL(bad)
		assert.Error(t, err, bad)
	}
}

func TestCreateRejectsInvalidDeposits(t *testing.T) {
	s := New(testConfig(t), nil, nil)
	for name, mutate := range map[string]func(*Deposit){
		"empty password":   func(d *Deposit) { d.Password = "" },
		"line break":       func(d *Deposit) { d.Password = "a\nrm -rf /" },
		"carriage return":  func(d *Deposit) { d.ClientID = "a\rb" },
		"invalid base URL": func(d *Deposit) { d.BaseURL = "https://example.com/x" },
		"too long":         func(d *Deposit) { d.Password = strings.Repeat("a", maxFieldLength+1) },
	} {
		d := testDeposit()
		mutate(&d)
		_, err := s.Create(d)
		assert.Error(t, err, name)
	}
}

func TestInstallerFlow(t *testing.T) {
	bans := &fakeBans{}
	s := New(testConfig(t), bans, nil)
	r := newRouter(s, "")

	resp, err := s.Create(testDeposit())
	require.NoError(t, err)
	assert.Equal(t, "curl https://pandora.example.com/pairing/"+resp.PairingCode+" > proxiport-installer.sh\nsudo sh proxiport-installer.sh", resp.Installers.Linux)
	assert.Contains(t, resp.Installers.Windows, `$url="https://pandora.example.com/pairing/`+resp.PairingCode+`"`)

	rec := get(t, r, "/pairing/"+resp.PairingCode, "curl/8.0")
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	assert.Contains(t, rec.Header().Get("Content-Disposition"), "proxiport-installer.sh")
	assert.Contains(t, body, `CLIENT_ID="web-01"`)
	assert.Contains(t, body, `PASSWORD="secret"`)
	assert.Contains(t, body, `CONNECT_URL="https://pandora.example.com:8080"`)
	// No release on this server: the agent comes from the signed GitHub release.
	assert.Contains(t, body, `RELEASE_DOWNLOAD_BASE="https://github.com/hyasarsoy/pandora/releases/download"`)
	assert.Contains(t, body, `RELEASE_VERIFY_SIGNATURE="1"`)
	assert.Contains(t, body, `RELEASE_SIGNER='^https://github\.com/hyasarsoy/pandora/\.github/workflows/release\.yml@`)
	assert.NotContains(t, body, "proximile/proxiport/releases")
	assert.Empty(t, bans.bad)

	rec = get(t, r, "/pairing/"+resp.PairingCode, "curl/8.0")
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, 1, bans.bad["192.0.2.10"], "a used code counts as a bad attempt")
}

func TestWindowsInstaller(t *testing.T) {
	s := New(testConfig(t), nil, nil)
	r := newRouter(s, "")
	d := testDeposit()
	d.Password = "pa`ss\"$env:x"
	resp, err := s.Create(d)
	require.NoError(t, err)

	rec := get(t, r, "/pairing/"+resp.PairingCode, "Mozilla/5.0 (Windows NT; Windows NT 10.0) WindowsPowerShell/5.1")
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, rec.Header().Get("Content-Disposition"), "proxiport-installer.ps1")
	assert.Contains(t, body, "$password = \"pa``ss`\"`$env:x\"")
	assert.Contains(t, body, `$ReleaseDownloadBase = "https://github.com/hyasarsoy/pandora/releases/download"`)
	assert.NotContains(t, body, "proximile/proxiport/releases")
}

func TestBannedAndRateLimited(t *testing.T) {
	bans := &fakeBans{banned: true}
	s := New(testConfig(t), bans, nil)
	r := newRouter(s, "")
	resp, err := s.Create(testDeposit())
	require.NoError(t, err)
	assert.Equal(t, http.StatusTooManyRequests, get(t, r, "/pairing/"+resp.PairingCode, "").Code)

	bans.banned = false
	s.limiter = newLimiter(0, 2)
	assert.Equal(t, http.StatusOK, get(t, r, "/pairing/update", "").Code)
	assert.Equal(t, http.StatusOK, get(t, r, "/pairing/update", "").Code)
	assert.Equal(t, http.StatusTooManyRequests, get(t, r, "/pairing/update", "").Code)
}

func TestShortOrOddCodesAreNotRouted(t *testing.T) {
	s := New(testConfig(t), nil, nil)
	r := newRouter(s, "")
	// mux answers a path with dot segments with a redirect to the clean path.
	for _, p := range []string{"/pairing/abc", "/pairing/abcdefghijk%2F", "/pairing/../etc/passwd"} {
		code := get(t, r, p, "").Code
		assert.True(t, code == http.StatusNotFound || code == http.StatusMovedPermanently, "%s: %d", p, code)
	}
}

// writeRelease puts a release with one asset into the releases directory.
func writeRelease(t *testing.T, dir, tag, asset, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, tag), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, tag, asset), []byte(content), 0o600))
	sum := sha256.Sum256([]byte(content))
	sums := hex.EncodeToString(sum[:]) + "  " + asset + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, tag, checksumsFile), []byte(sums), 0o600))
}

func TestServedReleases(t *testing.T) {
	cfg := testConfig(t)
	s := New(cfg, nil, nil)
	r := newRouter(s, "https://pandora.example.com")

	writeRelease(t, cfg.ReleasesDir, "v0.9.0", "proxiport_0.9.0_linux_x86_64.tar.gz", "old")
	writeRelease(t, cfg.ReleasesDir, "v0.10.0", "proxiport_0.10.0_linux_x86_64.tar.gz", "agent")
	require.NoError(t, os.WriteFile(filepath.Join(cfg.ReleasesDir, "v0.10.0", "secret.txt"), []byte("x"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(cfg.ReleasesDir, "not-a-tag"), 0o750))

	tag, ok := s.servedTag()
	require.True(t, ok)
	assert.Equal(t, "v0.10.0", tag, "v0.10.0 is newer than v0.9.0")

	rec := get(t, r, "/pairing/update", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `RELEASE_DOWNLOAD_BASE="https://pandora.example.com/pairing/releases"`)
	assert.Contains(t, rec.Body.String(), `RELEASE_TAG="v0.10.0"`)
	assert.Contains(t, rec.Body.String(), `RELEASE_VERIFY_SIGNATURE="0"`)

	rec = get(t, r, "/pairing/releases/v0.10.0/proxiport_0.10.0_linux_x86_64.tar.gz", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "agent", rec.Body.String())
	assert.Equal(t, http.StatusOK, get(t, r, "/pairing/releases/v0.10.0/checksums.txt", "").Code)

	for _, p := range []string{
		"/pairing/releases/v0.10.0/secret.txt",
		"/pairing/releases/v0.10.0/checksums.txt.sig",
		"/pairing/releases/not-a-tag/checksums.txt",
		"/pairing/releases/v9.9.9/checksums.txt",
	} {
		assert.Equal(t, http.StatusNotFound, get(t, r, p, "").Code, p)
	}

	rec = get(t, r, "/pairing/releases/v0.10.0/..%2F..%2Fetc", "")
	assert.NotEqual(t, http.StatusOK, rec.Code)

	// A link is not served, even when checksums.txt lists it.
	writeRelease(t, cfg.ReleasesDir, "v0.11.0", "link.tar.gz", "x")
	require.NoError(t, os.Remove(filepath.Join(cfg.ReleasesDir, "v0.11.0", "link.tar.gz")))
	require.NoError(t, os.Symlink("/etc/hostname", filepath.Join(cfg.ReleasesDir, "v0.11.0", "link.tar.gz")))
	assert.Equal(t, http.StatusNotFound, get(t, r, "/pairing/releases/v0.11.0/link.tar.gz", "").Code)

	// A pinned release_tag wins over the newest one.
	s.cfg.ReleaseTag = "v0.9.0"
	tag, ok = s.servedTag()
	require.True(t, ok)
	assert.Equal(t, "v0.9.0", tag)
}

func TestScriptsUseTheRequestHostWithoutBaseURL(t *testing.T) {
	s := New(testConfig(t), nil, nil)
	r := newRouter(s, "")
	cfgDir := s.cfg.ReleasesDir
	writeRelease(t, cfgDir, "v1.0.0", "a.tar.gz", "a")

	req := httptest.NewRequest(http.MethodGet, "/pairing/update", nil)
	req.Host = "pandora.internal:3000"
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `RELEASE_DOWNLOAD_BASE="http://pandora.internal:3000/pairing/releases"`)

	req = httptest.NewRequest(http.MethodGet, "/pairing/update", nil)
	req.Host = "evil$(id).example.com"
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestEscapeShell(t *testing.T) {
	assert.Equal(t, `a\\b\`+"`"+`c\"d\$e`, escapeShell("a\\b`c\"d$e"))
	assert.Equal(t, "a``b`\"c`$d`“e", escapePowerShell("a`b\"c$d“e"))
}

// TestRenderedValuesStayLiteral runs the variable part of a rendered Linux
// installer in a shell and checks that hostile values come out unchanged.
func TestRenderedValuesStayLiteral(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	hostile := "p\"; touch /tmp/pwned; \"`id`$(id)${HOME}\\"
	d := testDeposit()
	d.Password = hostile
	d.ClientID = "id'$(id)'"
	body, err := renderInstaller(osLinux, d, releaseSource{DownloadBase: "https://x", Repo: "o/r", Signer: releaseSigner("o/r"), VerifySignature: "1"})
	require.NoError(t, err)

	start := strings.Index(string(body), "## BEGINNING of rendered template templates/linux/installer_vars.sh")
	end := strings.Index(string(body), "## END of rendered template templates/linux/release_vars.sh")
	require.True(t, start >= 0 && end > start)
	vars := string(body[start:end])

	out, err := exec.Command("sh", "-c", vars+"\nprintf '%s\\n%s\\n%s\\n' \"$PASSWORD\" \"$CLIENT_ID\" \"$RELEASE_SIGNER\"").Output() // #nosec G204 -- test input
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	require.Len(t, lines, 3)
	assert.Equal(t, hostile, lines[0])
	assert.Equal(t, d.ClientID, lines[1])
	assert.Equal(t, releaseSigner("o/r"), lines[2])
}

func TestRenderedLinuxScriptsParse(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	src := releaseSource{DownloadBase: "https://x/pairing/releases", Tag: "v1.0.0", Repo: "o/r", Signer: releaseSigner("o/r"), VerifySignature: "0"}
	installer, err := renderInstaller(osLinux, testDeposit(), src)
	require.NoError(t, err)
	update, err := renderUpdate(osLinux, src)
	require.NoError(t, err)
	uninstall, err := renderUninstall(osLinux)
	require.NoError(t, err)
	for name, body := range map[string][]byte{"installer": installer, "update": update, "uninstall": uninstall} {
		cmd := exec.Command("sh", "-n")
		cmd.Stdin = strings.NewReader(string(body))
		out, err := cmd.CombinedOutput()
		assert.NoError(t, err, "%s: %s", name, out)
	}
}

func TestLimiterIsBounded(t *testing.T) {
	l := newLimiter(1, 1)
	for i := 0; i < maxVisitors+10; i++ {
		l.allow(strings.Repeat("x", i%50) + string(rune('a'+i%26)) + time.Duration(i).String())
	}
	assert.LessOrEqual(t, len(l.buckets), maxVisitors)
}
