package resilience

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"math"
	"time"

	"github.com/inxpired/hexago-runtime/errcat"
)

// Default retry tunables. Constructor [NewRetry] applies these when
// the corresponding [RetryConfig] field is the zero value.
const (
	// DefaultMaxAttempts — total attempts including the first call.
	// 3 attempts (initial + 2 retries) covers transient blips
	// without spending excessive caller-budget on a genuinely-sick
	// peer.
	DefaultMaxAttempts = 3
	// DefaultBaseBackoff — first attempt's backoff. 100ms is the
	// usual "small enough to not feel slow, large enough to give the
	// peer breathing room" baseline.
	DefaultBaseBackoff = 100 * time.Millisecond
	// DefaultBackoffFactor — exponential multiplier per attempt.
	// 2.0 is the conventional doubling.
	DefaultBackoffFactor = 2.0
	// DefaultBackoffCap — maximum single backoff. 2s caps the
	// exponential ramp so a 5+ attempt retry doesn't sleep 16+s.
	DefaultBackoffCap = 2 * time.Second
)

// ErrInvalidRetryConfig is returned by [NewRetry] when any supplied
// [RetryConfig] field is structurally invalid. Fail-loud at
// construct time matches [NewBreaker]'s discipline.
var ErrInvalidRetryConfig = errcat.New("resilience: invalid RetryConfig", errcat.BadRequest)

// RetryConfig configures the bounded-retry helper. As with
// [BreakerConfig], a zero field selects its documented default
// ([NewRetry] fills it); a negative field is rejected.
type RetryConfig struct {
	// MaxAttempts — total attempts including the first call.
	// Default [DefaultMaxAttempts] (3). 1 means "no retries"
	// (still useful for the timeout / classification wrapper).
	// Validates >= 1; values < 0 fail at construct time.
	MaxAttempts int
	// BaseBackoff — first backoff. Default [DefaultBaseBackoff]
	// (100ms). Zero selects the default; negative is rejected.
	BaseBackoff time.Duration
	// BackoffFactor — exponential multiplier per attempt. Default
	// [DefaultBackoffFactor] (2.0). Must be ≥ 1.0; lower values
	// decay backoff (rare; fail-loud rejected).
	BackoffFactor float64
	// BackoffCap — maximum single backoff. Default
	// [DefaultBackoffCap] (2s). Caps the exponential ramp so a
	// 5-attempt retry doesn't sleep 16+s on attempt 5. Zero selects
	// the default; negative is rejected; the result must be
	// ≥ BaseBackoff (after defaults applied).
	BackoffCap time.Duration
	// Retryable classifies an error as retry-eligible. nil →
	// [DefaultRetryable]. Operators override for stricter
	// classification (e.g., only retry codes.Unavailable from gRPC).
	Retryable func(error) bool
}

// Retry executes a function with bounded retries + exponential
// backoff with full jitter. Concurrent-safe; one shared instance
// per call site is fine — Retry holds no mutable state across
// calls.
type Retry struct {
	maxAttempts   int
	baseBackoff   time.Duration
	backoffFactor float64
	backoffCap    time.Duration
	retryable     func(error) bool

	// sleep is invoked between attempts, ctx-aware: it must return
	// ctx.Err() if ctx is cancelled mid-sleep, nil otherwise.
	// Production wires defaultSleep (time.NewTimer + select);
	// tests inject deterministic helpers.
	sleep func(ctx context.Context, d time.Duration) error
	// jitter returns a value in [0.0, 1.0) used to scale the
	// computed backoff. Defaults to a crypto/rand-backed source;
	// tests can inject deterministic values.
	jitter func() float64
}

// DefaultRetryable is the default classifier: returns false for
// [ErrBreakerOpen] (peer is explicitly sick — retry won't help and
// would trip more breakers downstream), [context.DeadlineExceeded]
// + [context.Canceled] (caller's budget is gone), errBodyNotRetryable
// (request body cannot be replayed — retrying would require
// re-reading a stream that has already been consumed, so the second
// attempt would always fail; the HTTP transport surfaces the first
// attempt's outcome instead), and errMethodNotRetryable (the request
// method is not idempotent and the caller did not opt in via an
// Idempotency-Key header — retrying risks double-executing the
// mutation at the peer; see issue #4002). Everything else is
// retryable.
//
// Operators override this when the call shape needs stricter
// classification — e.g., for gRPC "only retry codes.Unavailable;
// codes.InvalidArgument means the request is malformed and won't
// succeed on retry". Pass that custom classifier via
// [RetryConfig.Retryable].
//
// Composes with [Breaker]: a Breaker-wrapped call site that returns
// [ErrBreakerOpen] when the breaker is open will NOT be retried by
// the default classifier — the retry budget should be spent on
// genuinely transient failures, not on calls fail-fast'd by an
// already-tripped breaker.
func DefaultRetryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrBreakerOpen) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	// errBodyNotRetryable is returned by the HTTP transport when a
	// request has a non-replayable body (no GetBody) and a retry
	// would be attempted. Retrying is futile — the body has already
	// been consumed. The transport surfaces the first attempt's
	// outcome; this classifier ensures the retry loop stops
	// immediately rather than sleeping and re-checking.
	if errors.Is(err, errBodyNotRetryable) {
		return false
	}
	// errMethodNotRetryable is returned by the HTTP transport when
	// attempt >= 2 would replay a non-idempotent method (POST/PATCH)
	// without an Idempotency-Key opt-in. Retrying risks the peer
	// executing the mutation twice; the transport surfaces the first
	// attempt's outcome instead (issue #4002).
	if errors.Is(err, errMethodNotRetryable) {
		return false
	}
	return true
}

// NewRetry constructs a [Retry] from cfg. Empty fields fill from
// documented defaults. Returns [ErrInvalidRetryConfig] on
// structurally invalid input (negative MaxAttempts, BackoffFactor
// < 1.0, etc.) — fail-loud at construct time.
//
// Example (production wiring):
//
//	billingRetry, err := resilience.NewRetry(resilience.RetryConfig{
//	    MaxAttempts:   3,
//	    BaseBackoff:   100 * time.Millisecond,
//	    BackoffFactor: 2.0,
//	    BackoffCap:    2 * time.Second,
//	})
//	if err != nil {
//	    log.Fatalf("retry config: %v", err)
//	}
//	err = billingRetry.Do(ctx, func(ctx context.Context) error {
//	    return callBilling(ctx, ...)
//	})
func NewRetry(cfg RetryConfig) (*Retry, error) {
	if cfg.MaxAttempts < 0 {
		return nil, ErrInvalidRetryConfig
	}
	if cfg.BaseBackoff < 0 {
		return nil, ErrInvalidRetryConfig
	}
	if cfg.BackoffCap < 0 {
		return nil, ErrInvalidRetryConfig
	}
	// BackoffFactor < 1.0 (other than zero, which falls through to
	// default) decays backoff — almost certainly a misconfig.
	if cfg.BackoffFactor != 0 && cfg.BackoffFactor < 1.0 {
		return nil, ErrInvalidRetryConfig
	}
	maxAttempts := cfg.MaxAttempts
	if maxAttempts == 0 {
		maxAttempts = DefaultMaxAttempts
	}
	base := cfg.BaseBackoff
	if base == 0 {
		base = DefaultBaseBackoff
	}
	factor := cfg.BackoffFactor
	if factor == 0 {
		factor = DefaultBackoffFactor
	}
	backoffCap := cfg.BackoffCap
	if backoffCap == 0 {
		backoffCap = DefaultBackoffCap
	}
	if backoffCap < base {
		// A cap below the base would mean the first sleep is
		// already truncated — the cap exists to bound LATER
		// attempts, not throttle the first.
		return nil, ErrInvalidRetryConfig
	}
	classifier := cfg.Retryable
	if classifier == nil {
		classifier = DefaultRetryable
	}
	return &Retry{
		maxAttempts:   maxAttempts,
		baseBackoff:   base,
		backoffFactor: factor,
		backoffCap:    backoffCap,
		retryable:     classifier,
		sleep:         defaultSleep,
		jitter:        cryptoJitter,
	}, nil
}

// Do executes fn with bounded retries + exponential backoff. ctx is
// honored for cancellation between attempts. When ctx's deadline leaves no
// more time than the next backoff, Do returns the last error immediately
// without sleeping further; and no retry starts once the deadline has
// passed, even in the window where ctx.Err() is still nil because the
// context's timer has not fired yet (#5632). The first attempt runs
// whenever ctx.Err() is nil.
//
// Backoff uses crypto/rand for jitter, NOT math/rand — global-seed
// state is footgun-prone in tests + concurrent code. Each attempt's
// sleep is `random in [0, current_backoff)` — "full jitter" per AWS
// Architecture Blog (best balance of latency + thundering-herd
// avoidance).
//
// Returns the LAST error from fn — callers can errors.Is / .As
// against it as if fn had been called once. Errors are NOT
// aggregated (no errors.Join wrap); the simpler API matches typical
// retry-helper conventions in the Go ecosystem.
//
// fn receives the same ctx Do received — it's the caller's
// responsibility to honor ctx inside fn (e.g., pass it to the
// underlying RPC).
func (r *Retry) Do(ctx context.Context, fn func(context.Context) error) error {
	if fn == nil {
		return ErrInvalidRetryConfig
	}
	var lastErr error
	for attempt := 0; attempt < r.maxAttempts; attempt++ {
		// Honor pre-attempt ctx cancellation: if the caller's
		// budget is already gone, don't bother calling fn.
		if err := ctx.Err(); err != nil {
			if lastErr == nil {
				return err
			}
			return lastErr
		}
		// #5632: a backoff can wake after the deadline instant while
		// ctx.Err() is still nil. A retry started then can reach no peer,
		// and its error would replace the one that did.
		if attempt > 0 && deadlinePassed(ctx) {
			return lastErr
		}

		err := fn(ctx)
		if err == nil {
			return nil
		}
		lastErr = err
		if !r.retryable(err) {
			return err
		}
		// Last attempt — no point sleeping; just return.
		if attempt == r.maxAttempts-1 {
			return err
		}

		// Compute backoff for THIS attempt's sleep with full jitter.
		backoff := r.computeBackoff(attempt)

		// If ctx has a deadline that lands inside the upcoming
		// sleep, return immediately: no attempt can follow it, so the
		// sleep would only delay this error (#5632).
		if dl, ok := ctx.Deadline(); ok && time.Until(dl) <= backoff {
			return err
		}

		// Sleep, ctx-aware. The injected sleep helper returns
		// ctx.Err() if ctx cancels mid-sleep — short-circuit to
		// the last error in that case.
		if err := r.sleep(ctx, backoff); err != nil {
			return lastErr
		}
	}
	return lastErr
}

// computeBackoff returns the full-jitter backoff for `attempt`
// (0-indexed). Computed as random in [0, current_backoff_cap)
// where current_backoff_cap = min(BackoffCap, BaseBackoff *
// BackoffFactor^attempt). Uses crypto/rand-derived jitter to avoid
// the math/rand global-seed footgun.
func (r *Retry) computeBackoff(attempt int) time.Duration {
	// pow may overflow for absurd attempt counts; saturate at cap.
	pow := math.Pow(r.backoffFactor, float64(attempt))
	current := time.Duration(float64(r.baseBackoff) * pow)
	if current <= 0 || current > r.backoffCap {
		current = r.backoffCap
	}
	j := r.jitter()
	if j < 0 {
		j = 0
	}
	if j >= 1 {
		j = 0.999999
	}
	return time.Duration(float64(current) * j)
}

// defaultSleep is the production sleep implementation: a ctx-aware
// timer that wakes early on ctx cancellation. Used by [NewRetry] as
// the default sleep injection.
func defaultSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// cryptoJitter returns a uniform random in [0.0, 1.0) backed by
// crypto/rand. Avoids the math/rand global-seed footgun in tests
// and concurrent-callsite code. Cheap on the dependency-call hot
// path (8 bytes from /dev/urandom per attempt's sleep).
func cryptoJitter() float64 {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		// crypto/rand failure on Linux is process-fatal grade; in
		// the rare event the syscall fails, fall through to a
		// stable midpoint to avoid making a transient retry loop
		// worse.
		return 0.5
	}
	// Mask to 53 bits (the precision of float64) then divide for
	// a uniform [0.0, 1.0). Standard pattern from math/rand.Float64.
	const mask = (1 << 53) - 1
	u := binary.BigEndian.Uint64(buf[:]) & mask
	return float64(u) / float64(1<<53)
}
