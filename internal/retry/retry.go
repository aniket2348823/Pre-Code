// Package retry provides configurable retry logic with exponential backoff,
// jitter, and circuit-breaker-aware retries for LLM API calls and other
// external service interactions.
//
// Two entry points exist:
//   - Do is the generic form and returns the successful result:
//     resp, err := retry.Do(ctx, policy, func(ctx context.Context) (*Resp, error) { ... })
//   - Execute is the error-only form kept for callers that mutate shared state
//     inside fn.
//
// Both honor ctx cancellation while sleeping, Retry-After hints carried on the
// returned error, and never retry when the context is already done.
package retry

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand" // #nosec G404 — retry jitter only, never used for secrets // nosemgrep: math-random-used
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Errors returned by this package. They are sentinels so callers can branch
// with errors.Is instead of matching strings.
var (
	// ErrNilContext is returned when a nil context is supplied.
	ErrNilContext = errors.New("retry: nil context")
	// ErrNilFunc is returned when a nil operation is supplied.
	ErrNilFunc = errors.New("retry: nil operation")
)

// Policy defines retry behavior.
type Policy struct {
	MaxRetries  int                  `json:"max_retries"`
	BaseDelay   time.Duration        `json:"base_delay"`
	MaxDelay    time.Duration        `json:"max_delay"`
	Multiplier  float64              `json:"multiplier"`
	JitterPct   float64              `json:"jitter_pct"` // 0-1, percentage of jitter
	RetryableFn func(err error) bool `json:"-"`          // custom retryable check
}

// DefaultPolicy returns a sensible default retry policy.
func DefaultPolicy() Policy {
	return Policy{
		MaxRetries: 3,
		BaseDelay:  100 * time.Millisecond,
		MaxDelay:   5 * time.Second,
		Multiplier: 2.0,
		JitterPct:  0.1,
	}
}

// RetryablePolicy retries on any error.
func RetryablePolicy() Policy {
	p := DefaultPolicy()
	p.MaxRetries = 5
	return p
}

// IsRetryable checks if an error should trigger a retry.
//
// Context cancellation and deadline expiry are never retried: retrying would
// only burn the caller's remaining budget.
func (p Policy) IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if p.RetryableFn != nil {
		return p.RetryableFn(err)
	}
	return true // retry all other errors by default
}

// Attempts reports how many total calls a policy allows (1 initial + retries).
func (p Policy) Attempts() int {
	if p.MaxRetries < 0 {
		return 1
	}
	return p.MaxRetries + 1
}

// sanitized returns a copy with values clamped into a usable range so a
// zero-valued or negative policy can never spin without sleeping.
func (p Policy) sanitized() Policy {
	if p.MaxRetries < 0 {
		p.MaxRetries = 0
	}
	if p.BaseDelay < 0 {
		p.BaseDelay = 0
	}
	if p.MaxDelay < 0 {
		p.MaxDelay = 0
	}
	if p.Multiplier < 1 {
		p.Multiplier = 1
	}
	if p.JitterPct < 0 {
		p.JitterPct = 0
	}
	if p.JitterPct > 1 {
		p.JitterPct = 1
	}
	return p
}

// Attempt tracks retry state for a single operation.
type Attempt struct {
	Count     int           `json:"count"`
	LastError error         `json:"-"`
	TotalTime time.Duration `json:"total_time"`
}

// Do runs fn with retry logic and returns its result.
//
// fn receives the same ctx it was given so every attempt can be cancelled. If
// ctx is cancelled before an attempt starts, or while waiting between
// attempts, the returned error wraps context.Canceled/DeadlineExceeded
// (errors.Is keeps working) together with the most recent operation error.
func Do[T any](ctx context.Context, policy Policy, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	if ctx == nil {
		return zero, ErrNilContext
	}
	if fn == nil {
		return zero, ErrNilFunc
	}

	policy = policy.sanitized()
	attempts := policy.Attempts()
	var lastErr error

	for attempt := 0; attempt < attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return zero, wrapCancel(err, lastErr)
		}

		result, err := fn(ctx)
		if err == nil {
			return result, nil
		}
		lastErr = err

		if !policy.IsRetryable(err) {
			return zero, err
		}
		if attempt == attempts-1 {
			break
		}

		delay := policy.delayFor(attempt, err)
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return zero, wrapCancel(ctx.Err(), lastErr)
			case <-timer.C:
			}
		} else if err := ctx.Err(); err != nil {
			return zero, wrapCancel(err, lastErr)
		}
	}

	return zero, lastErr
}

// Execute runs fn with retry logic. Returns the result or final error.
//
// Deprecated: prefer Do, which returns the successful value. Execute is kept
// for workloads that mutate captured state inside fn.
func Execute(ctx context.Context, policy Policy, fn func(ctx context.Context) error) error {
	attempt := &Attempt{}
	start := time.Now()
	_, err := Do(ctx, policy, func(callCtx context.Context) (struct{}, error) {
		attempt.Count++
		attempt.LastError = fn(callCtx)
		attempt.TotalTime = time.Since(start)
		return struct{}{}, attempt.LastError
	})
	attempt.TotalTime = time.Since(start)
	return err
}

// wrapCancel joins the cancellation cause with the last operation error so both
// errors.Is(err, context.Canceled) and errors.Is(err, someOpError) hold.
func wrapCancel(cause, lastErr error) error {
	if lastErr == nil {
		return fmt.Errorf("retry: %w", cause)
	}
	return errors.Join(lastErr, fmt.Errorf("retry: aborted: %w", cause))
}

// ComputeDelay calculates delay with exponential backoff and jitter for a given attempt.
func (p Policy) ComputeDelay(attempt int) time.Duration {
	p = p.sanitized()
	if attempt < 0 {
		attempt = 0
	}
	delay := float64(p.BaseDelay) * math.Pow(p.Multiplier, float64(attempt))
	if p.MaxDelay > 0 && delay > float64(p.MaxDelay) {
		delay = float64(p.MaxDelay)
	}

	// Apply jitter
	if p.JitterPct > 0 && delay > 0 {
		jitter := delay * p.JitterPct
		// #nosec G404 — retry jitter is not security-sensitive
		delay = delay - jitter + rand.Float64()*2*jitter
	}
	if delay < 0 {
		delay = 0
	}

	return time.Duration(delay)
}

// delayFor computes the sleep before the next attempt, honoring any
// Retry-After hint carried by err and never exceeding MaxDelay.
func (p Policy) delayFor(attempt int, err error) time.Duration {
	delay := p.ComputeDelay(attempt)
	if hint, ok := RetryAfterOf(err); ok && hint > delay {
		delay = hint
	}
	if p.MaxDelay > 0 && delay > p.MaxDelay {
		delay = p.MaxDelay
	}
	if delay < 0 {
		return 0
	}
	return delay
}

// RetryAfterError is implemented by errors that carry a server-provided
// backoff hint (for example an LLM provider's HTTP 429 Retry-After header).
type RetryAfterError interface {
	error
	RetryAfter() time.Duration
}

type retryAfterError struct {
	err   error
	after time.Duration
}

func (e *retryAfterError) Error() string { return e.err.Error() }

// Unwrap exposes the wrapped error to errors.Is/As and error unwrapping.
func (e *retryAfterError) Unwrap() error { return e.err }

// RetryAfter reports the server-provided backoff hint.
func (e *retryAfterError) RetryAfter() time.Duration { return e.after }

// WithRetryAfter wraps err so Do/Execute sleep at least d before the next
// attempt. A non-positive d returns err unchanged.
func WithRetryAfter(err error, d time.Duration) error {
	if err == nil || d <= 0 {
		return err
	}
	return &retryAfterError{err: err, after: d}
}

// RetryAfterOf extracts a Retry-After hint from err (walking the unwrap chain).
func RetryAfterOf(err error) (time.Duration, bool) {
	var ra RetryAfterError
	if errors.As(err, &ra) {
		d := ra.RetryAfter()
		if d > 0 {
			return d, true
		}
	}
	return 0, false
}

// ParseRetryAfterHeader parses an HTTP Retry-After value. It accepts both
// forms defined by RFC 9110: delay-seconds and an HTTP-date.
func ParseRetryAfterHeader(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(value); err == nil {
		if secs < 0 {
			return 0, false
		}
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(value); err == nil {
		d := t.Sub(now)
		if d < 0 {
			d = 0
		}
		return d, true
	}
	return 0, false
}

// Stats tracks retry statistics across all operations.
type Stats struct {
	mu            sync.RWMutex
	totalAttempts int64
	totalRetries  int64
	totalSuccess  int64
	totalFailures int64
}

// NewStats creates a new stats tracker.
func NewStats() *Stats {
	return &Stats{}
}

// RecordSuccess records a successful attempt.
func (s *Stats) RecordSuccess(retries int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.totalAttempts += int64(retries + 1)
	s.totalRetries += int64(retries)
	s.totalSuccess++
}

// RecordFailure records a failed operation after all retries.
func (s *Stats) RecordFailure(retries int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.totalAttempts += int64(retries + 1)
	s.totalRetries += int64(retries)
	s.totalFailures++
}

// Summary returns retry statistics.
func (s *Stats) Summary() map[string]interface{} {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var avgRetries float64
	total := s.totalSuccess + s.totalFailures
	if total > 0 {
		avgRetries = float64(s.totalRetries) / float64(total)
	}
	return map[string]interface{}{
		"total_successes": s.totalSuccess,
		"total_failures":  s.totalFailures,
		"total_attempts":  s.totalAttempts,
		"avg_retries":     avgRetries,
	}
}
