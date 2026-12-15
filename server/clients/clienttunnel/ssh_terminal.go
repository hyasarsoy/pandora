package clienttunnel

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"time"
)

// SSHCredentialKeyPrefix marks a vault entry as a credential for the browser
// based ssh terminal. The key of such an entry is "ssh:<username>", for example
// "ssh:root".
const SSHCredentialKeyPrefix = "ssh:"

const (
	// SSHTerminalTicketTTL is the time the browser has to open the terminal
	// page after the web UI asked for a ticket.
	SSHTerminalTicketTTL = time.Minute
	// sshSessionIdleTTL and sshSessionMaxTTL bound the page session the
	// terminal pages carry between requests: it ends after this much time
	// without a request, and at the latest this long after it began.
	sshSessionIdleTTL = 30 * time.Minute
	sshSessionMaxTTL  = 8 * time.Hour
	// sshTokenTTL is the time the browser has to open the websocket after the
	// connection form has been sent.
	sshTokenTTL = time.Minute
	// sshStoreMax bounds each store, so a flood of requests cannot grow them
	// without limit.
	sshStoreMax = 1000
)

var (
	// ErrSSHTerminalForbidden is returned if the user may not open a terminal on the client.
	ErrSSHTerminalForbidden = errors.New("not allowed to open a terminal on this client")
	// ErrSSHCredentialsForbidden is returned if the user may not use stored credentials.
	ErrSSHCredentialsForbidden = errors.New("not allowed to use stored credentials")
	// ErrSSHCredentialsVaultLocked is returned if the vault is locked or not initialized.
	ErrSSHCredentialsVaultLocked = errors.New("vault is locked")
	// ErrSSHCredentialNotFound is returned if there is no such credential for the client.
	ErrSSHCredentialNotFound = errors.New("stored credential not found")
	// errStoreFull is returned when a store holds sshStoreMax live entries.
	errStoreFull = errors.New("too many pending terminal sessions, try again later")
)

// SSHCredentialRef identifies a stored credential without its secret.
type SSHCredentialRef struct {
	ID       int
	Username string
	// Global is true for a credential that is not bound to a single client.
	Global bool
}

// SSHCredential is a stored credential including its secret.
type SSHCredential struct {
	SSHCredentialRef
	Password   string
	PrivateKey string
}

// SSHTerminalAuthority checks, on every step of the terminal, that the user
// the terminal was opened for may still use it, and gives it access to the
// credentials stored in the vault. The server's API listener implements it.
type SSHTerminalAuthority interface {
	// AuthorizeSSHTerminal returns nil if the user may open tunnels to the client.
	AuthorizeSSHTerminal(ctx context.Context, username, clientID string) error
	ListSSHCredentials(ctx context.Context, username, clientID string) ([]SSHCredentialRef, error)
	GetSSHCredential(ctx context.Context, username, clientID string, id int, remoteIP string) (*SSHCredential, error)
}

// SSHUsernameFromVaultKey returns the username of a vault key like "ssh:root".
func SSHUsernameFromVaultKey(key string) (string, bool) {
	if !strings.HasPrefix(key, SSHCredentialKeyPrefix) {
		return "", false
	}
	username := strings.TrimSpace(strings.TrimPrefix(key, SSHCredentialKeyPrefix))
	if username == "" || strings.ContainsAny(username, " \t\r\n") {
		return "", false
	}
	return username, true
}

// IsSSHPrivateKey tells a private key in PEM format from a password.
func IsSSHPrivateKey(secret string) bool {
	s := strings.TrimSpace(secret)
	return strings.HasPrefix(s, "-----BEGIN ") && strings.Contains(s, "PRIVATE KEY-----")
}

// NewSSHCredential builds a credential from a decrypted vault value.
func NewSSHCredential(ref SSHCredentialRef, secret string) *SSHCredential {
	c := &SSHCredential{SSHCredentialRef: ref}
	if IsSSHPrivateKey(secret) {
		c.PrivateKey = normalizePrivateKey(secret)
	} else {
		c.Password = secret
	}
	return c
}

// normalizePrivateKey ends the key with the newline guacd expects after its last line.
func normalizePrivateKey(key string) string {
	return strings.TrimSpace(strings.ReplaceAll(key, "\r\n", "\n")) + "\n"
}

// newSecret returns 32 random bytes, URL-safe encoded.
func newSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

type storeEntry[T any] struct {
	value   T
	created time.Time
	used    time.Time
}

// expiringStore keeps values under random keys for a limited time.
// idle is the time an entry lives after its last use; max, if not zero, the
// time it lives at most.
type expiringStore[T any] struct {
	mu      sync.Mutex
	entries map[string]*storeEntry[T]
	idle    time.Duration
	max     time.Duration
	now     func() time.Time
}

func newExpiringStore[T any](idle, maxAge time.Duration) *expiringStore[T] {
	return &expiringStore[T]{entries: map[string]*storeEntry[T]{}, idle: idle, max: maxAge, now: time.Now}
}

func (s *expiringStore[T]) add(value T) (string, error) {
	key, err := newSecret()
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeExpired()
	if len(s.entries) >= sshStoreMax {
		return "", errStoreFull
	}
	now := s.now()
	s.entries[key] = &storeEntry[T]{value: value, created: now, used: now}
	return key, nil
}

// take returns the value and removes it, so it can be used once only.
func (s *expiringStore[T]) take(key string) (T, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeExpired()
	e, ok := s.entries[key]
	if !ok || key == "" {
		var zero T
		return zero, false
	}
	delete(s.entries, key)
	return e.value, true
}

// get returns the value and extends its life by the idle time.
func (s *expiringStore[T]) get(key string) (T, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeExpired()
	e, ok := s.entries[key]
	if !ok || key == "" {
		var zero T
		return zero, false
	}
	e.used = s.now()
	return e.value, true
}

func (s *expiringStore[T]) removeExpired() {
	now := s.now()
	for key, e := range s.entries {
		if now.Sub(e.used) > s.idle || (s.max > 0 && now.Sub(e.created) > s.max) {
			delete(s.entries, key)
		}
	}
}

type sshTicket struct {
	username string
	clientID string
	tunnelID string
}

// SSHTerminalTickets hands out the single-use tickets that open the terminal
// page of a tunnel for a signed-in user. The API issues a ticket to a user who
// may open tunnels to the client; the tunnel proxy redeems it. A ticket is bound
// to the user, the client and the tunnel, and lives for SSHTerminalTicketTTL.
type SSHTerminalTickets struct {
	store *expiringStore[sshTicket]
}

func NewSSHTerminalTickets() *SSHTerminalTickets {
	return &SSHTerminalTickets{store: newExpiringStore[sshTicket](SSHTerminalTicketTTL, SSHTerminalTicketTTL)}
}

// Issue returns a new ticket for the user to open the terminal of the tunnel.
func (t *SSHTerminalTickets) Issue(username, clientID, tunnelID string) (string, error) {
	return t.store.add(sshTicket{username: username, clientID: clientID, tunnelID: tunnelID})
}

// Redeem returns the user a ticket was issued to, if it is valid for the client
// and the tunnel. A ticket can be redeemed once only, whatever the result.
func (t *SSHTerminalTickets) Redeem(ticket, clientID, tunnelID string) (string, bool) {
	v, ok := t.store.take(ticket)
	if !ok || v.clientID != clientID || v.tunnelID != tunnelID || v.username == "" {
		return "", false
	}
	return v.username, true
}

// sshToken transports the connection parameters from the form request to the websocket request.
type sshToken struct {
	username   string
	password   string
	privateKey string
	passphrase string
	width      string
	height     string
	fontSize   string
}
