package resilience

import (
	"errors"
	"testing"
	"time"
)

// TestBreaker_HalfOpenAbandonedProbeExpires_5445 pins that a probe whose
// caller never Records (hung call, leaked slot) does not block the peer
// forever: after Cooldown the slot is re-issued to the next caller.
func TestBreaker_HalfOpenAbandonedProbeExpires_5445(t *testing.T) {
	for _, withState := range []bool{false, true} {
		b, clk := newTestBreaker(t, BreakerConfig{
			FailureThreshold: 1,
			RollingWindow:    time.Second,
			Cooldown:         500 * time.Millisecond,
		})
		allow := func() error {
			if withState {
				_, err := b.AllowWithStateBefore()
				return err
			}
			return b.Allow()
		}
		if err := b.Allow(); err != nil {
			t.Fatal(err)
		}
		b.Record(false) // trip Open
		clk.advance(600 * time.Millisecond)
		if err := allow(); err != nil { // probe taken, never recorded
			t.Fatalf("withState=%v probe Allow: %v", withState, err)
		}
		clk.advance(100 * time.Millisecond)
		if err := allow(); !errors.Is(err, ErrBreakerOpen) {
			t.Fatalf("withState=%v fresh probe in flight: got %v, want ErrBreakerOpen", withState, err)
		}
		clk.advance(500*time.Millisecond + DefaultRPCTimeout) // probe now older than Cooldown plus one attempt budget (#5634)
		if err := allow(); err != nil {
			t.Fatalf("withState=%v stale probe not released: %v", withState, err)
		}
		if err := allow(); !errors.Is(err, ErrBreakerOpen) {
			t.Fatalf("withState=%v re-issued probe must again be single-flight: %v", withState, err)
		}
		b.Record(true)
		if got := b.State(); got != StateClosed {
			t.Fatalf("withState=%v state=%v, want Closed after probe success", withState, got)
		}
	}
}
