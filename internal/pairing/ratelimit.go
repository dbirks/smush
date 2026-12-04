package pairing

import (
	"time"

	"github.com/dbirks/smush/internal/ratelimit"
)

// rateLimitMaxKeys caps the distinct client IPs the per-IP enrollment limiter
// tracks (M3-002, bounded memory); the oldest tracker is evicted when the cap
// is hit.
const rateLimitMaxKeys = 4096

type slidingLimiter = ratelimit.SlidingLimiter

func newSlidingLimiter(limit int, window time.Duration, maxKeys int) *slidingLimiter {
	return ratelimit.NewSliding(limit, window, maxKeys)
}
