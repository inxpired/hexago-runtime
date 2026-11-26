package outbox

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/eventbus"
	"github.com/inxpired/hexago-runtime/healthz"
)

// relay_parked_5593_test.go — #5593: delivery does not
// change (a failing event keeps retrying), but the operator can SEE a stuck
// event: the relay warns once when a record crosses an attempt threshold,
// and reports a parked-row count (gauge callback + Health) through the
// optional [Unparker] interface of the built-in stores.

// plainStore hides everything but the [Store] methods of the wrapped store:
// the shape of a project's own Store implementation, which predates
// [Unparker] and must keep compiling and running.
type plainStore struct{ Store }

func warnLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
}

func warnCount(s string) int { return strings.Count(s, warnKeepsFailingMsg) }

// failingRelay enqueues one record and returns a relay whose publisher
// fails every call, with no backoff or ordering hold so each drainAll is
// exactly one failed attempt.
func failingRelay(t *testing.T, store Store, opts ...Option) *Relay {
	t.Helper()
	if err := store.Enqueue(context.Background(), Record{ID: "poison-1", Subject: "s"}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	base := []Option{
		WithRetry(fastRetry(t, 1)),
		WithRequeueBackoff(0, 0),
		WithOrderingHold(0),
	}
	return NewRelay(store, &fakePublisher{failAll: true}, append(base, opts...)...)
}

// TestRelay_WarnsOncePerThresholdCrossing: a record that keeps failing logs
// ONE warning when its attempts reach the threshold, not one per retry.
func TestRelay_WarnsOncePerThresholdCrossing(t *testing.T) {
	var buf bytes.Buffer
	r := failingRelay(t, NewMemStore(), WithLogger(warnLogger(&buf)), WithWarnAfterAttempts(3))
	for i := 1; i <= 8; i++ {
		r.drainAll(context.Background())
		want := 0
		if i >= 3 {
			want = 1
		}
		if got := warnCount(buf.String()); got != want {
			t.Fatalf("after %d failed attempts: %d threshold warnings, want %d\n%s", i, got, want, buf.String())
		}
	}
}

// TestRelay_WarnAfterAttemptsDisabled: n <= 0 turns the warning off.
func TestRelay_WarnAfterAttemptsDisabled(t *testing.T) {
	var buf bytes.Buffer
	r := failingRelay(t, NewMemStore(), WithLogger(warnLogger(&buf)), WithWarnAfterAttempts(0))
	for range 15 {
		r.drainAll(context.Background())
	}
	if got := warnCount(buf.String()); got != 0 {
		t.Fatalf("disabled threshold still warned %d times", got)
	}
}

// TestRelay_DefaultWarnThreshold: with no option the relay warns once at
// DefaultWarnAfterAttempts.
func TestRelay_DefaultWarnThreshold(t *testing.T) {
	var buf bytes.Buffer
	r := failingRelay(t, NewMemStore(), WithLogger(warnLogger(&buf)))
	for range DefaultWarnAfterAttempts + 5 {
		r.drainAll(context.Background())
	}
	if got := warnCount(buf.String()); got != 1 {
		t.Fatalf("default threshold: %d warnings, want exactly 1\n%s", got, buf.String())
	}
}

// TestRelay_ParkedGaugeAndHealth: once a record is parked the relay's
// gauge callback and Health report it; the record is still durable.
func TestRelay_ParkedGaugeAndHealth(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	store := NewMemStore(WithParkAfter(2))
	var seen []int
	r := failingRelay(t, store,
		WithParkedObserver(func(n int) { seen = append(seen, n) }),
		WithParkedRefresh(time.Second))
	r.now = clk.now

	ctx := context.Background()
	r.drainAll(ctx)
	r.drainAll(ctx) // attempts == parkAfter: parked now
	r.refreshParked(ctx)

	h := r.Health(ctx)
	if !h.ParkedSupported || h.Parked != 1 {
		t.Fatalf("Health = %+v, want ParkedSupported with Parked 1", h)
	}
	if len(seen) == 0 || seen[len(seen)-1] != 1 {
		t.Fatalf("gauge observer saw %v, want a final value of 1", seen)
	}

	// Rate limit: a second refresh inside the interval does not re-query.
	before := len(seen)
	r.refreshParked(ctx)
	if len(seen) != before {
		t.Fatal("refreshParked re-queried inside the refresh interval")
	}
	clk.advance(2 * time.Second)
	r.refreshParked(ctx)
	if len(seen) != before+1 {
		t.Fatal("refreshParked did not re-query after the refresh interval")
	}

	// Unpark through the relay's store: the gauge falls back to 0.
	if err := store.Unpark(ctx, []string{"poison-1"}); err != nil {
		t.Fatalf("Unpark: %v", err)
	}
	clk.advance(2 * time.Second)
	r.refreshParked(ctx)
	if h := r.Health(ctx); h.Parked != 0 {
		t.Fatalf("after Unpark Health.Parked = %d, want 0", h.Parked)
	}
}

// TestRelay_CustomStoreWithoutUnparkerStillRuns: a Store that does not
// implement Unparker compiles, drains and reports "parked count
// unsupported" rather than failing.
func TestRelay_CustomStoreWithoutUnparkerStillRuns(t *testing.T) {
	var store Store = plainStore{NewMemStore()}
	if _, ok := store.(Unparker); ok {
		t.Fatal("test setup: plainStore must not implement Unparker")
	}
	if err := store.Enqueue(context.Background(), Record{ID: "ok-1", Subject: "s"}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	pub := &fakePublisher{}
	r := NewRelay(store, pub, WithRetry(fastRetry(t, 1)), WithParkedObserver(func(int) { t.Error("gauge fired for a store with no parked count") }))
	r.drainAll(context.Background())
	r.refreshParked(context.Background())
	if len(pub.calls) != 1 {
		t.Fatalf("published %d records, want 1", len(pub.calls))
	}
	if h := r.Health(context.Background()); h.ParkedSupported {
		t.Fatalf("Health.ParkedSupported = true for a store without Unparker")
	}
}

// TestRelay_HealthCheckParkedUnhealthy: the healthz-shaped check is green by
// default (a parked row is not a reason to pull a pod from traffic) and fails
// only when the operator opts in with a threshold.
func TestRelay_HealthCheckParkedUnhealthy(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore(WithParkAfter(1))
	r := failingRelay(t, store)
	r.drainAll(ctx) // parked at once
	if err := r.HealthCheck().Probe(ctx); err != nil {
		t.Fatalf("default HealthCheck failed on a parked row: %v", err)
	}
	if got := r.HealthCheck().Name(); got != "outbox" {
		t.Fatalf("Name = %q, want outbox", got)
	}
	strict := NewRelay(store, &fakePublisher{}, WithParkedUnhealthy(1))
	if err := strict.HealthCheck().Probe(ctx); err == nil {
		t.Fatal("WithParkedUnhealthy(1): Probe passed with 1 parked row")
	}
	lax := NewRelay(store, &fakePublisher{}, WithParkedUnhealthy(2))
	if err := lax.HealthCheck().Probe(ctx); err != nil {
		t.Fatalf("WithParkedUnhealthy(2): Probe failed with 1 parked row: %v", err)
	}
}

// deferPublisher defers every publish (a subscriber meeting another
// holder's in-flight lease): ErrRetryLater, not a failure.
type deferPublisher struct{}

func (deferPublisher) PublishRaw(context.Context, string, []byte, map[string]string) error {
	return eventbus.RetryLater(0)
}

// TestRelay_WarnsWhenADeferralCrossesTheThreshold: a requeue for ErrRetryLater
// also bumps Attempts, so a record that keeps being deferred warns once too.
func TestRelay_WarnsWhenADeferralCrossesTheThreshold(t *testing.T) {
	var buf bytes.Buffer
	store := NewMemStore()
	if err := store.Enqueue(context.Background(), Record{ID: "defer-1", Subject: "s"}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	r := NewRelay(store, deferPublisher{}, WithRetry(fastRetry(t, 1)), WithRequeueBackoff(0, 0),
		WithLogger(warnLogger(&buf)), WithWarnAfterAttempts(2))
	for range 5 {
		r.drainAll(context.Background())
	}
	if got := warnCount(buf.String()); got != 1 {
		t.Fatalf("deferred record: %d threshold warnings, want 1\n%s", got, buf.String())
	}
}

// RelayCheck satisfies healthz.Check structurally (this package does not
// import healthz).
var _ healthz.Check = RelayCheck{}
