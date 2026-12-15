package pairing

import (
	"crypto/rand"
	"errors"
	"math/big"
	"sync"
	"time"
)

const (
	// codeAlphabet leaves out characters that are easily confused (0, O, 1, l, I).
	codeAlphabet = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	// CodeLength gives 56^12 (about 10^21) possible codes. With the rate
	// limit and the ban list, guessing a code within its lifetime is out of
	// reach.
	CodeLength = 12
	// maxPendingCodes bounds the memory pending codes can take.
	maxPendingCodes = 1000
)

var errTooManyCodes = errors.New("too many pairing codes are waiting to be used, try again later")

// Deposit is what a pairing code stands for: the credentials of one agent and
// where it is installed from.
type Deposit struct {
	ConnectURL  string
	Fingerprint string
	ClientID    string
	Password    string
	// BaseURL is the address of this server the installer was handed out
	// for, without a trailing slash. Release downloads are served from it.
	BaseURL string
}

type entry struct {
	deposit Deposit
	expires time.Time
}

// store keeps pending pairing codes in memory only. Codes are single use: pop
// removes a code in the same step it reads it.
type store struct {
	mu      sync.Mutex
	entries map[string]entry
	now     func() time.Time
}

func newStore() *store {
	return &store{entries: make(map[string]entry), now: time.Now}
}

func (s *store) add(d Deposit, ttl time.Duration) (string, time.Time, error) {
	code, err := newCode()
	if err != nil {
		return "", time.Time{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.purgeExpiredLocked(now)
	if len(s.entries) >= maxPendingCodes {
		return "", time.Time{}, errTooManyCodes
	}
	expires := now.Add(ttl)
	s.entries[code] = entry{deposit: d, expires: expires}
	return code, expires, nil
}

func (s *store) pop(code string) (Deposit, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[code]
	if !ok {
		return Deposit{}, false
	}
	delete(s.entries, code)
	if !s.now().Before(e.expires) {
		return Deposit{}, false
	}
	return e.deposit, true
}

func (s *store) purgeExpiredLocked(now time.Time) {
	for code, e := range s.entries {
		if !now.Before(e.expires) {
			delete(s.entries, code)
		}
	}
}

func newCode() (string, error) {
	max := big.NewInt(int64(len(codeAlphabet)))
	b := make([]byte, CodeLength)
	for i := range b {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		b[i] = codeAlphabet[n.Int64()]
	}
	return string(b), nil
}
