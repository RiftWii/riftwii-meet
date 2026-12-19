// SPDX-License-Identifier: GPL-3.0-or-later

package meet

import (
	"log/slog"
	"net/netip"
	"time"
)

// limiter is a per-address token bucket. Its table is bounded: when it is
// full of live entries, new addresses are refused (fail closed).
type limiter struct {
	burst float64
	every time.Duration // time to earn one token
	max   int
	m     map[netip.Addr]*bucket

	refused int // new addresses turned away since the last sweep
}

type bucket struct {
	tokens float64
	last   time.Time
}

func newLimiter(burst int, every time.Duration, max int) *limiter {
	return &limiter{burst: float64(burst), every: every, max: max, m: map[netip.Addr]*bucket{}}
}

func (l *limiter) refill(b *bucket, now time.Time) {
	if l.every > 0 {
		b.tokens += float64(now.Sub(b.last)) / float64(l.every)
	}
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	b.last = now
}

func (l *limiter) get(ip netip.Addr, now time.Time) *bucket {
	b := l.m[ip]
	if b == nil {
		if len(l.m) >= l.max {
			l.refused++ // full: fail closed for new addresses, no scan here
			return nil
		}
		b = &bucket{tokens: l.burst, last: now}
		l.m[ip] = b
		return b
	}
	l.refill(b, now)
	return b
}

// allow takes one token for ip, reporting whether one was available.
func (l *limiter) allow(ip netip.Addr, now time.Time) bool {
	b := l.get(ip, now)
	if b == nil || b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// penalize takes extra tokens (never below -burst).
func (l *limiter) penalize(ip netip.Addr, now time.Time, cost float64) {
	if b := l.get(ip, now); b != nil {
		b.tokens -= cost
		if b.tokens < -l.burst {
			b.tokens = -l.burst
		}
	}
}

// sweep drops entries that have refilled completely, and says once if the
// table was full. Call it from the periodic tick only.
func (l *limiter) sweep(now time.Time, log *slog.Logger, name string) {
	if l.refused > 0 {
		log.Warn("limiter table full, refusing new addresses", "limiter", name, "refused", l.refused)
		l.refused = 0
	}
	for ip, b := range l.m {
		l.refill(b, now)
		if b.tokens >= l.burst {
			delete(l.m, ip)
		}
	}
}
