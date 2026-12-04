package devices

import (
	"sync"
	"time"
)

// Refresh attempt rate limiting for the unauthenticated /auth/refresh route
// (M3-001). In-memory: the limiters reset on restart.
const (
	// MaxRefreshAttemptsPerIP bounds refresh attempts per client IP per
	// refreshRateWindow; rejected attempts are counted too.
	MaxRefreshAttemptsPerIP = 30
	// refreshRateWindow is the sliding window of the refresh attempt limit.
	refreshRateWindow = 10 * time.Minute
	// refreshLimiterMaxKeys caps the distinct client IPs the limiter tracks
	// (bounded memory); the oldest tracker is evicted when the cap is hit.
	refreshLimiterMaxKeys = 4096
)

// slidingLimiter bounds attempts per key over a sliding window. Every Allow
// call records the attempt (allowed or not), so rejected traffic counts
// against the limit as well. Memory is bounded: hits older than the window are
// dropped and the number of tracked keys is capped (oldest evicted when full).
type slidingLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	maxKey int
	hits   map[string][]time.Time
}

func newSlidingLimiter(limit int, window time.Duration, maxKeys int) *slidingLimiter {
	return &slidingLimiter{limit: limit, window: window, maxKey: maxKeys, hits: map[string][]time.Time{}}
}

// Allow records one attempt for key at now and reports whether it is within
// the limit.
func (l *slidingLimiter) Allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-l.window)
	old := l.hits[key]
	recent := old[:0]
	for _, t := range old {
		if t.After(cutoff) {
			recent = append(recent, t)
		}
	}
	allowed := len(recent) < l.limit
	if len(old) == 0 && len(l.hits) >= l.maxKey {
		l.evictBounds(cutoff)
	}
	l.hits[key] = append(recent, now)
	return allowed
}

// evictBounds reclaims memory when a new key arrives at the cap: it drops hits
// no longer in the window (removing emptied keys) and, if the map is still
// full, evicts the key with the oldest remaining hit. The caller holds the lock.
func (l *slidingLimiter) evictBounds(cutoff time.Time) {
	for k, ts := range l.hits {
		i := 0
		for _, t := range ts {
			if t.After(cutoff) {
				ts[i] = t
				i++
			}
		}
		if i == 0 {
			delete(l.hits, k)
		} else {
			l.hits[k] = ts[:i]
		}
	}
	if len(l.hits) < l.maxKey {
		return
	}
	oldestKey := ""
	var oldest time.Time
	for k, ts := range l.hits {
		if oldestKey == "" || ts[0].Before(oldest) {
			oldestKey, oldest = k, ts[0]
		}
	}
	delete(l.hits, oldestKey)
}
