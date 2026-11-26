package resilience

import (
	"errors"
	"testing"
	"time"
)

// breaker_token_test.go — #5446: a breaker outcome must be correlated with
// the admission it reports on. The legacy Allow/Record pair acted on the
// CURRENT state, so a slow call admitted while Closed that finished after
// the breaker had tripped and entered HalfOpen closed the breaker ahead of
// the real probe. These tests pin the token API (AllowToken / RecordToken /
// ReleaseToken) that replaces it, and pin the deprecated pair's unchanged
// behaviour so existing callers see no silent semantic shift.

// tokenCooldown is the Cooldown every token test configures.
const tokenCooldown = 500 * time.Millisecond

// tripToHalfOpenProbe trips a threshold-1 breaker (configured with
// tokenCooldown) with a fresh token, waits out the cooldown and returns the
// probe token the next AllowToken grants.
func tripToHalfOpenProbe(t *testing.T, b *Breaker, clk *fakeClock) Token {
	t.Helper()
	trip, err := b.AllowToken()
	if err != nil {
		t.Fatalf("trip AllowToken: %v", err)
	}
	b.RecordToken(trip, false)
	if got := b.State(); got != StateOpen {
		t.Fatalf("after threshold failure state=%v, want Open", got)
	}
	clk.advance(tokenCooldown + time.Millisecond)
	probe, err := b.AllowToken()
	if err != nil {
		t.Fatalf("probe AllowToken after cooldown: %v", err)
	}
	if !probe.Probe() {
		t.Fatalf("token granted after cooldown must hold the probe slot")
	}
	return probe
}

func TestBreaker_StaleClosedSuccessCannotCloseHalfOpen(t *testing.T) {
	const cooldown = tokenCooldown
	b, clk := newTestBreaker(t, BreakerConfig{FailureThreshold: 1, Cooldown: cooldown})

	// A: a slow call admitted while Closed.
	stale, err := b.AllowToken()
	if err != nil {
		t.Fatalf("AllowToken (Closed): %v", err)
	}
	if stale.Probe() {
		t.Fatal("a Closed admission must not hold the probe slot")
	}
	// Other calls trip the breaker; after the cooldown B takes the probe.
	probe := tripToHalfOpenProbe(t, b, clk)

	// A finishes successfully — it must NOT close the breaker or free the
	// probe slot that B holds.
	b.RecordToken(stale, true)
	if got := b.State(); got != StateHalfOpen {
		t.Fatalf("stale Closed-epoch success moved state to %v; want HalfOpen until the probe reports", got)
	}
	if _, err := b.AllowToken(); !errors.Is(err, ErrBreakerOpen) {
		t.Fatalf("probe slot must still be held after a stale record: got %v, want ErrBreakerOpen", err)
	}
	// B's real verdict decides.
	b.RecordToken(probe, false)
	if got := b.State(); got != StateOpen {
		t.Fatalf("probe failure state=%v, want Open", got)
	}
}

// TestBreaker_LegacyRecordStillActsOnCurrentState pins the deprecated pair:
// Record keeps its uncorrelated current-state semantics (that is the
// documented reason it is deprecated), so code still calling it sees no
// behaviour change.
func TestBreaker_LegacyRecordStillActsOnCurrentState(t *testing.T) {
	const cooldown = tokenCooldown
	b, clk := newTestBreaker(t, BreakerConfig{FailureThreshold: 1, Cooldown: cooldown})
	if err := b.Allow(); err != nil { // the slow call
		t.Fatal(err)
	}
	if err := b.Allow(); err != nil {
		t.Fatal(err)
	}
	b.Record(false) // trip
	clk.advance(cooldown + time.Millisecond)
	if err := b.Allow(); err != nil { // the probe
		t.Fatal(err)
	}
	b.Record(true) // the slow call's late success
	if got := b.State(); got != StateClosed {
		t.Fatalf("legacy Record(true) in HalfOpen: state=%v, want Closed (deprecated behaviour unchanged)", got)
	}
}

func TestBreaker_ZeroTokenIgnored(t *testing.T) {
	const cooldown = tokenCooldown
	b, clk := newTestBreaker(t, BreakerConfig{FailureThreshold: 1, Cooldown: cooldown})

	// Closed: a zero-token failure must not count (threshold is 1).
	b.RecordToken(Token{}, false)
	if got := b.State(); got != StateClosed {
		t.Fatalf("zero-token failure tripped the breaker: state=%v", got)
	}
	// HalfOpen: neither a zero-token success nor a zero-token release may
	// touch the probe slot.
	_ = tripToHalfOpenProbe(t, b, clk)
	b.RecordToken(Token{}, true)
	b.ReleaseToken(Token{})
	if got := b.State(); got != StateHalfOpen {
		t.Fatalf("zero token moved state to %v", got)
	}
	if _, err := b.AllowToken(); !errors.Is(err, ErrBreakerOpen) {
		t.Fatalf("zero token freed the probe slot: got %v", err)
	}
	// A forged probe token with gen 0 is still the zero generation.
	b.RecordToken(Token{probe: true}, true)
	if got := b.State(); got != StateHalfOpen {
		t.Fatalf("gen-0 probe token moved state to %v", got)
	}
}

func TestBreaker_ReleaseTokenFreesProbeWithoutVerdict(t *testing.T) {
	const cooldown = tokenCooldown
	b, clk := newTestBreaker(t, BreakerConfig{FailureThreshold: 1, Cooldown: cooldown})
	released := tripToHalfOpenProbe(t, b, clk)

	b.ReleaseToken(released)
	if got := b.State(); got != StateHalfOpen {
		t.Fatalf("ReleaseToken changed state to %v; want HalfOpen (no verdict)", got)
	}
	next, err := b.AllowToken()
	if err != nil {
		t.Fatalf("after ReleaseToken the next admission must get the probe slot: %v", err)
	}
	if !next.Probe() {
		t.Fatal("the re-granted admission must be a probe")
	}
	// The released token is dead: it can neither close the breaker nor
	// free the new probe's slot.
	b.RecordToken(released, true)
	b.ReleaseToken(released)
	if got := b.State(); got != StateHalfOpen {
		t.Fatalf("released token recorded a verdict: state=%v", got)
	}
	if _, err := b.AllowToken(); !errors.Is(err, ErrBreakerOpen) {
		t.Fatalf("released token freed the new probe's slot: got %v", err)
	}
	b.RecordToken(next, true)
	if got := b.State(); got != StateClosed {
		t.Fatalf("current probe success: state=%v, want Closed", got)
	}
}

// TestBreaker_ReleaseTokenClosedIsNoOp: releasing a Closed admission must
// not reset (or add to) the failure accumulator.
func TestBreaker_ReleaseTokenClosedIsNoOp(t *testing.T) {
	b, _ := newTestBreaker(t, BreakerConfig{FailureThreshold: 2, RollingWindow: time.Minute})
	first, _ := b.AllowToken()
	b.RecordToken(first, false) // 1 of 2
	observe, _ := b.AllowToken()
	b.ReleaseToken(observe)
	second, _ := b.AllowToken()
	b.RecordToken(second, false) // 2 of 2 → trips only if the first failure survived
	if got := b.State(); got != StateOpen {
		t.Fatalf("ReleaseToken on a Closed admission disturbed the accumulator: state=%v, want Open", got)
	}
}

func TestBreaker_StaleClosedFailureNotCountedInNextEpoch(t *testing.T) {
	const cooldown = tokenCooldown
	b, clk := newTestBreaker(t, BreakerConfig{FailureThreshold: 1, RollingWindow: time.Minute, Cooldown: cooldown})
	stale, _ := b.AllowToken() // admitted in the first Closed epoch
	probe := tripToHalfOpenProbe(t, b, clk)
	b.RecordToken(probe, true) // recovered → second Closed epoch
	if got := b.State(); got != StateClosed {
		t.Fatalf("probe success state=%v, want Closed", got)
	}
	b.RecordToken(stale, false) // threshold 1: would trip if counted
	if got := b.State(); got != StateClosed {
		t.Fatalf("a failure from the previous Closed epoch tripped the recovered breaker: state=%v", got)
	}
}

// TestBreaker_AbandonedProbeTokenIgnoredAfterReissue: #5445 re-issues a
// probe slot left unrecorded for a whole Cooldown. The re-issue moves the
// generation, so the abandoned caller's late verdict cannot overrule the
// new probe.
func TestBreaker_AbandonedProbeTokenIgnoredAfterReissue(t *testing.T) {
	const cooldown = tokenCooldown
	b, clk := newTestBreaker(t, BreakerConfig{FailureThreshold: 1, Cooldown: cooldown})
	abandoned := tripToHalfOpenProbe(t, b, clk)
	clk.advance(cooldown + DefaultRPCTimeout) // probe outstanding for a full Cooldown plus one attempt budget (#5634)
	reissued, err := b.AllowToken()
	if err != nil || !reissued.Probe() {
		t.Fatalf("stale probe not re-issued: tok=%+v err=%v", reissued, err)
	}
	b.RecordToken(abandoned, true)
	if got := b.State(); got != StateHalfOpen {
		t.Fatalf("abandoned probe's late success moved state to %v; want HalfOpen", got)
	}
	b.RecordToken(abandoned, false)
	if got := b.State(); got != StateHalfOpen {
		t.Fatalf("abandoned probe's late failure moved state to %v; want HalfOpen", got)
	}
	b.RecordToken(reissued, false)
	if got := b.State(); got != StateOpen {
		t.Fatalf("re-issued probe failure state=%v, want Open", got)
	}
}

// TestBreaker_ClosedTokenRecordsInSameEpoch: the ordinary path — a token
// recorded in the epoch that issued it behaves exactly as Record did.
func TestBreaker_ClosedTokenRecordsInSameEpoch(t *testing.T) {
	b, _ := newTestBreaker(t, BreakerConfig{FailureThreshold: 2, RollingWindow: time.Minute})
	a, _ := b.AllowToken()
	b.RecordToken(a, false)
	ok, _ := b.AllowToken()
	b.RecordToken(ok, true) // a success clears the consecutive failures
	c, _ := b.AllowToken()
	b.RecordToken(c, false)
	if got := b.State(); got != StateClosed {
		t.Fatalf("a success in between must reset the accumulator: state=%v", got)
	}
	d, _ := b.AllowToken()
	b.RecordToken(d, false)
	if got := b.State(); got != StateOpen {
		t.Fatalf("two consecutive same-epoch failures must trip: state=%v", got)
	}
	if tok, err := b.AllowToken(); !errors.Is(err, ErrBreakerOpen) || tok != (Token{}) {
		t.Fatalf("Open fail-fast must return the zero Token and ErrBreakerOpen: tok=%+v err=%v", tok, err)
	}
}
