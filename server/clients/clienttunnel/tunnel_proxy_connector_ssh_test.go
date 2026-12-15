package clienttunnel

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/proximile/proxiport/share/logger"
)

type fakeAuthority struct {
	allowed     map[string]bool
	credentials []SSHCredentialRef
	secret      string
	used        []int
}

func (f *fakeAuthority) AuthorizeSSHTerminal(_ context.Context, username, _ string) error {
	if !f.allowed[username] {
		return ErrSSHTerminalForbidden
	}
	return nil
}

func (f *fakeAuthority) ListSSHCredentials(_ context.Context, username, _ string) ([]SSHCredentialRef, error) {
	if !f.allowed[username] {
		return nil, ErrSSHCredentialsForbidden
	}
	return f.credentials, nil
}

func (f *fakeAuthority) GetSSHCredential(_ context.Context, username, _ string, id int, _ string) (*SSHCredential, error) {
	if !f.allowed[username] {
		return nil, ErrSSHCredentialsForbidden
	}
	for _, c := range f.credentials {
		if c.ID == id {
			f.used = append(f.used, id)
			return NewSSHCredential(c, f.secret), nil
		}
	}
	return nil, ErrSSHCredentialNotFound
}

func newSSHTestServer(t *testing.T, authority *fakeAuthority) (*httptest.Server, *SSHTerminalTickets, *TunnelProxyConnectorSSH) {
	t.Helper()
	tickets := NewSSHTerminalTickets()
	tp := &InternalTunnelProxy{
		Tunnel:   &Tunnel{ID: "7"},
		ClientID: "client-1",
		Logger:   logger.NewLogger("ssh-test", logger.LogOutput{File: os.Stdout}, logger.LogLevelError),
		Config: &InternalTunnelProxyConfig{
			GuacdAddress:       "127.0.0.1:1",
			SSHTerminal:        authority,
			SSHTerminalTickets: tickets,
		},
	}
	tc := NewTunnelConnectorSSH(tp)
	srv := httptest.NewServer(tc.InitRouter(mux.NewRouter()))
	t.Cleanup(srv.Close)
	return srv, tickets, tc
}

var sessionField = regexp.MustCompile(`name="session" value="([^"]+)"`)
var tokenField = regexp.MustCompile(`name="token" id="token" value="([^"]+)"`)

func get(t *testing.T, u string) (int, string) {
	t.Helper()
	resp, err := http.Get(u) //nolint:gosec,noctx // test server
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(b)
}

func post(t *testing.T, u string, form url.Values, origin string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, u, strings.NewReader(form.Encode())) //nolint:noctx // test server
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(b)
}

func TestSSHTerminalRequiresTicket(t *testing.T) {
	srv, tickets, _ := newSSHTestServer(t, &fakeAuthority{allowed: map[string]bool{"alice": true}})

	status, _ := get(t, srv.URL+"/")
	assert.Equal(t, http.StatusUnauthorized, status)

	status, _ = get(t, srv.URL+"/?ticket=nonsense")
	assert.Equal(t, http.StatusUnauthorized, status)

	// a ticket for another tunnel or client does not open this one, and is spent
	other, err := tickets.Issue("alice", "client-1", "8")
	require.NoError(t, err)
	status, _ = get(t, srv.URL+"/?ticket="+other)
	assert.Equal(t, http.StatusUnauthorized, status)
	other, err = tickets.Issue("alice", "client-2", "7")
	require.NoError(t, err)
	status, _ = get(t, srv.URL+"/?ticket="+other)
	assert.Equal(t, http.StatusUnauthorized, status)

	ticket, err := tickets.Issue("alice", "client-1", "7")
	require.NoError(t, err)
	status, body := get(t, srv.URL+"/?ticket="+url.QueryEscape(ticket))
	assert.Equal(t, http.StatusOK, status)
	assert.Regexp(t, sessionField, body)

	// single use
	status, _ = get(t, srv.URL+"/?ticket="+url.QueryEscape(ticket))
	assert.Equal(t, http.StatusUnauthorized, status)

	// a session cannot be passed in the query string
	session := sessionField.FindStringSubmatch(body)[1]
	status, _ = get(t, srv.URL+"/?session="+url.QueryEscape(session))
	assert.Equal(t, http.StatusUnauthorized, status)
}

func TestSSHTerminalForbiddenUser(t *testing.T) {
	srv, tickets, _ := newSSHTestServer(t, &fakeAuthority{allowed: map[string]bool{}})
	ticket, err := tickets.Issue("mallory", "client-1", "7")
	require.NoError(t, err)
	status, _ := get(t, srv.URL+"/?ticket="+url.QueryEscape(ticket))
	assert.Equal(t, http.StatusForbidden, status)
}

func TestSSHTerminalFlowWithStoredCredential(t *testing.T) {
	authority := &fakeAuthority{
		allowed:     map[string]bool{"alice": true},
		credentials: []SSHCredentialRef{{ID: 3, Username: "root"}},
		secret:      "-----BEGIN OPENSSH PRIVATE KEY-----\r\nabc\r\n-----END OPENSSH PRIVATE KEY-----",
	}
	srv, tickets, tc := newSSHTestServer(t, authority)

	ticket, err := tickets.Issue("alice", "client-1", "7")
	require.NoError(t, err)
	status, body := get(t, srv.URL+"/?ticket="+url.QueryEscape(ticket))
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, `<option value="3">root</option>`)
	session := sessionField.FindStringSubmatch(body)[1]

	// another origin cannot use the session
	status, _ = post(t, srv.URL+"/createToken", url.Values{"session": {session}, "credential": {"3"}}, "https://evil.example")
	assert.Equal(t, http.StatusForbidden, status)
	assert.Empty(t, authority.used)

	// without the session, nothing works
	status, _ = post(t, srv.URL+"/createToken", url.Values{"credential": {"3"}}, "")
	assert.Equal(t, http.StatusUnauthorized, status)

	status, body = post(t, srv.URL+"/createToken", url.Values{"session": {session}, "credential": {"3"}, "username": {"ignored"}}, srv.URL)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, []int{3}, authority.used)
	assert.Contains(t, body, "root")
	assert.NotContains(t, body, "PRIVATE KEY", "the secret must not reach the browser")
	token := tokenField.FindStringSubmatch(body)[1]

	stored, ok := tc.tokens.take(token)
	require.True(t, ok)
	assert.Equal(t, "root", stored.username)
	assert.Equal(t, "-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n-----END OPENSSH PRIVATE KEY-----\n", stored.privateKey)
	_, ok = tc.tokens.take(token)
	assert.False(t, ok, "a token is used once only")

	// an unknown credential is refused with a message on the form
	status, body = post(t, srv.URL+"/createToken", url.Values{"session": {session}, "credential": {"99"}}, "")
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, "does not exist")

	// the user loses access: the session ends
	authority.allowed["alice"] = false
	status, _ = post(t, srv.URL+"/createToken", url.Values{"session": {session}, "username": {"root"}, "password": {"x"}}, "")
	assert.Equal(t, http.StatusForbidden, status)
	authority.allowed["alice"] = true
	status, _ = post(t, srv.URL+"/", url.Values{"session": {session}}, "")
	assert.Equal(t, http.StatusUnauthorized, status)
}

func TestSSHTerminalWebsocketOrigin(t *testing.T) {
	srv, _, _ := newSSHTestServer(t, &fakeAuthority{})
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/websocket-tunnel?token=x", nil) //nolint:noctx // test server
	require.NoError(t, err)
	req.Header.Set("Origin", "https://evil.example")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	assert.Equal(t, "DENY", resp.Header.Get("X-Frame-Options"))
	assert.Contains(t, resp.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'")
}

func TestExpiringStore(t *testing.T) {
	now := time.Unix(1000, 0)
	s := newExpiringStore[string](time.Minute, 2*time.Minute)
	s.now = func() time.Time { return now }

	key, err := s.add("a")
	require.NoError(t, err)
	assert.Len(t, key, 43)

	now = now.Add(50 * time.Second)
	v, ok := s.get(key)
	assert.True(t, ok)
	assert.Equal(t, "a", v)

	// get extends the idle time, but not past the maximum age
	now = now.Add(50 * time.Second)
	_, ok = s.get(key)
	assert.True(t, ok)
	now = now.Add(50 * time.Second)
	_, ok = s.get(key)
	assert.False(t, ok)

	_, ok = s.get("")
	assert.False(t, ok)

	for i := 0; i < sshStoreMax; i++ {
		_, err = s.add("x")
		require.NoError(t, err)
	}
	_, err = s.add("x")
	assert.ErrorIs(t, err, errStoreFull)
	now = now.Add(2 * time.Minute)
	_, err = s.add("x")
	assert.NoError(t, err, "expired entries make room")
}

func TestSSHTicketExpires(t *testing.T) {
	tickets := NewSSHTerminalTickets()
	now := time.Now()
	tickets.store.now = func() time.Time { return now }
	ticket, err := tickets.Issue("alice", "c", "1")
	require.NoError(t, err)
	now = now.Add(SSHTerminalTicketTTL + time.Second)
	_, ok := tickets.Redeem(ticket, "c", "1")
	assert.False(t, ok)
}

func TestSSHUsernameFromVaultKey(t *testing.T) {
	for key, want := range map[string]string{"ssh:root": "root", "ssh: admin ": "admin", "ssh:": "", "ssh:a b": "", "root": ""} {
		got, ok := SSHUsernameFromVaultKey(key)
		assert.Equal(t, want, got, key)
		assert.Equal(t, want != "", ok, key)
	}
}

func TestNewSSHGuacConfig(t *testing.T) {
	c := newSSHGuacConfig("127.0.0.1", "2222", &sshToken{username: "u", password: "p", fontSize: "100", width: "50"})
	assert.Equal(t, "ssh", c.Protocol)
	assert.Equal(t, "p", c.Parameters["password"])
	assert.Equal(t, "12", c.Parameters["font-size"])
	assert.Equal(t, sshDefaultWidth, c.OptimalScreenWidth)

	c = newSSHGuacConfig("h", "1", &sshToken{username: "u", password: "p", privateKey: "k\n", passphrase: "pp"})
	assert.Empty(t, c.Parameters["password"])
	assert.Equal(t, "k\n", c.Parameters["private-key"])
	assert.Equal(t, "pp", c.Parameters["passphrase"])
}
