// Package ratelimit provides advanced rate limiting with sliding window,
// token bucket, and adaptive algorithms for API endpoint protection.
package ratelimit

import (
	"sync"
	"time"
)

// Algorithm type for rate limiting.
type Algorithm string

const (
	SlidingWindow Algorithm = "sliding_window"
	TokenBucket   Algorithm = "token_bucket"
	FixedWindow   Algorithm = "fixed_window"
)

// defaultMaxBuckets bounds per-key state. Without a bound, one distinct key per
// request (spoofed user IDs, random API keys) grows the map until the 10-minute
// cleanup tick — an unbounded memory amplifier on an unauthenticated path.
const defaultMaxBuckets = 100_000

// Limiter enforces rate limits on requests.
type Limiter struct {
	mu          sync.Mutex
	algorithm   Algorithm
	limit       int
	window      time.Duration
	maxTokens   float64
	refillRate  float64
	buckets     map[string]*windowBucket
	maxBuckets  int
	stopCleanup chan struct{}
	stopOnce    sync.Once
}

// windowBucket tracks requests for a specific key in a window.
type windowBucket struct {
	requests   []time.Time
	tokenCount float64
	lastRefill time.Time
}

// NewLimiter creates a rate limiter.
func NewLimiter(algorithm Algorithm, limit int, window time.Duration) *Limiter {
	if limit < 0 {
		limit = 0
	}
	if window <= 0 {
		window = time.Minute
	}
	l := &Limiter{
		algorithm:   algorithm,
		limit:       limit,
		window:      window,
		maxTokens:   float64(limit),
		refillRate:  float64(limit) / window.Seconds(),
		buckets:     make(map[string]*windowBucket),
		maxBuckets:  defaultMaxBuckets,
		stopCleanup: make(chan struct{}),
	}
	go l.cleanup()
	return l
}

// Window returns the configured window duration.
func (l *Limiter) Window() time.Duration { return l.window }

// Limit returns the configured request limit per window.
func (l *Limiter) Limit() int { return l.limit }

// Algorithm returns the configured algorithm.
func (l *Limiter) Algorithm() Algorithm { return l.algorithm }

// Allow checks if a request is allowed under the rate limit.
func (l *Limiter) Allow() bool {
	return l.AllowKey("global")
}

// AllowKey checks if a request for a specific key is allowed.
func (l *Limiter) AllowKey(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	switch l.algorithm {
	case TokenBucket:
		return l.allowTokenBucket(key)
	case FixedWindow:
		return l.allowFixedWindow(key)
	default:
		return l.allowSlidingWindow(key)
	}
}

func (l *Limiter) allowSlidingWindow(key string) bool {
	bucket := l.getOrCreateBucket(key)
	now := time.Now()
	cutoff := now.Add(-l.window)

	// Remove expired entries
	valid := bucket.requests[:0]
	for _, t := range bucket.requests {
		if t.After(cutoff) {
			valid = append(valid, t)
		}
	}
	bucket.requests = valid

	if len(bucket.requests) >= l.limit {
		return false
	}
	bucket.requests = append(bucket.requests, now)
	return true
}

func (l *Limiter) allowTokenBucket(key string) bool {
	bucket := l.getOrCreateBucket(key)
	now := time.Now()

	// Refill tokens
	elapsed := now.Sub(bucket.lastRefill).Seconds()
	bucket.tokenCount += elapsed * l.refillRate
	if bucket.tokenCount > l.maxTokens {
		bucket.tokenCount = l.maxTokens
	}
	bucket.lastRefill = now

	if bucket.tokenCount < 1 {
		return false
	}
	bucket.tokenCount--
	return true
}

func (l *Limiter) allowFixedWindow(key string) bool {
	bucket := l.getOrCreateBucket(key)
	now := time.Now()
	windowStart := now.Truncate(l.window)

	// Reset if new window
	if bucket.lastRefill.Before(windowStart) {
		bucket.tokenCount = 0
		bucket.lastRefill = windowStart
	}

	if bucket.tokenCount >= float64(l.limit) {
		return false
	}
	bucket.tokenCount++
	return true
}

func (l *Limiter) getOrCreateBucket(key string) *windowBucket {
	bucket, ok := l.buckets[key]
	if !ok {
		if l.maxBuckets > 0 && len(l.buckets) >= l.maxBuckets {
			l.evictStalestBucket()
		}
		var initTokens float64
		if l.algorithm == TokenBucket {
			initTokens = l.maxTokens
		}
		bucket = &windowBucket{
			tokenCount: initTokens,
			lastRefill: time.Now(),
		}
		l.buckets[key] = bucket
	}
	return bucket
}

// evictStalestBucket drops the least recently touched bucket (caller must hold
// the lock). Bounded state, no starvation of existing keys.
func (l *Limiter) evictStalestBucket() {
	var oldestKey string
	var oldest time.Time
	for k, b := range l.buckets {
		if oldestKey == "" || b.lastRefill.Before(oldest) {
			oldestKey = k
			oldest = b.lastRefill
		}
	}
	if oldestKey != "" {
		delete(l.buckets, oldestKey)
	}
}

// Remaining reports how many requests the key has left in the current window.
// It does not consume a token and is safe for headers/metrics.
func (l *Limiter) Remaining(key string) int {
	l.mu.Lock()
	defer l.mu.Unlock()

	bucket, ok := l.buckets[key]
	if !ok {
		return l.limit
	}

	now := time.Now()
	switch l.algorithm {
	case TokenBucket:
		tokens := bucket.tokenCount + now.Sub(bucket.lastRefill).Seconds()*l.refillRate
		if tokens > l.maxTokens {
			tokens = l.maxTokens
		}
		if tokens < 0 {
			return 0
		}
		return int(tokens)
	case FixedWindow:
		if bucket.lastRefill.Before(now.Truncate(l.window)) {
			return l.limit
		}
		remaining := l.limit - int(bucket.tokenCount)
		if remaining < 0 {
			return 0
		}
		return remaining
	default:
		cutoff := now.Add(-l.window)
		used := 0
		for _, t := range bucket.requests {
			if t.After(cutoff) {
				used++
			}
		}
		remaining := l.limit - used
		if remaining < 0 {
			return 0
		}
		return remaining
	}
}

// ResetAt reports when the key's window frees up. For sliding windows this is
// the expiry of the oldest counted request; for fixed windows it is the next
// window boundary; for token buckets it is when one token has refilled.
func (l *Limiter) ResetAt(key string) (time.Time, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	bucket, ok := l.buckets[key]
	if !ok {
		return time.Time{}, false
	}
	now := time.Now()
	switch l.algorithm {
	case TokenBucket:
		if l.refillRate <= 0 {
			return now, true
		}
		missing := 1 - bucket.tokenCount
		if missing <= 0 {
			return now, true
		}
		return now.Add(time.Duration(missing / l.refillRate * float64(time.Second))), true
	case FixedWindow:
		return now.Truncate(l.window).Add(l.window), true
	default:
		if len(bucket.requests) == 0 {
			return now, true
		}
		return bucket.requests[0].Add(l.window), true
	}
}

// Stats returns rate limiter statistics.
func (l *Limiter) Stats() map[string]interface{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return map[string]interface{}{
		"algorithm": string(l.algorithm),
		"limit":     l.limit,
		"window":    l.window.String(),
		"keys":      len(l.buckets),
	}
}

// cleanup removes stale buckets periodically.
func (l *Limiter) cleanup() {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-l.stopCleanup:
			return
		case <-ticker.C:
			l.mu.Lock()
			now := time.Now()
			for k, b := range l.buckets {
				// Remove buckets that haven't been accessed in 1 hour
				if now.Sub(b.lastRefill) > 1*time.Hour {
					delete(l.buckets, k)
				}
			}
			l.mu.Unlock()
		}
	}
}

// Reset clears all rate limit state.
func (l *Limiter) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buckets = make(map[string]*windowBucket)
}

// Stop stops the background cleanup goroutine. Safe to call more than once.
func (l *Limiter) Stop() {
	l.stopOnce.Do(func() {
		close(l.stopCleanup)
	})
}

// ResetKey clears rate limit state for a specific key.
func (l *Limiter) ResetKey(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.buckets, key)
}
