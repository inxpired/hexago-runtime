package resilience

import (
	"errors"
	"testing"
	"time"
)

// #5634: a generated client's per-attempt budget (DefaultRPCTimeout, 30s)
// equals DefaultCooldown (30s), and a HalfOpen probe counted as abandoned at
// >= Cooldown. A probe to a stalled peer hit its budget at the very instant
// it went stale, so a request arriving then re-granted the slot, moved the
// generation, and the stalled probe's FAILURE was dropped as a stale token:
// the breaker stayed HalfOpen, re-probing once per Cooldown, instead of
// going back to Open. A probe is now abandoned only after Cooldown plus one
// attempt budget (probeStaleGrace).

// TestBreaker_StalledProbeFailureNotDroppedAtCooldown_5634 (P1) is the #5634
// regression: exactly one Cooldown after the probe was granted it is still
// live, so a new request fails fast and the probe's failure re-opens the
// breaker.
func TestBreaker_StalledProbeFailureNotDroppedAtCooldown_5634(t *testing.T) {
	b, clk := newTestBreaker(t, BreakerConfig{FailureThreshold: 1, Cooldown: tokenCooldown})
	probe := tripToHalfOpenProbe(t, b, clk)
	clk.advance(tokenCooldown) // the probe's attempt budget runs out now
	if _, err := b.AllowToken(); !errors.Is(err, ErrBreakerOpen) {
		t.Fatalf("a probe one Cooldown old is still live: AllowToken err=%v, want ErrBreakerOpen (#5634)", err)
	}
	b.RecordToken(probe, false)
	if got := b.State(); got != StateOpen {
		t.Fatalf("the stalled probe's failure was dropped: state=%v, want Open (#5634)", got)
	}
	clk.advance(tokenCooldown - time.Nanosecond)
	if _, err := b.AllowToken(); !errors.Is(err, ErrBreakerOpen) {
		t.Fatalf("the recorded failure must re-open for a full Cooldown: AllowToken err=%v", err)
	}
}

// TestBreaker_LeakedProbeReissuedAfterGrace_5634 (P2): a probe never
// recorded is re-issued once Cooldown plus one attempt budget has passed,
// and the leaked token is then ignored.
func TestBreaker_LeakedProbeReissuedAfterGrace_5634(t *testing.T) {
	b, clk := newTestBreaker(t, BreakerConfig{FailureThreshold: 1, Cooldown: tokenCooldown})
	leaked := tripToHalfOpenProbe(t, b, clk)
	clk.advance(tokenCooldown + DefaultRPCTimeout)
	reissued, err := b.AllowToken()
	if err != nil || !reissued.Probe() {
		t.Fatalf("a leaked probe must be re-issued after Cooldown + DefaultRPCTimeout: tok=%+v err=%v", reissued, err)
	}
	b.RecordToken(leaked, false)
	if got := b.State(); got != StateHalfOpen {
		t.Fatalf("the leaked probe's late failure moved state to %v; want HalfOpen", got)
	}
	b.RecordToken(reissued, true)
	if got := b.State(); got != StateClosed {
		t.Fatalf("the re-issued probe's success: state=%v, want Closed", got)
	}
}

// TestBreaker_ProbeGraceBoundary_5634 (P3) pins the threshold: one
// nanosecond short of Cooldown + DefaultRPCTimeout the probe is live; at it
// the slot is re-granted.
func TestBreaker_ProbeGraceBoundary_5634(t *testing.T) {
	b, clk := newTestBreaker(t, BreakerConfig{FailureThreshold: 1, Cooldown: tokenCooldown})
	tripToHalfOpenProbe(t, b, clk)
	clk.advance(tokenCooldown + DefaultRPCTimeout - time.Nanosecond)
	if _, err := b.AllowToken(); !errors.Is(err, ErrBreakerOpen) {
		t.Fatalf("1ns before Cooldown + DefaultRPCTimeout: AllowToken err=%v, want ErrBreakerOpen", err)
	}
	clk.advance(time.Nanosecond)
	if tok, err := b.AllowToken(); err != nil || !tok.Probe() {
		t.Fatalf("at Cooldown + DefaultRPCTimeout the probe must be re-granted: tok=%+v err=%v", tok, err)
	}
}
