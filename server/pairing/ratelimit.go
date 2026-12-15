package pairing

import (
	"sync"
	"time"
)

// maxVisitors bounds the number of tracked IP addresses. When it is reached,
// idle entries are dropped first, then the whole table.
const maxVisitors = 4096

type bucket struct {
	tokens float64
	last   time.Time
}

// limiter is a token bucket per IP address for the routes that need no login.
type limiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	rate    float64
	burst   float64
	now     func() time.Time
}

func newLimiter(ratePerSec, burst float64) *limiter {
	return &limiter{buckets: make(map[string]*bucket), rate: ratePerSec, burst: burst, now: time.Now}
}

func (l *limiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= maxVisitors {
			l.dropIdleLocked(now)
		}
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rate)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// dropIdleLocked removes the buckets that are full again: forgetting them
// changes nothing. If none is, the table is cleared to stay bounded.
func (l *limiter) dropIdleLocked(now time.Time) {
	for k, b := range l.buckets {
		if b.tokens+now.Sub(b.last).Seconds()*l.rate >= l.burst {
			delete(l.buckets, k)
		}
	}
	if len(l.buckets) >= maxVisitors {
		l.buckets = make(map[string]*bucket)
	}
}
