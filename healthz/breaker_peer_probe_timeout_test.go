package healthz

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/resilience"
)

// breaker_peer_probe_timeout_test.go — #5573 follow-up (B14a second
// security review, F2). #5573 made a cancelled readiness request "no
// verdict": the probe slot is handed back unrecorded. But the check also
// read the registry's OWN per-check timeout (probeOne, DefaultProbeTimeout)
// as a cancelled request, and the generated peer probe is an HTTPGetCheck
// on http.DefaultClient, whose only deadline is that timeout. So a peer
// that black-holes requests never re-opened the breaker from /readyz:
// every readiness call spent the full timeout against the dead peer and
// handed the slot back. The registry's timeout is a verdict on the peer;
// only a cancelled parent (the client went away) is not.

// signallingCheck runs check and reports its outcome on the returned
// channel, so a test can wait for the check goroutine probeOne abandons at
// its deadline to record its verdict.
func signallingCheck(check Check) (Check, <-chan error) {
	finished := make(chan error, 1)
	return CheckFunc(check.Name(), func(ctx context.Context) error {
		err := check.Probe(ctx)
		finished <- err
		return err
	}), finished
}

func waitCheck(t *testing.T, finished <-chan error) error {
	t.Helper()
	select {
	case err := <-finished:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("the breaker check never returned after its probe context ended")
		return nil
	}
}

// verdictTestCooldown is the breaker cooldown of the probe-timeout verdict
// test. The second readiness call must land inside the cooldown that the
// first call's timeout verdict starts; on a contended CI runner the gap
// between the two (the abandoned check goroutine recording its verdict,
// then the next probeOne) is unbounded in principle, so the window is
// wide: two seconds, against the 20ms probe timeout. The setup waits it
// out only once (halfOpenAfterCooldown), so the test costs one cooldown.
const verdictTestCooldown = 2 * time.Second

// halfOpenAfterCooldown returns a breaker tripped Open whose cooldown has
// just elapsed, so its next admission is the HalfOpen probe. Unlike
// trippedBreakerWithCooldown it sleeps exactly one cooldown: the breaker
// compares monotonic readings, and time.Sleep(d) never returns before d
// has passed.
func halfOpenAfterCooldown(t *testing.T, cooldown time.Duration) *resilience.Breaker {
	t.Helper()
	b, err := resilience.NewBreaker(resilience.BreakerConfig{
		FailureThreshold: 1,
		RollingWindow:    5 * time.Second,
		Cooldown:         cooldown,
	})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}
	recordOutcome(t, b, false)
	if got := b.State(); got != resilience.StateOpen {
		t.Fatalf("setup: state=%v, want Open", got)
	}
	time.Sleep(cooldown)
	return b
}

// TestBreakerCheckWithPeerProbe_ProbeTimeoutIsAVerdict: a black-holing
// peer (the probe blocks until its context ends) run through the
// registry's probeOne with its own timeout re-opens the breaker, so the
// next /readyz inside the cooldown fails fast without probing again.
func TestBreakerCheckWithPeerProbe_ProbeTimeoutIsAVerdict(t *testing.T) {
	b := halfOpenAfterCooldown(t, verdictTestCooldown)
	calls := 0
	check, finished := signallingCheck(BreakerCheckWithPeerProbe("ledger", b, func(ctx context.Context) error {
		calls++
		<-ctx.Done()
		return ctx.Err()
	}))

	if err := probeOne(context.Background(), check, 20*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("probeOne: err=%v, want context.DeadlineExceeded", err)
	}
	checkErr := waitCheck(t, finished)
	if got := b.State(); got != resilience.StateOpen {
		t.Fatalf("after a probe that outlived the registry timeout: state=%v, want Open (a timeout is a peer failure)", got)
	}
	if checkErr == nil || !strings.Contains(checkErr.Error(), "half-open probe failed") {
		t.Fatalf("check err=%v, want the half-open probe failure", checkErr)
	}

	// Inside the cooldown the next readiness call fails fast: no second
	// probe against the dead peer.
	if err := probeOne(context.Background(), check, 20*time.Millisecond); err == nil {
		t.Fatal("readiness inside the cooldown reported ready")
	}
	_ = waitCheck(t, finished)
	if calls != 1 {
		t.Fatalf("probe calls=%d, want 1 (the re-opened breaker gates the next probe for a cooldown)", calls)
	}
}

// TestBreakerCheckWithPeerProbe_ClientDisconnectThroughRegistryIsNoVerdict:
// the control. When the PARENT context (the /readyz request) is cancelled
// mid-probe, nothing is learned about the peer: the slot is handed back
// unrecorded and the breaker stays HalfOpen (#5573).
func TestBreakerCheckWithPeerProbe_ClientDisconnectThroughRegistryIsNoVerdict(t *testing.T) {
	b := trippedBreakerWithCooldown(t, 20*time.Millisecond)
	started := make(chan struct{})
	check, finished := signallingCheck(BreakerCheckWithPeerProbe("ledger", b, blockingProbe(started)))
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()

	if err := probeOne(parent, check, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("probeOne: err=%v, want context.Canceled", err)
	}
	if err := waitCheck(t, finished); !errors.Is(err, context.Canceled) {
		t.Fatalf("check err=%v, want context.Canceled", err)
	}
	assertFreshProbeSlot(t, b)
}
