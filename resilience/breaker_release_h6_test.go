package resilience

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// H6: callers release a probe whose caller hung up, so the breaker's slot
// accounting under ReleaseToken must hold. Companion to breaker_token_test.go.

// TestBreaker_ReleaseTokenIsSingleFlight: releasing the probe frees exactly
// its own slot. A stale released token can neither record a verdict nor free
// the re-granted probe's slot, and a second concurrent probe is never
// admitted.
func TestBreaker_ReleaseTokenIsSingleFlight(t *testing.T) {
	b, clk := newTestBreaker(t, BreakerConfig{FailureThreshold: 1, RollingWindow: time.Minute, Cooldown: time.Second})
	tok, _ := b.AllowToken()
	b.RecordToken(tok, false)
	if b.State() != StateOpen {
		t.Fatal("fixture: not open")
	}
	clk.advance(2 * time.Second)
	p1, err := b.AllowToken()
	if err != nil || !p1.Probe() {
		t.Fatalf("p1 %v %v", p1, err)
	}
	if _, err := b.AllowToken(); !errors.Is(err, ErrBreakerOpen) {
		t.Fatal("second concurrent probe admitted")
	}
	b.ReleaseToken(p1)
	p2, err := b.AllowToken()
	if err != nil || !p2.Probe() {
		t.Fatalf("p2 %v %v", p2, err)
	}
	if _, err := b.AllowToken(); !errors.Is(err, ErrBreakerOpen) {
		t.Fatal("concurrent probe admitted after release")
	}
	b.RecordToken(p1, true) // stale: must be ignored
	if b.State() != StateHalfOpen {
		t.Fatalf("stale released token moved the FSM: %v", b.State())
	}
	b.ReleaseToken(p1) // stale release: must not free p2's slot
	if _, err := b.AllowToken(); !errors.Is(err, ErrBreakerOpen) {
		t.Fatal("stale release freed the live probe's slot")
	}
	b.RecordToken(p2, false)
	if b.State() != StateOpen {
		t.Fatalf("p2 failure: %v", b.State())
	}
}

// TestBreaker_ReleaseTokenConcurrentProbes: under concurrent
// AllowToken/ReleaseToken there is never more than one live probe holder.
func TestBreaker_ReleaseTokenConcurrentProbes(t *testing.T) {
	b, clk := newTestBreaker(t, BreakerConfig{FailureThreshold: 1, RollingWindow: time.Minute, Cooldown: 50 * time.Millisecond})
	tok, _ := b.AllowToken()
	b.RecordToken(tok, false)
	clk.advance(time.Second)
	var holders, maxHolders atomic.Int64
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 2000 {
				tk, err := b.AllowToken()
				if err != nil {
					continue
				}
				h := holders.Add(1)
				for {
					m := maxHolders.Load()
					if h <= m || maxHolders.CompareAndSwap(m, h) {
						break
					}
				}
				holders.Add(-1)
				b.ReleaseToken(tk)
			}
		})
	}
	wg.Wait()
	if m := maxHolders.Load(); m > 1 {
		t.Fatalf("max concurrent probe holders=%d", m)
	}
	if b.State() != StateHalfOpen {
		t.Fatalf("state=%v", b.State())
	}
}
