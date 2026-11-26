package healthz

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/resilience"
)

// breaker_peer_probe_5421_test.go — #5421: BreakerCheckWithProbe "probed" a
// HalfOpen breaker by recording a SYNTHETIC success with no outbound call, so
// a dead peer's breaker closed every cooldown and /readyz turned green.
// BreakerCheckWithPeerProbe runs a real probe and records its outcome; with no
// probe target configured it keeps the synthetic success (the #1037 deadlock
// break) and logs a WARN (#5421).

const peerProbeCooldown = 20 * time.Millisecond

// trippedBreaker returns a threshold-1 breaker that is Open and whose short
// cooldown has already elapsed, so the next admission grants the probe slot.
func trippedBreaker(t *testing.T) *resilience.Breaker {
	t.Helper()
	return trippedBreakerWithCooldown(t, peerProbeCooldown)
}

// trippedBreakerWithCooldown is [trippedBreaker] with an explicit cooldown.
// The breaker's clock is unexported outside resilience, so these
// tests run on the real clock: a test that asserts something happens INSIDE a
// fresh cooldown needs a cooldown wide enough that a descheduled goroutine on
// a contended CI host cannot sleep through it.
func trippedBreakerWithCooldown(t *testing.T, cooldown time.Duration) *resilience.Breaker {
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
	time.Sleep(2 * cooldown)
	return b
}

// countingProbe returns a probe that returns err and counts its calls.
func countingProbe(err error) (func(context.Context) error, *int) {
	n := 0
	return func(context.Context) error { n++; return err }, &n
}

// captureWarn routes the peer-probe WARN into a buffer for the test's
// duration. Not parallel-safe by design (the tests in this package are
// serial).
func captureWarn(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	peerProbeLogger.Store(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { peerProbeLogger.Store(nil) })
	return &buf
}

// TestBreakerCheckWithProbe_DeadPeerStillClosesBreaker pins the deprecated
// behaviour this issue is about, so the contrast with the successor stays
// visible: the synthetic probe closes the breaker of a dead peer.
func TestBreakerCheckWithProbe_DeadPeerStillClosesBreaker(t *testing.T) {
	b := trippedBreaker(t)
	if err := BreakerCheckWithProbe("ledger", b).Probe(context.Background()); err != nil {
		t.Fatalf("deprecated check: %v", err)
	}
	if got := b.State(); got != resilience.StateClosed {
		t.Fatalf("deprecated synthetic probe: state=%v, want Closed (the #5421 bug, pinned)", got)
	}
}

func TestBreakerCheckWithPeerProbe_DeadPeerKeepsBreakerOpen(t *testing.T) {
	// A wide cooldown: the second Probe below must land INSIDE the cooldown
	// the failed probe starts, which a 20ms window cannot promise under load.
	b := trippedBreakerWithCooldown(t, 500*time.Millisecond)
	probe, calls := countingProbe(errors.New("dial tcp 127.0.0.1:1: connect: connection refused"))
	c := BreakerCheckWithPeerProbe("ledger", b, probe)

	err := c.Probe(context.Background())
	if err == nil {
		t.Fatal("a dead peer must keep /readyz not-ready")
	}
	if !strings.Contains(err.Error(), "circuit breaker ledger: half-open probe failed") ||
		!strings.Contains(err.Error(), "connection refused") {
		t.Errorf("error must name the breaker and wrap the probe failure: %v", err)
	}
	if *calls != 1 {
		t.Errorf("probe calls = %d, want 1", *calls)
	}
	if got := b.State(); got != resilience.StateOpen {
		t.Fatalf("dead peer: state=%v, want Open (a real failed probe re-opens)", got)
	}
	// The next /readyz inside the fresh cooldown fails fast without probing.
	if err := c.Probe(context.Background()); err == nil || !errors.Is(err, resilience.ErrBreakerOpen) {
		t.Errorf("inside the new cooldown: err=%v, want ErrBreakerOpen", err)
	}
	if *calls != 1 {
		t.Errorf("probe ran inside the cooldown: calls = %d, want 1", *calls)
	}
}

func TestBreakerCheckWithPeerProbe_LivePeerCloses(t *testing.T) {
	b := trippedBreaker(t)
	probe, calls := countingProbe(nil)
	if err := BreakerCheckWithPeerProbe("ledger", b, probe).Probe(context.Background()); err != nil {
		t.Fatalf("live peer: %v", err)
	}
	if *calls != 1 {
		t.Errorf("probe calls = %d, want 1", *calls)
	}
	if got := b.State(); got != resilience.StateClosed {
		t.Fatalf("live peer: state=%v, want Closed", got)
	}
}

func TestBreakerCheckWithPeerProbe_ClosedDoesNotCallProbeOrResetAccumulator(t *testing.T) {
	const threshold = 3
	b, err := resilience.NewBreaker(resilience.BreakerConfig{FailureThreshold: threshold, RollingWindow: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	for range threshold - 1 {
		recordOutcome(t, b, false)
	}
	probe, calls := countingProbe(nil)
	c := BreakerCheckWithPeerProbe("ledger", b, probe)
	for i := range 3 {
		if err := c.Probe(context.Background()); err != nil {
			t.Fatalf("probe %d on a Closed breaker: %v", i, err)
		}
	}
	if *calls != 0 {
		t.Errorf("a Closed breaker must not call the peer probe: calls = %d", *calls)
	}
	recordOutcome(t, b, false) // the threshold-th failure
	if got := b.State(); got != resilience.StateOpen {
		t.Fatalf("readyz on a Closed breaker reset the failure accumulator: state=%v, want Open", got)
	}
}

// TestBreakerCheckWithPeerProbe_NoTargetKeepsSyntheticSuccess is the owner
// ruling for #5421: with no peer probe target configured the check keeps the
// synthetic success (so an unset <PEER>_HEALTHZ_URL cannot recreate the #1037
// deadlock) and warns.
func TestBreakerCheckWithPeerProbe_NoTargetKeepsSyntheticSuccess(t *testing.T) {
	warn := captureWarn(t)
	b := trippedBreaker(t)
	noTarget := HTTPGetCheck("ledger-liveness", nil, "").Probe
	if err := BreakerCheckWithPeerProbe("ledger", b, noTarget).Probe(context.Background()); err != nil {
		t.Fatalf("no probe target: err=%v, want nil (synthetic success)", err)
	}
	if got := b.State(); got != resilience.StateClosed {
		t.Fatalf("no probe target: state=%v, want Closed (#1037 deadlock break kept)", got)
	}
	out := warn.String()
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "breaker=ledger") || !strings.Contains(out, "url is empty") {
		t.Errorf("expected one WARN naming the breaker and the missing target, got %q", out)
	}
}

// TestBreakerCheckWithPeerProbe_UnannouncedPeerFileIsNoTarget: a peer-URL
// file (#4870) that does not exist yet is "no target yet", not a dead peer.
func TestBreakerCheckWithPeerProbe_UnannouncedPeerFileIsNoTarget(t *testing.T) {
	_ = captureWarn(t)
	t.Setenv("HEXAGO_PEER_URL_FILE_LEDGER", filepath.Join(t.TempDir(), "not-written-yet"))
	b := trippedBreaker(t)
	probe := HTTPGetCheck("ledger-liveness", nil, "").Probe
	if err := BreakerCheckWithPeerProbe("ledger", b, probe).Probe(context.Background()); err != nil {
		t.Fatalf("unannounced peer file: err=%v, want nil", err)
	}
	if got := b.State(); got != resilience.StateClosed {
		t.Fatalf("unannounced peer file: state=%v, want Closed", got)
	}
}

func TestBreakerCheckWithPeerProbe_ProbePanicRecordsFailureAndRepanics(t *testing.T) {
	b := trippedBreaker(t)
	c := BreakerCheckWithPeerProbe("ledger", b, func(context.Context) error { panic("probe exploded") })
	func() {
		defer func() {
			if r := recover(); r != "probe exploded" {
				t.Fatalf("panic must propagate unchanged, recovered %v", r)
			}
		}()
		_ = c.Probe(context.Background())
	}()
	if got := b.State(); got != resilience.StateOpen {
		t.Fatalf("panicking probe: state=%v, want Open (failure recorded, slot not leaked)", got)
	}
}

func TestBreakerCheckWithPeerProbe_NilArgsError(t *testing.T) {
	b, err := resilience.NewBreaker(resilience.BreakerConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if err := BreakerCheckWithPeerProbe("x", nil, func(context.Context) error { return nil }).Probe(context.Background()); err == nil {
		t.Error("nil breaker: want an error")
	}
	if err := BreakerCheckWithPeerProbe("x", b, nil).Probe(context.Background()); err == nil {
		t.Error("nil probe: want an error")
	}
}

func TestBreakerCheckWithPeerProbe_CancelledCtxTouchesNothing(t *testing.T) {
	b := trippedBreaker(t)
	probe, calls := countingProbe(nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := BreakerCheckWithPeerProbe("ledger", b, probe).Probe(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ctx: err=%v, want context.Canceled", err)
	}
	if *calls != 0 || b.State() != resilience.StateOpen {
		t.Fatalf("cancelled ctx touched the breaker: calls=%d state=%v", *calls, b.State())
	}
}

func TestHTTPGetCheck_EmptyURLIsErrNoProbeTarget(t *testing.T) {
	err := HTTPGetCheck("x-liveness", nil, "").Probe(context.Background())
	if !errors.Is(err, ErrNoProbeTarget) {
		t.Fatalf("empty url: err=%v, want errors.Is ErrNoProbeTarget", err)
	}
	if err.Error() != "url is empty" {
		t.Errorf("message changed: %q, want %q", err.Error(), "url is empty")
	}
}

func TestHTTPGetCheck_UnreadablePeerFileIsErrNoProbeTarget(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "peer.url")
	t.Setenv("HEXAGO_PEER_URL_FILE_X", missing)
	err := HTTPGetCheck("x-liveness", nil, "").Probe(context.Background())
	if !errors.Is(err, ErrNoProbeTarget) {
		t.Fatalf("missing peer file: err=%v, want errors.Is ErrNoProbeTarget", err)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the underlying cause must stay reachable: %v", err)
	}
	if !strings.Contains(err.Error(), "not readable yet") {
		t.Errorf("message changed: %q", err.Error())
	}
	// A reachable-but-failing target is a real verdict, NOT ErrNoProbeTarget.
	if err := HTTPGetCheck("y", nil, "http://127.0.0.1:1/healthz").Probe(context.Background()); err == nil || errors.Is(err, ErrNoProbeTarget) {
		t.Errorf("a configured, unreachable URL must be a real failure: %v", err)
	}
}
