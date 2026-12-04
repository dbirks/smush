package ratelimit

import (
	"testing"
	"time"
)

func TestSlidingLimiter(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	t.Run("window slides", func(t *testing.T) {
		l := NewSliding(2, time.Minute, 8)
		now := base
		if !l.Allow("a", now) || !l.Allow("a", now) || l.Allow("a", now) {
			t.Fatal("limit 2 not enforced")
		}
		now = now.Add(31 * time.Second)
		if l.Allow("a", now) {
			t.Fatal("no slot freed yet within window")
		}
		now = now.Add(time.Minute)
		if !l.Allow("a", now) {
			t.Fatal("window should have fully slid")
		}
	})

	t.Run("rejected attempts are recorded", func(t *testing.T) {
		l := NewSliding(2, time.Minute, 8)
		if !l.Allow("x", base) {
			t.Fatal("first should pass")
		}
		t10 := base.Add(10 * time.Second)
		if !l.Allow("x", t10) || l.Allow("x", t10) {
			t.Fatal("second passes, third within window rejected")
		}
		// Even after base leaves the window (base+61s), the rejected attempt at
		// base+10s replaced it and keeps the key blocked.
		if l.Allow("x", base.Add(61*time.Second)) {
			t.Fatal("rejected attempts must count against the window")
		}
	})

	t.Run("bounded key map", func(t *testing.T) {
		l := NewSliding(2, time.Minute, 3)
		for _, k := range []string{"a", "b", "c"} {
			l.Allow(k, base)
		}
		t1 := base.Add(time.Minute + time.Second)
		for _, k := range []string{"d", "e", "f", "g"} {
			l.Allow(k, t1)
		}
		if got := l.KeyCount(); got > 3 {
			t.Fatalf("map not bounded: %d keys", got)
		}
		if !l.Allow("g", t1) || l.Allow("g", t1) {
			t.Fatal("limit not enforced for retained key")
		}
	})

	t.Run("rejected flood bounded per key", func(t *testing.T) {
		const limit = 5
		const window = 10 * time.Minute
		l := NewSliding(limit, window, 8)
		for i := 0; i < limit; i++ {
			if !l.Allow("flood", base) {
				t.Fatalf("seed hit %d should pass", i)
			}
		}
		for i := 0; i < 100000; i++ {
			if l.Allow("flood", base) {
				t.Fatalf("rejected hit %d unexpectedly passed", i)
			}
		}
		if got := l.EntryCount("flood"); got > limit {
			t.Fatalf("stored entries = %d, want <= %d", got, limit)
		}
		if got := cap(l.hits["flood"]); got > limit {
			t.Fatalf("stored slice cap = %d, want <= %d", got, limit)
		}
		if !l.Allow("flood", base.Add(window+time.Second)) {
			t.Fatal("key should be allowed again after window")
		}
	})
}
