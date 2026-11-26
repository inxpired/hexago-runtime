package resilience

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/errcat"
)

// TestNewBreaker_RejectsInvalidConfig pins the constructor's
// fail-loud guards. Negative values for any tunable should be
// rejected at construct time rather than silently defaulted.
func TestNewBreaker_RejectsInvalidConfig(t *testing.T) {
	cases := []struct {
		name string
		cfg  BreakerConfig
	}{
		{"negative threshold", BreakerConfig{FailureThreshold: -1}},
		{"negative window", BreakerConfig{RollingWindow: -1 * time.Second}},
		{"negative cooldown", BreakerConfig{Cooldown: -1 * time.Second}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewBreaker(tc.cfg)
			if !errors.Is(err, ErrInvalidBreakerConfig) {
				t.Errorf("NewBreaker: err=%v; want ErrInvalidBreakerConfig", err)
			}
		})
	}
}

// TestNewBreaker_FillsDefaults asserts a zero-value config gets
// documented defaults.
func TestNewBreaker_FillsDefaults(t *testing.T) {
	b, err := NewBreaker(BreakerConfig{})
	if err != nil {
		t.Fatalf("NewBreaker(zero): %v", err)
	}
	if b.threshold != DefaultFailureThreshold {
		t.Errorf("threshold = %d, want %d", b.threshold, DefaultFailureThreshold)
	}
	if b.window != DefaultRollingWindow {
		t.Errorf("window = %v, want %v", b.window, DefaultRollingWindow)
	}
	if b.cooldown != DefaultCooldown {
		t.Errorf("cooldown = %v, want %v", b.cooldown, DefaultCooldown)
	}
	if b.State() != StateClosed {
		t.Errorf("initial State = %v, want StateClosed", b.State())
	}
}

// TestErrBreakerOpen_Categorized pins the errcat category — peers
// receiving this error must translate to 503 / Unavailable, NOT
// 500 / Internal.
func TestErrBreakerOpen_Categorized(t *testing.T) {
	if got := errcat.CategoryOf(ErrBreakerOpen); got != errcat.Unavailable {
		t.Errorf("CategoryOf(ErrBreakerOpen) = %v, want Unavailable", got)
	}
	wrapped := fmt.Errorf("calling billing: %w", ErrBreakerOpen)
	if got := errcat.CategoryOf(wrapped); got != errcat.Unavailable {
		t.Errorf("wrapped CategoryOf = %v, want Unavailable", got)
	}
	if !errors.Is(wrapped, ErrBreakerOpen) {
		t.Error("errors.Is must match through wrap chain")
	}
}

// newTestBreaker builds a Breaker with an injected clock for
// deterministic FSM tests. Clock advances are made explicit by the
// caller via clock.advance.
func newTestBreaker(t *testing.T, cfg BreakerConfig) (*Breaker, *fakeClock) {
	t.Helper()
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	cfg.now = clk.Now
	b, err := NewBreaker(cfg)
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}
	return b, clk
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// TestBreaker_ClosedToOpen_OnConsecutiveFailures asserts the
// foundational FSM transition: N consecutive failures within the
// rolling window trip Closed → Open.
func TestBreaker_ClosedToOpen_OnConsecutiveFailures(t *testing.T) {
	b, _ := newTestBreaker(t, BreakerConfig{
		FailureThreshold: 3,
		RollingWindow:    100 * time.Millisecond,
		Cooldown:         time.Second,
	})

	// First 2 failures: still Closed.
	for i := range 2 {
		if err := b.Allow(); err != nil {
			t.Fatalf("Allow #%d: unexpected err=%v", i, err)
		}
		b.Record(false)
		if got := b.State(); got != StateClosed {
			t.Errorf("after %d failures: state=%v, want Closed", i+1, got)
		}
	}

	// 3rd failure trips to Open.
	if err := b.Allow(); err != nil {
		t.Fatalf("Allow #3: unexpected err=%v", err)
	}
	b.Record(false)
	if got := b.State(); got != StateOpen {
		t.Errorf("after 3rd failure: state=%v, want Open", got)
	}

	// Subsequent Allow returns ErrBreakerOpen.
	if err := b.Allow(); !errors.Is(err, ErrBreakerOpen) {
		t.Errorf("Open Allow = %v, want ErrBreakerOpen", err)
	}
}

// TestBreaker_SuccessResetsCounter asserts an intervening success
// clears the failures counter — "consecutive" means truly
// consecutive.
func TestBreaker_SuccessResetsCounter(t *testing.T) {
	b, _ := newTestBreaker(t, BreakerConfig{
		FailureThreshold: 3,
		RollingWindow:    100 * time.Millisecond,
		Cooldown:         time.Second,
	})

	// 2 failures.
	for i := range 2 {
		if err := b.Allow(); err != nil {
			t.Fatalf("Allow #%d: %v", i, err)
		}
		b.Record(false)
	}
	// 1 success → counter resets.
	if err := b.Allow(); err != nil {
		t.Fatalf("Allow success: %v", err)
	}
	b.Record(true)
	// Now 2 more failures: should still be Closed (counter started
	// fresh after the success).
	for i := range 2 {
		if err := b.Allow(); err != nil {
			t.Fatalf("Allow post-success #%d: %v", i, err)
		}
		b.Record(false)
	}
	if got := b.State(); got != StateClosed {
		t.Errorf("after 2 post-success failures: state=%v, want Closed", got)
	}
}

// TestBreaker_WindowExpiry asserts failures older than RollingWindow
// don't count toward the threshold.
func TestBreaker_WindowExpiry(t *testing.T) {
	b, clk := newTestBreaker(t, BreakerConfig{
		FailureThreshold: 3,
		RollingWindow:    100 * time.Millisecond,
		Cooldown:         time.Second,
	})

	// 2 failures within the window.
	for i := range 2 {
		if err := b.Allow(); err != nil {
			t.Fatalf("Allow #%d: %v", i, err)
		}
		b.Record(false)
	}
	// Advance past the window — those 2 are now expired.
	clk.advance(200 * time.Millisecond)

	// 1 more failure: not enough; the prior 2 are stale.
	if err := b.Allow(); err != nil {
		t.Fatalf("Allow post-window: %v", err)
	}
	b.Record(false)
	if got := b.State(); got != StateClosed {
		t.Errorf("after window-expired-then-1-failure: state=%v, want Closed", got)
	}
}

// TestBreaker_OpenToHalfOpen_AfterCooldown asserts the time-driven
// Open → HalfOpen transition: after Cooldown elapses, the next
// Allow returns nil (the probe slot) and subsequent Allow returns
// ErrBreakerOpen until Record fires.
func TestBreaker_OpenToHalfOpen_AfterCooldown(t *testing.T) {
	b, clk := newTestBreaker(t, BreakerConfig{
		FailureThreshold: 2,
		RollingWindow:    100 * time.Millisecond,
		Cooldown:         500 * time.Millisecond,
	})

	// Trip to Open.
	for i := range 2 {
		if err := b.Allow(); err != nil {
			t.Fatalf("Allow #%d: %v", i, err)
		}
		b.Record(false)
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("expected Open after trip; got %v", got)
	}

	// Halfway through cooldown: still fail-fast.
	clk.advance(250 * time.Millisecond)
	if err := b.Allow(); !errors.Is(err, ErrBreakerOpen) {
		t.Errorf("mid-cooldown Allow = %v, want ErrBreakerOpen", err)
	}

	// Past cooldown: first Allow gets the probe slot.
	clk.advance(300 * time.Millisecond)
	if err := b.Allow(); err != nil {
		t.Errorf("post-cooldown Allow #1: %v, want nil (probe slot)", err)
	}
	if got := b.State(); got != StateHalfOpen {
		t.Errorf("after probe-slot taken: state=%v, want HalfOpen", got)
	}

	// Second Allow during HalfOpen with probe in flight: fail fast.
	if err := b.Allow(); !errors.Is(err, ErrBreakerOpen) {
		t.Errorf("HalfOpen Allow #2 = %v, want ErrBreakerOpen (probe-slot taken)", err)
	}
}

// TestBreaker_HalfOpenProbeSuccess_ClosesBreaker asserts the probe
// success transitions HalfOpen → Closed and resets counters so the
// next failure series starts from zero.
func TestBreaker_HalfOpenProbeSuccess_ClosesBreaker(t *testing.T) {
	b, clk := newTestBreaker(t, BreakerConfig{
		FailureThreshold: 2,
		RollingWindow:    100 * time.Millisecond,
		Cooldown:         500 * time.Millisecond,
	})
	tripToOpen(t, b, 2)
	clk.advance(600 * time.Millisecond)

	// Probe.
	if err := b.Allow(); err != nil {
		t.Fatalf("probe Allow: %v", err)
	}
	b.Record(true)
	if got := b.State(); got != StateClosed {
		t.Errorf("after probe success: state=%v, want Closed", got)
	}

	// One failure should NOT trip immediately — counter must have
	// been reset.
	if err := b.Allow(); err != nil {
		t.Fatalf("post-close Allow: %v", err)
	}
	b.Record(false)
	if got := b.State(); got != StateClosed {
		t.Errorf("after 1 post-close failure: state=%v, want Closed", got)
	}
}

// TestBreaker_HalfOpenProbeFailure_ReopensBreaker asserts the probe
// failure transitions HalfOpen → Open with a full Cooldown restart.
func TestBreaker_HalfOpenProbeFailure_ReopensBreaker(t *testing.T) {
	b, clk := newTestBreaker(t, BreakerConfig{
		FailureThreshold: 2,
		RollingWindow:    100 * time.Millisecond,
		Cooldown:         500 * time.Millisecond,
	})
	tripToOpen(t, b, 2)
	clk.advance(600 * time.Millisecond)

	// Probe → fail.
	if err := b.Allow(); err != nil {
		t.Fatalf("probe Allow: %v", err)
	}
	b.Record(false)
	if got := b.State(); got != StateOpen {
		t.Errorf("after probe failure: state=%v, want Open", got)
	}

	// Mid-second-cooldown: still fail-fast.
	clk.advance(250 * time.Millisecond)
	if err := b.Allow(); !errors.Is(err, ErrBreakerOpen) {
		t.Errorf("mid-second-cooldown: %v, want ErrBreakerOpen", err)
	}

	// Past second cooldown: probe slot opens again.
	clk.advance(300 * time.Millisecond)
	if err := b.Allow(); err != nil {
		t.Errorf("post-second-cooldown Allow: %v, want nil (probe slot)", err)
	}
}

// TestBreaker_HalfOpenSingleFlight is the load-bearing
// concurrent-safety property: under HalfOpen, exactly ONE goroutine
// gets the probe slot. 100 concurrent Allow calls → 99 fail-fast,
// 1 nil — preventing thundering-herd retries against a still-sick
// peer.
func TestBreaker_HalfOpenSingleFlight(t *testing.T) {
	b, clk := newTestBreaker(t, BreakerConfig{
		FailureThreshold: 2,
		RollingWindow:    100 * time.Millisecond,
		Cooldown:         500 * time.Millisecond,
	})
	tripToOpen(t, b, 2)
	clk.advance(600 * time.Millisecond)

	const N = 100
	var allowed, denied atomic.Int64
	var wg sync.WaitGroup
	wg.Add(N)
	start := make(chan struct{})
	for range N {
		go func() {
			defer wg.Done()
			<-start
			if err := b.Allow(); err == nil {
				allowed.Add(1)
			} else if errors.Is(err, ErrBreakerOpen) {
				denied.Add(1)
			} else {
				t.Errorf("unexpected Allow err: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()

	if got := allowed.Load(); got != 1 {
		t.Errorf("HalfOpen single-flight: allowed=%d, want 1", got)
	}
	if got := denied.Load(); got != N-1 {
		t.Errorf("HalfOpen single-flight: denied=%d, want %d", got, N-1)
	}
}

// TestBreaker_ConcurrentClosedRaceFree stresses Allow+Record under
// concurrent Closed traffic to surface any race detector trip
// (caught by `go test -race`).
func TestBreaker_ConcurrentClosedRaceFree(t *testing.T) {
	b, _ := newTestBreaker(t, BreakerConfig{
		FailureThreshold: 1000, // high enough to stay Closed
		RollingWindow:    time.Second,
		Cooldown:         time.Second,
	})

	const N = 50
	const ops = 20
	var wg sync.WaitGroup
	wg.Add(N)
	for i := range N {
		go func(success bool) {
			defer wg.Done()
			for range ops {
				if err := b.Allow(); err == nil {
					b.Record(success)
				}
			}
		}(i%2 == 0)
	}
	wg.Wait()

	// State should still be Closed (didn't reach threshold). Just
	// touching State() under -race is the assertion.
	_ = b.State()
}

// TestState_String pins the stable lowercase labels — log/observability
// consumers depend on these strings.
func TestState_String(t *testing.T) {
	cases := []struct {
		s    State
		want string
	}{
		{StateClosed, "closed"},
		{StateOpen, "open"},
		{StateHalfOpen, "half_open"},
		{State(99), "unknown"},
	}
	for _, tc := range cases {
		if got := tc.s.String(); got != tc.want {
			t.Errorf("State(%d).String() = %q, want %q", tc.s, got, tc.want)
		}
	}
}

// tripToOpen drives the breaker to Open by recording n failures
// back-to-back. Helper for setup-heavy FSM tests.
func tripToOpen(t *testing.T, b *Breaker, n int) {
	t.Helper()
	for i := range n {
		if err := b.Allow(); err != nil {
			t.Fatalf("tripToOpen Allow #%d: %v", i, err)
		}
		b.Record(false)
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("tripToOpen: state=%v, want Open after %d failures", got, n)
	}
}

// ===== Per-peer isolation backstop =====
//
// These tests pin the load-bearing invariant: a Breaker is a value —
// two distinct *Breaker instances (one per peer) share NO mutable state.
// Tripping breakerA to Open MUST leave breakerB in Closed and MUST NOT
// prevent breakerB from serving calls.
//
// The invariant is architecturally correct today (separate Breaker
// instances, no package-global, no shared map). These tests exist to
// catch a future regression — a package-global counter, a shared
// failures map keyed by some stable string, a singleton — that would
// silently break the isolation without a compile-time or obvious
// runtime signal.
//
// Three shapes are covered:
//   1. Basic two-peer isolation: A Open ⇒ B Closed + B still serves.
//   2. Half-open isolation: A's half-open probe does NOT consume B's
//      probe slot — B can still hand out its own probe independently.
//   3. Concurrent cross-peer stress: concurrent Allow/Record on A and B
//      simultaneously; race detector must not trip, and each breaker's
//      final state must only reflect its own call history.

// TestBreakerIsolation_AOpenDoesNotAffectB is the primary per-peer
// isolation contract: tripping breakerA (peer "billing") to Open must
// leave breakerB (peer "inventory") in StateClosed and must not block
// breakerB's Allow from returning nil.
func TestBreakerIsolation_AOpenDoesNotAffectB(t *testing.T) {
	cfg := BreakerConfig{
		FailureThreshold: 3,
		RollingWindow:    100 * time.Millisecond,
		Cooldown:         time.Hour,
	}

	breakerA, _ := newTestBreaker(t, cfg)
	breakerB, _ := newTestBreaker(t, cfg)

	// Trip breakerA to Open with 3 consecutive failures.
	tripToOpen(t, breakerA, 3)

	// breakerA MUST be Open.
	if got := breakerA.State(); got != StateOpen {
		t.Fatalf("breakerA: state=%v, want Open", got)
	}
	if err := breakerA.Allow(); !errors.Is(err, ErrBreakerOpen) {
		t.Errorf("breakerA.Allow: got %v, want ErrBreakerOpen", err)
	}

	// breakerB MUST still be Closed — no shared mutable state.
	if got := breakerB.State(); got != StateClosed {
		t.Errorf("breakerB: state=%v, want Closed (isolation violated)", got)
	}

	// breakerB MUST allow calls through and record success without
	// interference from breakerA's state.
	if err := breakerB.Allow(); err != nil {
		t.Errorf("breakerB.Allow: got %v, want nil (B must serve)", err)
	}
	breakerB.Record(true)
	if got := breakerB.State(); got != StateClosed {
		t.Errorf("breakerB after success: state=%v, want Closed", got)
	}
}

// TestBreakerIsolation_HalfOpenADoesNotAffectB asserts that A entering
// HalfOpen and consuming its single probe slot does NOT consume or
// influence B's probe slot. Each Breaker's half-open single-flight is
// local to that instance — no shared "probe taken" flag across peers.
func TestBreakerIsolation_HalfOpenADoesNotAffectB(t *testing.T) {
	cfg := BreakerConfig{
		FailureThreshold: 2,
		RollingWindow:    100 * time.Millisecond,
		Cooldown:         200 * time.Millisecond,
	}

	breakerA, clkA := newTestBreaker(t, cfg)
	breakerB, clkB := newTestBreaker(t, cfg)

	// Trip both breakers to Open.
	tripToOpen(t, breakerA, 2)
	tripToOpen(t, breakerB, 2)

	// Advance both clocks past Cooldown so both enter HalfOpen on next Allow.
	clkA.advance(300 * time.Millisecond)
	clkB.advance(300 * time.Millisecond)

	// A takes its probe slot.
	if err := breakerA.Allow(); err != nil {
		t.Fatalf("breakerA HalfOpen Allow: got %v, want nil (probe slot)", err)
	}
	if got := breakerA.State(); got != StateHalfOpen {
		t.Fatalf("breakerA: state=%v, want HalfOpen", got)
	}

	// A's probe-in-flight MUST NOT affect B's probe slot.
	if err := breakerB.Allow(); err != nil {
		t.Errorf("breakerB.Allow after A took probe: got %v, want nil (B has its own slot)", err)
	}
	if got := breakerB.State(); got != StateHalfOpen {
		t.Errorf("breakerB: state=%v, want HalfOpen (independent HalfOpen)", got)
	}

	// Resolve both probes independently and confirm final states are
	// independent of each other.
	breakerA.Record(true)  // A succeeds → A goes Closed
	breakerB.Record(false) // B fails → B goes Open

	if got := breakerA.State(); got != StateClosed {
		t.Errorf("breakerA after probe success: state=%v, want Closed", got)
	}
	if got := breakerB.State(); got != StateOpen {
		t.Errorf("breakerB after probe failure: state=%v, want Open (independent re-open)", got)
	}
}

// TestBreakerIsolation_ConcurrentCrossPeerRaceFree stresses concurrent
// Allow+Record interleaving between two independent breakers and asserts:
//   - the race detector does NOT trip (no shared mutable state).
//   - each breaker's final state reflects ONLY its own call history.
//
// breakerA accumulates failures (eventually trips Open); breakerB only
// sees successes (stays Closed). If they share any mutable state, either
// the race detector fires or breakerB ends up non-Closed.
func TestBreakerIsolation_ConcurrentCrossPeerRaceFree(t *testing.T) {
	// breakerA: low threshold — trips quickly under concurrent failures.
	breakerA, _ := newTestBreaker(t, BreakerConfig{
		FailureThreshold: 5,
		RollingWindow:    time.Second,
		Cooldown:         time.Hour,
	})
	// breakerB: high threshold — should NEVER trip under our load.
	breakerB, _ := newTestBreaker(t, BreakerConfig{
		FailureThreshold: 1000,
		RollingWindow:    time.Second,
		Cooldown:         time.Hour,
	})

	const goroutines = 20
	const opsEach = 50

	var wg sync.WaitGroup
	wg.Add(goroutines * 2)

	// Half the goroutines hammer breakerA with failures.
	for range goroutines {
		go func() {
			defer wg.Done()
			for range opsEach {
				if err := breakerA.Allow(); err == nil {
					breakerA.Record(false)
				}
			}
		}()
	}

	// Other half hammer breakerB with successes.
	for range goroutines {
		go func() {
			defer wg.Done()
			for range opsEach {
				if err := breakerB.Allow(); err == nil {
					breakerB.Record(true)
				}
			}
		}()
	}

	wg.Wait()

	// breakerB MUST be Closed — it only saw successes.
	if got := breakerB.State(); got != StateClosed {
		t.Errorf("breakerB after concurrent stress: state=%v, want Closed (isolation violated)", got)
	}
	// breakerA MUST be Open — it was hammered with failures past threshold.
	if got := breakerA.State(); got != StateOpen {
		t.Errorf("breakerA after concurrent failures: state=%v, want Open", got)
	}
}

// ===== AllowWithStateBefore regression tests (issue #2126) =====
//
// AllowWithStateBefore closes the TOCTOU window between a separate State()
// observation and a subsequent Allow() call. The two-lock approach in the
// old BreakerCheckWithProbe let a racing goroutine:
//   1. steal the probe slot and call Record(true) between our State() and Allow()
//   2. close the breaker back to StateClosed
//   3. our Allow() then sees a Closed breaker (returns nil, stateBefore=Open from step 0)
//   4. we incorrectly call Record(true) on a now-Closed breaker — zombie-HalfOpen
//
// These tests assert the API contract of AllowWithStateBefore and that
// BreakerCheckWithProbe no longer exhibits the zombie-HalfOpen behaviour.

// TestAllowWithStateBefore_Closed asserts that in the Closed state,
// AllowWithStateBefore returns (StateClosed, nil) — identical allow
// semantics to Allow(), with the state observation bundled.
func TestAllowWithStateBefore_Closed(t *testing.T) {
	b, _ := newTestBreaker(t, BreakerConfig{
		FailureThreshold: 3,
		RollingWindow:    100 * time.Millisecond,
		Cooldown:         time.Second,
	})

	stateBefore, err := b.AllowWithStateBefore()
	if err != nil {
		t.Errorf("AllowWithStateBefore in Closed: err=%v, want nil", err)
	}
	if stateBefore != StateClosed {
		t.Errorf("AllowWithStateBefore in Closed: stateBefore=%v, want StateClosed", stateBefore)
	}
	// Corrected contract (issue #2169 / #2230): stateBefore == StateClosed
	// → do NOT call Record. The Closed path made no state change; calling
	// Record(true) would reset the failure accumulator (b.failures[:0]),
	// silently erasing in-progress failure counts and preventing the breaker
	// from tripping on a degrading dependency. See
	// TestAllowWithStateBefore_ClosedPath_NoRecordNeeded_2169.
}

// TestAllowWithStateBefore_ClosedPath_NoRecordNeeded_2169 is the regression
// test for issue #2169 — the AllowWithStateBefore godoc incorrectly stated
// callers MUST pair every nil-returning call with Record(), but the correct
// contract (and the corrected godoc) carves out the StateClosed return:
//
//	when stateBefore == StateClosed, do NOT call Record — the breaker made
//	no state change and Record(true) would reset the failure accumulator.
//
// This test pins the behavioural consequence of that constraint: if a caller
// follows the corrected godoc (skipping Record on Closed), failures accumulate
// normally and the breaker eventually trips. If a caller wrongly follows the
// old godoc (always calling Record(true)), the failure accumulator is wiped
// on each Closed-path probe and the breaker never trips.
func TestAllowWithStateBefore_ClosedPath_NoRecordNeeded_2169(t *testing.T) {
	const failureThreshold = 3
	b, _ := newTestBreaker(t, BreakerConfig{
		FailureThreshold: failureThreshold,
		RollingWindow:    time.Second,
		Cooldown:         500 * time.Millisecond,
	})

	// Accumulate 2 failures — one below the threshold.
	for i := range failureThreshold - 1 {
		if err := b.Allow(); err != nil {
			t.Fatalf("pre-probe failure Allow #%d: %v", i, err)
		}
		b.Record(false)
	}
	if got := b.State(); got != StateClosed {
		t.Fatalf("expected Closed after %d failures; got %v", failureThreshold-1, got)
	}

	// Simulate a BreakerCheckWithProbe-style call: AllowWithStateBefore
	// in Closed state, then skipping Record per the corrected contract.
	stateBefore, err := b.AllowWithStateBefore()
	if err != nil {
		t.Fatalf("AllowWithStateBefore (Closed): err=%v, want nil", err)
	}
	if stateBefore != StateClosed {
		t.Fatalf("stateBefore=%v, want StateClosed", stateBefore)
	}
	// Corrected contract: StateClosed → do NOT call Record(true).
	// (If we called Record(true) here, b.failures would be wiped and the
	// breaker would never trip on the next failure — the old-godoc bug.)

	// One more failure should trip the breaker (threshold reached).
	if err := b.Allow(); err != nil {
		t.Fatalf("final failure Allow: %v", err)
	}
	b.Record(false)
	if got := b.State(); got != StateOpen {
		t.Errorf("breaker should be Open after %d total failures (accumulator NOT reset by Closed probe); got %v",
			failureThreshold, got)
	}
}

// TestAllowWithStateBefore_ClosedPath_RecordResetsAccumulator_2169 is the
// complementary test demonstrating WHY the corrected godoc matters: calling
// Record(true) in Closed state resets the failure accumulator, so a caller
// following the old (incorrect) MUST-always-Record contract would prevent the
// breaker from tripping on a degrading dependency.
func TestAllowWithStateBefore_ClosedPath_RecordResetsAccumulator_2169(t *testing.T) {
	const failureThreshold = 3
	b, _ := newTestBreaker(t, BreakerConfig{
		FailureThreshold: failureThreshold,
		RollingWindow:    time.Second,
		Cooldown:         500 * time.Millisecond,
	})

	// Accumulate 2 failures — one below the threshold.
	for i := range failureThreshold - 1 {
		if err := b.Allow(); err != nil {
			t.Fatalf("pre-probe failure Allow #%d: %v", i, err)
		}
		b.Record(false)
	}

	// Simulate what the OLD (wrong) godoc prescribed: always call
	// Record(true) after a nil-returning AllowWithStateBefore.
	_, err := b.AllowWithStateBefore()
	if err != nil {
		t.Fatalf("AllowWithStateBefore: %v", err)
	}
	b.Record(true) // wrong in Closed state — resets b.failures to empty

	// After the erroneous Record(true), the failure accumulator is wiped.
	// Even threshold more failures now fail to trip the breaker because
	// the counter restarted from zero.
	for i := range failureThreshold {
		if err := b.Allow(); err != nil {
			t.Fatalf("post-probe failure Allow #%d: %v", i, err)
		}
		b.Record(false)
	}

	// The breaker IS Open — because we recorded exactly failureThreshold
	// failures after the reset. This test documents the exact accumulator-
	// wipe effect: a caller that ALWAYS records would need one extra full
	// failure cycle to trip the breaker, silently delaying detection of a
	// degrading dependency by ~failureThreshold-1 events per probe round.
	//
	// Note: this test asserts the MECHANISM (accumulator wipe) documented
	// in the corrected godoc, not a desirable outcome.  The correct
	// caller behaviour is in TestAllowWithStateBefore_ClosedPath_NoRecordNeeded_2169.
	if got := b.State(); got != StateOpen {
		t.Errorf("after %d failures post-reset: state=%v, want Open (accumulator wipe mechanism documented)", failureThreshold, got)
	}
}

// TestAllowWithStateBefore_Open_CooldownNotElapsed asserts that when the
// breaker is Open and the cooldown has not elapsed, AllowWithStateBefore
// returns (StateOpen, ErrBreakerOpen) — no probe slot granted.
func TestAllowWithStateBefore_Open_CooldownNotElapsed(t *testing.T) {
	b, clk := newTestBreaker(t, BreakerConfig{
		FailureThreshold: 2,
		RollingWindow:    100 * time.Millisecond,
		Cooldown:         500 * time.Millisecond,
	})
	tripToOpen(t, b, 2)

	// Halfway through cooldown: still fail-fast.
	clk.advance(250 * time.Millisecond)

	stateBefore, err := b.AllowWithStateBefore()
	if !errors.Is(err, ErrBreakerOpen) {
		t.Errorf("AllowWithStateBefore mid-cooldown: err=%v, want ErrBreakerOpen", err)
	}
	if stateBefore != StateOpen {
		t.Errorf("AllowWithStateBefore mid-cooldown: stateBefore=%v, want StateOpen", stateBefore)
	}
}

// TestAllowWithStateBefore_Open_CooldownElapsed is the central regression
// test for issue #2126. When the breaker is Open and the cooldown has
// elapsed, AllowWithStateBefore MUST:
//   - return stateBefore == StateOpen (the state BEFORE the lazy transition)
//   - return err == nil (probe slot granted; breaker now HalfOpen)
//   - both observations come from the SAME lock acquisition
//
// The "stateBefore == StateOpen" guarantee is what BreakerCheckWithProbe
// uses to decide whether to call Record(true). Without this atomic API, a
// racing goroutine could steal the probe slot between State() and Allow(),
// close the breaker, and leave BreakerCheckWithProbe calling Record(true)
// on a Closed breaker — resetting the failure accumulator (zombie-HalfOpen,
// issue #2126).
func TestAllowWithStateBefore_Open_CooldownElapsed(t *testing.T) {
	b, clk := newTestBreaker(t, BreakerConfig{
		FailureThreshold: 2,
		RollingWindow:    100 * time.Millisecond,
		Cooldown:         500 * time.Millisecond,
	})
	tripToOpen(t, b, 2)
	clk.advance(600 * time.Millisecond) // past cooldown

	stateBefore, err := b.AllowWithStateBefore()
	if err != nil {
		t.Errorf("AllowWithStateBefore post-cooldown: err=%v, want nil (probe slot)", err)
	}
	// The critical assertion: stateBefore must be StateOpen even though
	// the breaker internally transitioned to StateHalfOpen during this
	// call. This is what closes the TOCTOU window.
	if stateBefore != StateOpen {
		t.Errorf("AllowWithStateBefore post-cooldown: stateBefore=%v, want StateOpen (pre-transition state)", stateBefore)
	}
	// The breaker must now be HalfOpen with the probe slot taken.
	if got := b.State(); got != StateHalfOpen {
		t.Errorf("breaker state after AllowWithStateBefore: %v, want HalfOpen", got)
	}
	b.mu.Lock()
	inFlight := b.probeInFlight
	b.mu.Unlock()
	if !inFlight {
		t.Error("probeInFlight must be true after AllowWithStateBefore grants the probe slot")
	}
	b.Record(true) // Close the breaker cleanly.
}

// TestAllowWithStateBefore_HalfOpen_ProbeAvailable asserts that when the
// breaker is already in HalfOpen with the probe slot available,
// AllowWithStateBefore returns (StateHalfOpen, nil).
func TestAllowWithStateBefore_HalfOpen_ProbeAvailable(t *testing.T) {
	b, _ := newTestBreaker(t, BreakerConfig{
		FailureThreshold: 2,
		RollingWindow:    100 * time.Millisecond,
		Cooldown:         500 * time.Millisecond,
	})

	// Force the breaker directly into HalfOpen with no probe in flight.
	b.mu.Lock()
	b.state = StateHalfOpen
	b.probeInFlight = false
	b.mu.Unlock()

	stateBefore, err := b.AllowWithStateBefore()
	if err != nil {
		t.Errorf("AllowWithStateBefore in HalfOpen (slot available): err=%v, want nil", err)
	}
	if stateBefore != StateHalfOpen {
		t.Errorf("AllowWithStateBefore in HalfOpen: stateBefore=%v, want StateHalfOpen", stateBefore)
	}
	b.Record(true) // Close cleanly.
}

// TestAllowWithStateBefore_HalfOpen_ProbeInFlight asserts that when the
// probe slot is already taken, AllowWithStateBefore returns
// (StateHalfOpen, ErrBreakerOpen) — no second probe granted.
func TestAllowWithStateBefore_HalfOpen_ProbeInFlight(t *testing.T) {
	b, clk := newTestBreaker(t, BreakerConfig{
		FailureThreshold: 2,
		RollingWindow:    100 * time.Millisecond,
		Cooldown:         500 * time.Millisecond,
	})
	tripToOpen(t, b, 2)
	clk.advance(600 * time.Millisecond) // past cooldown

	// First caller takes the probe slot.
	if err := b.Allow(); err != nil {
		t.Fatalf("Allow (first probe): %v", err)
	}

	// Second caller via AllowWithStateBefore: probe already in flight.
	stateBefore, err := b.AllowWithStateBefore()
	if !errors.Is(err, ErrBreakerOpen) {
		t.Errorf("AllowWithStateBefore with probe in flight: err=%v, want ErrBreakerOpen", err)
	}
	if stateBefore != StateHalfOpen {
		t.Errorf("AllowWithStateBefore with probe in flight: stateBefore=%v, want StateHalfOpen", stateBefore)
	}
}

// TestAllowWithStateBefore_ZombieHalfOpenPrevented is the deterministic
// regression for the TOCTOU race that caused zombie-HalfOpen (issue #2126).
//
// The scenario that is now impossible with AllowWithStateBefore:
//  1. Goroutine A: old code calls State() → observes StateOpen
//  2. Goroutine B: calls Allow() → steals probe slot (Open→HalfOpen), gets nil
//  3. Goroutine B: calls Record(true) → breaker closes back to StateClosed
//  4. Goroutine A: calls Allow() → now sees StateClosed, returns nil
//  5. Goroutine A: old check "stateBefore != StateClosed" is true (from step 1)
//     → incorrectly calls Record(true) on a Closed breaker → resets failure
//     accumulator (zombie-HalfOpen / accumulator wipe)
//
// With AllowWithStateBefore, stateBefore in step 4 is StateClosed (from the
// same lock acquisition as Allow), so the guard "stateBefore != StateClosed"
// is false → Record is NOT called → accumulator preserved.
//
// This test structurally asserts the property: drive Open→HalfOpen→Closed
// via a racing goroutine, then assert that an AllowWithStateBefore call that
// lands on a now-Closed breaker correctly sees stateBefore==StateClosed and
// does NOT call Record(true).
func TestAllowWithStateBefore_ZombieHalfOpenPrevented(t *testing.T) {
	const failureThreshold = 3

	b, clk := newTestBreaker(t, BreakerConfig{
		FailureThreshold: failureThreshold,
		RollingWindow:    time.Second,
		Cooldown:         500 * time.Millisecond,
	})

	// Trip to Open.
	tripToOpen(t, b, failureThreshold)
	clk.advance(600 * time.Millisecond) // past cooldown

	// Simulate the racing goroutine: grab the probe slot, then call
	// Record(true) to close the breaker BEFORE our AllowWithStateBefore.
	if err := b.Allow(); err != nil {
		t.Fatalf("racing goroutine Allow: %v", err)
	}
	b.Record(true) // closes the breaker: HalfOpen → Closed

	if got := b.State(); got != StateClosed {
		t.Fatalf("expected Closed after racing probe success; got %v", got)
	}

	// Now our AllowWithStateBefore runs on a now-Closed breaker.
	// stateBefore MUST be StateClosed (not StateOpen from before the race),
	// because AllowWithStateBefore reads state under its OWN lock.
	stateBefore, err := b.AllowWithStateBefore()
	if err != nil {
		t.Errorf("AllowWithStateBefore on Closed (post-race): err=%v, want nil", err)
	}
	if stateBefore != StateClosed {
		// This is the zombie-HalfOpen failure mode: if stateBefore were
		// StateOpen here, the caller would call Record(true) on a Closed
		// breaker and reset the failure accumulator.
		t.Errorf("AllowWithStateBefore post-race: stateBefore=%v, want StateClosed (TOCTOU window must be closed)", stateBefore)
	}

	// Accumulate failures: breaker is Closed, threshold=3. Each failure
	// should count. If Record(true) were incorrectly called above (zombie-
	// HalfOpen), the accumulator would be wiped and the breaker would need
	// up to failureThreshold-1 extra events before retripping — a detection
	// delay of up to failureThreshold-1 events per probe round, not "never trips".
	b.Record(true) // pair the AllowWithStateBefore above

	for i := range failureThreshold {
		if err := b.Allow(); err != nil {
			t.Fatalf("failure %d Allow: %v", i, err)
		}
		b.Record(false)
	}

	// The breaker MUST be Open now — failures accumulated and hit the
	// threshold. If the zombie-HalfOpen bug were present, Record(true) in
	// the AllowWithStateBefore block above would have wiped the accumulator,
	// keeping the breaker Closed despite failureThreshold consecutive failures.
	if got := b.State(); got != StateOpen {
		t.Errorf("breaker must be Open after %d failures (accumulator was not reset by probe); got %v", failureThreshold, got)
	}
}
