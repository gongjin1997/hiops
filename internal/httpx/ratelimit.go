package httpx

import (
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type tokenBucket struct {
	tokens     float64
	lastRefill time.Time
}

// RateLimiter is an in-process per-key token-bucket rate limiter for API protection (P5-01).
type RateLimiter struct {
	mu      sync.Mutex
	rate    float64 // tokens per second
	burst   float64
	buckets map[string]*tokenBucket
	now     func() time.Time
}

// NewRateLimiter creates a token-bucket rate limiter permitting ratePerSecond requests
// with a maximum burst capacity.
func NewRateLimiter(ratePerSecond float64, burst int) *RateLimiter {
	if ratePerSecond <= 0 {
		ratePerSecond = 20
	}
	if burst < 1 {
		burst = int(math.Ceil(ratePerSecond))
	}
	return &RateLimiter{
		rate:    ratePerSecond,
		burst:   float64(burst),
		buckets: make(map[string]*tokenBucket),
		now:     time.Now,
	}
}

// WithClock overrides the clock function (intended for deterministic tests).
func (rl *RateLimiter) WithClock(fn func() time.Time) *RateLimiter {
	if fn != nil {
		rl.now = fn
	}
	return rl
}

// Allow checks and consumes one token for key, returning (allowed, retryAfterSeconds).
func (rl *RateLimiter) Allow(key string) (bool, int) {
	if rl == nil {
		return true, 0
	}
	now := rl.now()
	rl.mu.Lock()
	defer rl.mu.Unlock()

	if len(rl.buckets) > 10000 {
		cutoff := now.Add(-15 * time.Minute)
		for k, b := range rl.buckets {
			if b.lastRefill.Before(cutoff) {
				delete(rl.buckets, k)
			}
		}
	}
	b, ok := rl.buckets[key]
	if !ok {
		b = &tokenBucket{tokens: rl.burst, lastRefill: now}
		rl.buckets[key] = b
	} else {
		elapsed := now.Sub(b.lastRefill).Seconds()
		if elapsed > 0 {
			b.tokens = math.Min(rl.burst, b.tokens+elapsed*rl.rate)
			b.lastRefill = now
		}
	}
	if b.tokens >= 1 {
		b.tokens -= 1
		return true, 0
	}
	waitSec := int(math.Ceil((1 - b.tokens) / rl.rate))
	if waitSec < 1 {
		waitSec = 1
	}
	return false, waitSec
}

// ClientIPKey extracts a normalized client host key from r.RemoteAddr.
func ClientIPKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil || host == "" {
		return strings.TrimSpace(r.RemoteAddr)
	}
	return host
}

// Middleware wraps next with per-key rate limiting, emitting 429 RATE_LIMITED + Retry-After on excess.
func (rl *RateLimiter) Middleware(keyFn func(*http.Request) string, next http.HandlerFunc) http.HandlerFunc {
	if keyFn == nil {
		keyFn = ClientIPKey
	}
	return func(w http.ResponseWriter, r *http.Request) {
		allowed, retryAfter := rl.Allow(keyFn(r))
		if !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
			FailCode(w, http.StatusTooManyRequests, ErrCodeRateLimited, "请求过于频繁，请稍后重试", map[string]any{"retryAfterSeconds": retryAfter})
			return
		}
		next(w, r)
	}
}
