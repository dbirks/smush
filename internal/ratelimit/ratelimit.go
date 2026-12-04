// Package ratelimit provides bounded in-memory sliding-window rate limiters.
package ratelimit

import (
	"sync"
	"time"
)

// SlidingLimiter bounds attempts per key over a sliding window. Every Allow
// call records the attempt (allowed or not), so rejected traffic counts against
// the limit as well. Memory is bounded: per-key stored timestamps are capped at
// limit (keeping the most recent limit hits in the window) and the number of
// tracked keys is capped at maxKeys (oldest evicted when full).
type SlidingLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	maxKey int
	hits   map[string][]time.Time
}

// NewSliding returns a SlidingLimiter allowing at most limit attempts per key
// within window, tracking at most maxKeys distinct keys.
func NewSliding(limit int, window time.Duration, maxKeys int) *SlidingLimiter {
	return &SlidingLimiter{
		limit:  limit,
		window: window,
		maxKey: maxKeys,
		hits:   map[string][]time.Time{},
	}
}

// Allow records one attempt for key at now and reports whether it is within
// the limit. Stored timestamps per key are capped at limit (keeping the most
// recent limit attempts in the window) so a single-key flood cannot grow slice
// memory or scan work without bound (RR15-001).
func (l *SlidingLimiter) Allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.limit <= 0 {
		return false
	}
	cutoff := now.Add(-l.window)
	old := l.hits[key]
	recent := old[:0]
	if old == nil {
		recent = make([]time.Time, 0, l.limit)
	}
	for _, t := range old {
		if t.After(cutoff) {
			recent = append(recent, t)
		}
	}
	allowed := len(recent) < l.limit
	if len(old) == 0 && len(l.hits) >= l.maxKey {
		l.evictBounds(cutoff)
	}
	if allowed {
		l.hits[key] = append(recent, now)
	} else {
		// Already at capacity: drop the oldest retained timestamp in place so
		// per-key storage stays bounded at limit while still sliding with the
		// latest rejected attempt.
		copy(recent, recent[1:])
		recent[len(recent)-1] = now
		l.hits[key] = recent
	}
	return allowed
}

// KeyCount reports the number of currently tracked keys.
func (l *SlidingLimiter) KeyCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.hits)
}

// EntryCount reports the number of stored timestamps for key.
func (l *SlidingLimiter) EntryCount(key string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.hits[key])
}

// evictBounds reclaims memory when a new key arrives at the cap: it drops hits
// no longer in the window (removing emptied keys) and, if the map is still
// full, evicts the key with the oldest remaining hit. The caller holds the lock.
func (l *SlidingLimiter) evictBounds(cutoff time.Time) {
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
