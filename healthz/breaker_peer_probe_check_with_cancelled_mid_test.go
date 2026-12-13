package healthz

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/resilience"
)

// breaker_peer_probe_check_with_cancelled_mid_test.go — BreakerCheckWithPeerProbe
// recorded every probe error as a peer failure, including the error of a
// probe whose READINESS request was cancelled or timed out mid-flight (the
// kubelet's 1s readiness timeout against a healthy-but-slow peer). That
// error says nothing about the peer, yet it re-opened the breaker for a
// full cooldown, every cooldown, so the service stayed not-ready with its
// peer up. A dead caller ctx must give the probe slot back unrecorded
// (Breaker.ReleaseToken), like the gRPC/HTTP transports do.

// blockingProbe waits for its ctx and returns its error, signalling when
// it has started.
func blockingProbe(started chan<- struct{}) func(context.Context) error {
	return func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
}

// assertFreshProbeSlot fails unless the breaker is HalfOpen and grants a
// fresh probe slot, which it then hands back.
func assertFreshProbeSlot(t *testing.T, b *resilience.Breaker) {
	t.Helper()
	if got := b.State(); got != resilience.StateHalfOpen {
		t.Fatalf("state=%v, want HalfOpen (no verdict recorded)", got)
	}
	tok, err := b.AllowToken()
	if err != nil || !tok.Probe() {
		t.Fatalf("next AllowToken = probe %v, err %v; want a fresh probe slot", tok.Probe(), err)
	}
	b.ReleaseToken(tok)
}

func TestBreakerCheckWithPeerProbe_CancelledMidProbeRecordsNothing(t *testing.T) {
	b := trippedBreakerWithCooldown(t, time.Second)
	started := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- BreakerCheckWithPeerProbe("ledger", b, blockingProbe(started)).Probe(ctx) }()
	<-started
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled mid-probe: err=%v, want context.Canceled", err)
	}
	assertFreshProbeSlot(t, b)
}

func TestBreakerCheckWithPeerProbe_ReadinessTimeoutMidProbeRecordsNothing(t *testing.T) {
	b := trippedBreakerWithCooldown(t, time.Second)
	started := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := BreakerCheckWithPeerProbe("ledger", b, blockingProbe(started)).Probe(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("readiness timeout mid-probe: err=%v, want context.DeadlineExceeded", err)
	}
	assertFreshProbeSlot(t, b)
}

// TestBreakerCheckWithPeerProbe_ProbeOwnTimeoutStillFails: the control —
// with the caller's ctx live, a probe error counts against the peer, even
// a context.DeadlineExceeded from the probe's OWN client timeout.
func TestBreakerCheckWithPeerProbe_ProbeOwnTimeoutStillFails(t *testing.T) {
	for name, probeErr := range map[string]error{
		"plain error":      errors.New("connection refused"),
		"own client timer": context.DeadlineExceeded,
	} {
		t.Run(name, func(t *testing.T) {
			b := trippedBreakerWithCooldown(t, time.Second)
			probe, calls := countingProbe(probeErr)
			if err := BreakerCheckWithPeerProbe("ledger", b, probe).Probe(context.Background()); err == nil {
				t.Fatal("a failing probe with a live ctx must report not-ready")
			}
			if *calls != 1 || b.State() != resilience.StateOpen {
				t.Fatalf("calls=%d state=%v, want 1 / Open (the failure is recorded)", *calls, b.State())
			}
		})
	}
}
