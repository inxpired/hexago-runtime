package resilience

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/errcat"
)

// TestNewRetry_RejectsInvalidConfig pins the constructor's
// fail-loud guards.
func TestNewRetry_RejectsInvalidConfig(t *testing.T) {
	cases := []struct {
		name string
		cfg  RetryConfig
	}{
		{"negative max attempts", RetryConfig{MaxAttempts: -1}},
		{"negative base", RetryConfig{BaseBackoff: -1 * time.Millisecond}},
		{"negative cap", RetryConfig{BackoffCap: -1 * time.Millisecond}},
		{"factor below 1", RetryConfig{BackoffFactor: 0.5}},
		{
			"cap below base",
			RetryConfig{
				BaseBackoff: 100 * time.Millisecond,
				BackoffCap:  50 * time.Millisecond,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewRetry(tc.cfg)
			if !errors.Is(err, ErrInvalidRetryConfig) {
				t.Errorf("NewRetry: err=%v; want ErrInvalidRetryConfig", err)
			}
		})
	}
}

// TestNewRetry_FillsDefaults asserts a zero-value config gets
// documented defaults.
func TestNewRetry_FillsDefaults(t *testing.T) {
	r, err := NewRetry(RetryConfig{})
	if err != nil {
		t.Fatalf("NewRetry(zero): %v", err)
	}
	if r.maxAttempts != DefaultMaxAttempts {
		t.Errorf("maxAttempts = %d, want %d", r.maxAttempts, DefaultMaxAttempts)
	}
	if r.baseBackoff != DefaultBaseBackoff {
		t.Errorf("baseBackoff = %v, want %v", r.baseBackoff, DefaultBaseBackoff)
	}
	if r.backoffFactor != DefaultBackoffFactor {
		t.Errorf("backoffFactor = %v, want %v", r.backoffFactor, DefaultBackoffFactor)
	}
	if r.backoffCap != DefaultBackoffCap {
		t.Errorf("backoffCap = %v, want %v", r.backoffCap, DefaultBackoffCap)
	}
}

// TestErrInvalidRetryConfig_Categorized pins the errcat category —
// constructor errors are BadRequest, distinct from runtime
// ErrBreakerOpen which is Unavailable.
func TestErrInvalidRetryConfig_Categorized(t *testing.T) {
	if got := errcat.CategoryOf(ErrInvalidRetryConfig); got != errcat.BadRequest {
		t.Errorf("CategoryOf(ErrInvalidRetryConfig) = %v, want BadRequest", got)
	}
}

// TestDefaultRetryable_ExcludesBreakerAndCtx pins the default
// classifier's contract: ErrBreakerOpen, DeadlineExceeded, Canceled,
// and errBodyNotRetryable are NOT retried; everything else is.
func TestDefaultRetryable_ExcludesBreakerAndCtx(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"plain error", errors.New("boom"), true},
		{"breaker open", ErrBreakerOpen, false},
		{"wrapped breaker", errors.Join(errors.New("calling x"), ErrBreakerOpen), false},
		{"deadline exceeded", context.DeadlineExceeded, false},
		{"canceled", context.Canceled, false},
		// errBodyNotRetryable (#2168): non-replayable body sentinel must be
		// classified as non-retryable so the retry loop stops immediately
		// rather than sleeping and re-attempting (wasted backoff sleep).
		{"body not retryable", errBodyNotRetryable, false},
		{"wrapped body not retryable", errors.Join(errors.New("http"), errBodyNotRetryable), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DefaultRetryable(tc.err); got != tc.want {
				t.Errorf("DefaultRetryable(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// TestDefaultRetryable_BodyNotRetryable_NoWastedSleep_2168 is the
// regression test for issue #2168. It asserts that when retry.Do
// calls the fn closure and the closure returns errBodyNotRetryable,
// the retry loop stops immediately WITHOUT sleeping between the
// errStatus5xx attempt and the errBodyNotRetryable short-circuit.
//
// Before the fix, DefaultRetryable classified errBodyNotRetryable as
// retryable (it was not in the exclusion list), causing one wasted
// backoff sleep of up to ~200ms before the loop checked again and
// found the same sentinel. The existing TestHTTPTransport_BodyWithoutGetBody
// did not catch this because its sleep stub has zero observable cost.
//
// This test uses a counting stub to assert sleep is called exactly once
// (the legitimate sleep after the first 5xx attempt), not twice.
func TestDefaultRetryable_BodyNotRetryable_NoWastedSleep_2168(t *testing.T) {
	r, sleeps := newTestRetry(t, RetryConfig{
		MaxAttempts: 3,
		BaseBackoff: 50 * time.Millisecond,
		BackoffCap:  500 * time.Millisecond,
	})

	var calls int
	// Simulate the HTTP transport doAttempt closure:
	//   attempt 1 → errStatus5xx (retryable, sleep fires)
	//   attempt 2 → errBodyNotRetryable (now classified non-retryable → stop immediately)
	//   attempt 3 would also return errBodyNotRetryable, but must never fire.
	err := r.Do(context.Background(), func(ctx context.Context) error {
		calls++
		switch calls {
		case 1:
			return errStatus5xx{status: 503}
		default:
			return errBodyNotRetryable
		}
	})

	// The error returned after stopping must be errBodyNotRetryable.
	if !errors.Is(err, errBodyNotRetryable) {
		t.Errorf("Do err = %v, want errBodyNotRetryable", err)
	}
	// Exactly 2 calls: attempt 1 (5xx) + attempt 2 (body not retryable, stops).
	// Before the fix, attempt 3 was reached due to the wasted sleep.
	if calls != 2 {
		t.Errorf("fn calls = %d, want 2 (attempt 1: 5xx, attempt 2: body-not-retryable stops immediately)", calls)
	}
	// Exactly 1 sleep: the legitimate sleep after attempt 1's 5xx.
	// Before the fix, 2 sleeps occurred (attempt 1→2 and the wasted 2→3 sleep).
	if got := len(*sleeps); got != 1 {
		t.Errorf("sleep calls = %d, want 1 (one legitimate sleep after 5xx, zero wasted sleep after body-not-retryable)", got)
	}
}

// newTestRetry builds a Retry with sleep + jitter stubs so tests
// don't depend on real time. Returns the Retry plus a sleeps log
// (durations passed to sleep) the caller can assert against.
func newTestRetry(t *testing.T, cfg RetryConfig) (*Retry, *[]time.Duration) {
	t.Helper()
	r, err := NewRetry(cfg)
	if err != nil {
		t.Fatalf("NewRetry: %v", err)
	}
	var sleeps []time.Duration
	r.sleep = func(ctx context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		// Honor ctx so cancellation tests still work.
		return ctx.Err()
	}
	r.jitter = func() float64 { return 0.5 } // deterministic mid-jitter
	return r, &sleeps
}

// TestRetry_AllAttemptsCalledOnRetryableError asserts the foundational
// shape: a function that always returns retryable errors is called
// MaxAttempts times before Do gives up.
func TestRetry_AllAttemptsCalledOnRetryableError(t *testing.T) {
	r, _ := newTestRetry(t, RetryConfig{
		MaxAttempts: 3,
		BaseBackoff: 10 * time.Millisecond,
		BackoffCap:  100 * time.Millisecond,
	})

	var calls atomic.Int64
	wantErr := errors.New("transient")
	err := r.Do(context.Background(), func(ctx context.Context) error {
		calls.Add(1)
		return wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Errorf("Do err = %v, want %v", err, wantErr)
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("calls = %d, want 3", got)
	}
}

// TestRetry_NonRetryableShortCircuits asserts a non-retryable error
// (e.g., ErrBreakerOpen) returns immediately without further
// attempts.
func TestRetry_NonRetryableShortCircuits(t *testing.T) {
	r, _ := newTestRetry(t, RetryConfig{
		MaxAttempts: 3,
		BaseBackoff: 10 * time.Millisecond,
		BackoffCap:  100 * time.Millisecond,
	})

	var calls atomic.Int64
	err := r.Do(context.Background(), func(ctx context.Context) error {
		n := calls.Add(1)
		if n == 1 {
			return errors.New("transient") // retryable
		}
		return ErrBreakerOpen // non-retryable, on attempt 2
	})
	if !errors.Is(err, ErrBreakerOpen) {
		t.Errorf("Do err = %v, want ErrBreakerOpen", err)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("calls = %d, want 2 (stopped on non-retryable)", got)
	}
}

// TestRetry_FirstSuccessReturnsImmediately asserts a successful
// first call doesn't trigger any retry / sleep.
func TestRetry_FirstSuccessReturnsImmediately(t *testing.T) {
	r, sleeps := newTestRetry(t, RetryConfig{
		MaxAttempts: 3,
		BaseBackoff: 10 * time.Millisecond,
		BackoffCap:  100 * time.Millisecond,
	})

	var calls atomic.Int64
	err := r.Do(context.Background(), func(ctx context.Context) error {
		calls.Add(1)
		return nil
	})
	if err != nil {
		t.Errorf("Do err = %v, want nil", err)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("calls = %d, want 1", got)
	}
	if len(*sleeps) != 0 {
		t.Errorf("sleeps = %v, want none (success on first try)", *sleeps)
	}
}

// TestRetry_MaxAttemptsOneIsNoRetry asserts MaxAttempts=1 means "no
// retries" — useful for the timeout-only / classification-only
// wrapper shape.
func TestRetry_MaxAttemptsOneIsNoRetry(t *testing.T) {
	r, _ := newTestRetry(t, RetryConfig{
		MaxAttempts: 1,
		BaseBackoff: 10 * time.Millisecond,
		BackoffCap:  100 * time.Millisecond,
	})

	var calls atomic.Int64
	wantErr := errors.New("transient")
	err := r.Do(context.Background(), func(ctx context.Context) error {
		calls.Add(1)
		return wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Errorf("Do err = %v, want %v", err, wantErr)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("calls = %d, want 1 (no retries)", got)
	}
}

// TestRetry_CtxCancelMidBackoff asserts ctx cancellation during the
// inter-attempt sleep returns immediately with the LAST error,
// without firing another attempt.
func TestRetry_CtxCancelMidBackoff(t *testing.T) {
	r, err := NewRetry(RetryConfig{
		MaxAttempts: 3,
		BaseBackoff: 10 * time.Millisecond,
		BackoffCap:  100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewRetry: %v", err)
	}
	// Inject a sleep that cancels ctx mid-flight.
	ctx, cancel := context.WithCancel(context.Background())
	r.sleep = func(ctx context.Context, d time.Duration) error {
		cancel()
		return ctx.Err()
	}
	r.jitter = func() float64 { return 0.5 }

	var calls atomic.Int64
	wantErr := errors.New("transient")
	doErr := r.Do(ctx, func(ctx context.Context) error {
		calls.Add(1)
		return wantErr
	})
	if !errors.Is(doErr, wantErr) {
		t.Errorf("Do err = %v, want %v (last error)", doErr, wantErr)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("calls = %d, want 1 (ctx cancel must abort retry)", got)
	}
}

// TestRetry_CtxAlreadyCancelled asserts a pre-cancelled ctx returns
// without calling fn at all.
func TestRetry_CtxAlreadyCancelled(t *testing.T) {
	r, _ := newTestRetry(t, RetryConfig{
		MaxAttempts: 3,
		BaseBackoff: 10 * time.Millisecond,
		BackoffCap:  100 * time.Millisecond,
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var calls atomic.Int64
	err := r.Do(ctx, func(ctx context.Context) error {
		calls.Add(1)
		return errors.New("nope")
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Do err = %v, want Canceled", err)
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("calls = %d, want 0 (pre-cancel ctx must short-circuit)", got)
	}
}

// TestRetry_BackoffMath asserts the exponential ramp caps at
// BackoffCap. With Base=10ms, Factor=2, Cap=100ms, attempt 5+ must
// stay at <= 100ms (jitter-scaled), not grow unboundedly.
func TestRetry_BackoffMath(t *testing.T) {
	r, sleeps := newTestRetry(t, RetryConfig{
		MaxAttempts:   10,
		BaseBackoff:   10 * time.Millisecond,
		BackoffFactor: 2.0,
		BackoffCap:    100 * time.Millisecond,
	})
	// Use jitter=1.0-eps so observed sleeps reach the per-attempt cap.
	r.jitter = func() float64 { return 0.999999 }

	wantErr := errors.New("transient")
	_ = r.Do(context.Background(), func(ctx context.Context) error {
		return wantErr
	})

	// 10 attempts → 9 inter-attempt sleeps.
	if len(*sleeps) != 9 {
		t.Fatalf("len(sleeps) = %d, want 9", len(*sleeps))
	}
	// Each sleep must be <= cap. Past attempt 4 (10ms * 2^4 = 160ms
	// > 100ms cap), the cap kicks in and stays — no unbounded growth.
	for i, s := range *sleeps {
		if s > 100*time.Millisecond {
			t.Errorf("sleep[%d] = %v, must be <= cap (100ms)", i, s)
		}
	}
	// Specifically, sleeps from index 4 onward should all be at the
	// cap (modulo jitter, which we pinned to ~1.0).
	for i := 4; i < len(*sleeps); i++ {
		want := 99 * time.Millisecond // ~cap with jitter=0.999999
		if (*sleeps)[i] < want {
			t.Errorf("sleep[%d] = %v, want >= ~cap (%v)", i, (*sleeps)[i], want)
		}
	}
}

// TestRetry_BackoffJitterFullRange asserts the jitter scales the
// computed backoff by [0, 1) — full jitter per AWS Architecture
// blog. A jitter=0 produces zero-sleep; jitter near 1 produces
// near-cap sleep.
func TestRetry_BackoffJitterFullRange(t *testing.T) {
	r, _ := newTestRetry(t, RetryConfig{
		MaxAttempts:   3,
		BaseBackoff:   100 * time.Millisecond,
		BackoffFactor: 2.0,
		BackoffCap:    1 * time.Second,
	})

	// jitter=0 → zero sleep.
	r.jitter = func() float64 { return 0 }
	if got := r.computeBackoff(0); got != 0 {
		t.Errorf("computeBackoff(0, jitter=0) = %v, want 0", got)
	}

	// jitter=0.999... → near-current-backoff. Attempt 0's current
	// backoff is BaseBackoff = 100ms.
	r.jitter = func() float64 { return 0.999999 }
	if got := r.computeBackoff(0); got < 99*time.Millisecond || got > 100*time.Millisecond {
		t.Errorf("computeBackoff(0, jitter≈1) = %v, want ~100ms", got)
	}
}

// TestRetry_CustomRetryableClassifier asserts operators can override
// the classifier — and even a "yes-retry-everything" classifier
// still has ErrBreakerOpen excluded by composition with Breaker
// (the Breaker itself returns ErrBreakerOpen; the call site decides
// whether to honor it). The contract is: the caller's classifier
// is authoritative for THIS retry helper's decisions.
func TestRetry_CustomRetryableClassifier(t *testing.T) {
	// Strict classifier: only retry on the specific sentinel.
	myTransient := errors.New("specifically retryable")
	r, _ := newTestRetry(t, RetryConfig{
		MaxAttempts: 5,
		BaseBackoff: 10 * time.Millisecond,
		BackoffCap:  100 * time.Millisecond,
		Retryable: func(err error) bool {
			return errors.Is(err, myTransient)
		},
	})

	var calls atomic.Int64
	// Other errors stop retry immediately.
	other := errors.New("other")
	err := r.Do(context.Background(), func(ctx context.Context) error {
		calls.Add(1)
		return other
	})
	if !errors.Is(err, other) {
		t.Errorf("Do err = %v, want %v", err, other)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("calls with strict classifier = %d, want 1", got)
	}

	// myTransient errors retry up to MaxAttempts.
	calls.Store(0)
	err = r.Do(context.Background(), func(ctx context.Context) error {
		calls.Add(1)
		return myTransient
	})
	if !errors.Is(err, myTransient) {
		t.Errorf("Do err = %v, want %v", err, myTransient)
	}
	if got := calls.Load(); got != 5 {
		t.Errorf("calls with strict classifier on myTransient = %d, want 5", got)
	}
}

// TestRetry_ErrBreakerOpenNotRetried_Composition is the load-bearing
// composability assertion: the default classifier excludes
// ErrBreakerOpen so a Breaker-wrapped call site fail-fast'd by
// Allow() doesn't waste retry budget.
func TestRetry_ErrBreakerOpenNotRetried_Composition(t *testing.T) {
	r, _ := newTestRetry(t, RetryConfig{
		MaxAttempts: 5,
		BaseBackoff: 10 * time.Millisecond,
		BackoffCap:  100 * time.Millisecond,
	})

	var calls atomic.Int64
	err := r.Do(context.Background(), func(ctx context.Context) error {
		calls.Add(1)
		return ErrBreakerOpen
	})
	if !errors.Is(err, ErrBreakerOpen) {
		t.Errorf("Do err = %v, want ErrBreakerOpen", err)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("calls on breaker-open = %d, want 1 (no retry)", got)
	}
}

// TestRetry_NilFnRejected asserts Do(nil) returns
// ErrInvalidRetryConfig — a nil fn is structural misuse, not a
// runtime error.
func TestRetry_NilFnRejected(t *testing.T) {
	r, _ := newTestRetry(t, RetryConfig{})
	if err := r.Do(context.Background(), nil); !errors.Is(err, ErrInvalidRetryConfig) {
		t.Errorf("Do(nil) = %v, want ErrInvalidRetryConfig", err)
	}
}

// TestRetry_BackoffPastDeadlineReturnsAtOnce_5632: when the deadline leaves
// no more time than the next backoff, no attempt can follow the sleep, so Do
// returns the last error without sleeping.
func TestRetry_BackoffPastDeadlineReturnsAtOnce_5632(t *testing.T) {
	r, sleeps := newTestRetry(t, RetryConfig{
		MaxAttempts: 3,
		BaseBackoff: time.Hour,
		BackoffCap:  time.Hour,
	})

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	var calls int
	wantErr := errors.New("transient")
	err := r.Do(ctx, func(context.Context) error {
		calls++
		return wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Errorf("Do err = %v, want %v", err, wantErr)
	}
	if calls != 1 || len(*sleeps) != 0 {
		t.Errorf("calls = %d, sleeps = %v; want 1 call and no sleep", calls, *sleeps)
	}
}

// movingDeadlineCtx reports whatever deadline *dl holds and never reports an
// error: a context whose deadline instant has passed while its timer has not
// fired yet.
type movingDeadlineCtx struct {
	context.Context
	dl *time.Time
}

func (c movingDeadlineCtx) Deadline() (time.Time, bool) { return *c.dl, true }

// TestRetry_NoRetryAfterDeadlinePassed_5632: the backoff wakes after the
// deadline with ctx.Err() still nil. No further attempt runs, and the error
// that reached the peer is returned.
func TestRetry_NoRetryAfterDeadlinePassed_5632(t *testing.T) {
	r, _ := newTestRetry(t, RetryConfig{MaxAttempts: 3, BaseBackoff: time.Millisecond, BackoffCap: time.Millisecond})
	dl := time.Now().Add(time.Hour)
	var sleeps int
	r.sleep = func(context.Context, time.Duration) error {
		sleeps++
		dl = time.Now().Add(-time.Millisecond)
		return nil
	}

	var calls int
	first := errors.New("first: the peer's answer")
	err := r.Do(movingDeadlineCtx{Context: context.Background(), dl: &dl}, func(context.Context) error {
		calls++
		if calls == 1 {
			return first
		}
		return errors.New("later: reached no peer")
	})
	if calls != 1 || sleeps != 1 {
		t.Errorf("calls = %d, sleeps = %d; want 1 and 1", calls, sleeps)
	}
	if !errors.Is(err, first) {
		t.Errorf("Do err = %v, want the first attempt's error", err)
	}
}

// TestRetry_FirstAttemptRunsOnPassedDeadline_5632: the guard covers retries
// only; the first attempt runs whenever ctx.Err() is nil, as before.
func TestRetry_FirstAttemptRunsOnPassedDeadline_5632(t *testing.T) {
	r, sleeps := newTestRetry(t, RetryConfig{MaxAttempts: 3})
	dl := time.Now().Add(-time.Second)

	var calls int
	wantErr := errors.New("transient")
	err := r.Do(movingDeadlineCtx{Context: context.Background(), dl: &dl}, func(context.Context) error {
		calls++
		return wantErr
	})
	if calls != 1 || len(*sleeps) != 0 || !errors.Is(err, wantErr) {
		t.Errorf("calls = %d, sleeps = %v, err = %v; want 1 call, no sleep, the call's error", calls, *sleeps, err)
	}
}

// TestRetry_DefaultSleepCtxCancel exercises the production sleep
// path (defaultSleep) for ctx-cancellation, providing coverage
// without needing actual time.Sleep delays.
func TestRetry_DefaultSleepCtxCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := defaultSleep(ctx, 50*time.Millisecond); !errors.Is(err, context.Canceled) {
		t.Errorf("defaultSleep(cancelled ctx) = %v, want Canceled", err)
	}
}

// TestRetry_DefaultSleepZeroDuration asserts a non-positive duration
// returns immediately with ctx.Err() (nil for live ctx).
func TestRetry_DefaultSleepZeroDuration(t *testing.T) {
	if err := defaultSleep(context.Background(), 0); err != nil {
		t.Errorf("defaultSleep(0) = %v, want nil", err)
	}
}

// TestRetry_DefaultSleepNormal exercises the sleep happy path with
// a tiny duration so the test stays fast.
func TestRetry_DefaultSleepNormal(t *testing.T) {
	if err := defaultSleep(context.Background(), 1*time.Millisecond); err != nil {
		t.Errorf("defaultSleep(1ms) = %v, want nil", err)
	}
}

// TestCryptoJitter_InRange asserts the jitter source returns a
// value in [0, 1) — the critical invariant for backoff scaling.
func TestCryptoJitter_InRange(t *testing.T) {
	for i := range 1000 {
		j := cryptoJitter()
		if j < 0 || j >= 1.0 {
			t.Fatalf("cryptoJitter iter %d = %v, want [0, 1)", i, j)
		}
	}
}
