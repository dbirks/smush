package devices

import (
	"time"

	"github.com/dbirks/smush/internal/ratelimit"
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

type slidingLimiter = ratelimit.SlidingLimiter

func newSlidingLimiter(limit int, window time.Duration, maxKeys int) *slidingLimiter {
	return ratelimit.NewSliding(limit, window, maxKeys)
}
