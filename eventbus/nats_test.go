package eventbus

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/intersvcauth"
	natstest "github.com/nats-io/nats-server/v2/test"
	"github.com/nats-io/nats.go"
)

// Regression tests: NATSBus.Subscribe must use QueueSubscribe
// when NATSConfig.QueueGroup is set so that multi-replica deployments
// process each message exactly once (not N times).

// queueTestEvent is a minimal domain event used exclusively in the
// queue-subscription regression tests.
type queueTestEvent struct {
	ID string `json:"id"`

	occurredAt time.Time
}

func (e queueTestEvent) EventName() string     { return "queue.test.event" }
func (e queueTestEvent) OccurredAt() time.Time { return e.occurredAt }

// TestNATSBus_QueueSubscribe_OnlyOneReplicaHandlesEachMessage asserts the
// core requirement: when two NATSBus instances share the
// same QueueGroup, each published message is delivered to exactly one of
// them (not both). The test confirms that across N publishes the combined
// handler invocation count equals N (not 2N).
//
// Before the fix NATSBus used nc.Subscribe for ALL subscriptions,
// regardless of QueueGroup. Both instances received every message, so
// the total call count was 2N.
func TestNATSBus_QueueSubscribe_OnlyOneReplicaHandlesEachMessage(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("queue.test.event", func() DomainEvent { return queueTestEvent{} })

	const queueGroup = "test-service"
	const numMessages = 5

	// Two "replicas" — two independent NATSBus instances with the same
	// QueueGroup simulating two running copies of the same service.
	replica1, err := NewNATS(newSilentLogger(), NATSConfig{URL: url, QueueGroup: queueGroup, FailFast: true}, registry)
	if err != nil {
		t.Fatalf("NewNATS replica1: %v", err)
	}
	defer replica1.Close()

	replica2, err := NewNATS(newSilentLogger(), NATSConfig{URL: url, QueueGroup: queueGroup, FailFast: true}, registry)
	if err != nil {
		t.Fatalf("NewNATS replica2: %v", err)
	}
	defer replica2.Close()

	// Separate publisher — no queue group on publish side.
	pub, err := NewNATS(newSilentLogger(), NATSConfig{URL: url, FailFast: true}, registry)
	if err != nil {
		t.Fatalf("NewNATS pub: %v", err)
	}
	defer pub.Close()

	var totalCalls atomic.Int64
	handler := func(_ context.Context, _ DomainEvent) error {
		totalCalls.Add(1)
		return nil
	}
	replica1.Subscribe("queue.test.event", handler)
	replica2.Subscribe("queue.test.event", handler)

	// Give NATS time to register both subscriptions on the server.
	time.Sleep(100 * time.Millisecond)

	ctx := context.Background()
	for i := range numMessages {
		ev := queueTestEvent{ID: "msg-" + string(rune('A'+i)), occurredAt: time.Now()}
		if err := pub.Publish(ctx, ev); err != nil {
			t.Fatalf("Publish %d: %v", i, err)
		}
	}

	// Allow delivery time.
	deadline := time.Now().Add(3 * time.Second)
	for totalCalls.Load() < numMessages && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}

	got := totalCalls.Load()
	// With QueueSubscribe exactly one replica handles each message → total == numMessages.
	// Without the fix (plain Subscribe) both replicas fire → total == 2*numMessages.
	if got != numMessages {
		t.Errorf("total handler calls: got %d, want %d (queue semantics: exactly one replica per message)", got, numMessages)
	}
}

// TestNATSBus_Subscribe_BothReplicasReceiveWithoutQueueGroup asserts the
// backward-compatible behavior: when QueueGroup is empty, both subscribers
// receive every message (fan-out / broadcast semantics). This documents
// and pins the pre-existing single-replica / plain-Subscribe path.
func TestNATSBus_Subscribe_BothReplicasReceiveWithoutQueueGroup(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("queue.test.event", func() DomainEvent { return queueTestEvent{} })

	const numMessages = 3

	// Two subscribers — no QueueGroup → fan-out.
	sub1, err := NewNATS(newSilentLogger(), NATSConfig{URL: url, FailFast: true}, registry)
	if err != nil {
		t.Fatalf("NewNATS sub1: %v", err)
	}
	defer sub1.Close()

	sub2, err := NewNATS(newSilentLogger(), NATSConfig{URL: url, FailFast: true}, registry)
	if err != nil {
		t.Fatalf("NewNATS sub2: %v", err)
	}
	defer sub2.Close()

	pub, err := NewNATS(newSilentLogger(), NATSConfig{URL: url, FailFast: true}, registry)
	if err != nil {
		t.Fatalf("NewNATS pub: %v", err)
	}
	defer pub.Close()

	var totalCalls atomic.Int64
	handler := func(_ context.Context, _ DomainEvent) error {
		totalCalls.Add(1)
		return nil
	}
	sub1.Subscribe("queue.test.event", handler)
	sub2.Subscribe("queue.test.event", handler)

	time.Sleep(100 * time.Millisecond)

	ctx := context.Background()
	for i := range numMessages {
		ev := queueTestEvent{ID: "bcast-" + string(rune('A'+i)), occurredAt: time.Now()}
		if err := pub.Publish(ctx, ev); err != nil {
			t.Fatalf("Publish %d: %v", i, err)
		}
	}

	// Allow delivery.
	deadline := time.Now().Add(3 * time.Second)
	for totalCalls.Load() < int64(2*numMessages) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}

	got := totalCalls.Load()
	// Fan-out: both subscribers receive each message → total == 2*numMessages.
	if got != int64(2*numMessages) {
		t.Errorf("total handler calls (fan-out): got %d, want %d", got, 2*numMessages)
	}
}

// TestNewNATS_WiresAsyncHandlersToLogger guards a logging gap: NewNATS previously
// built its nats.Option slice with no ErrorHandler/DisconnectErrHandler/
// ReconnectHandler, so connection-level async events fell to nats.go's
// zero-value defaults — Disconnect/Reconnect handlers default to nil (zero
// log output on flapping) and the async-error callback defaults to writing
// straight to os.Stderr, bypassing the slog pipeline entirely. This asserts
// the underlying nats.Conn actually has all three callbacks wired.
func TestNewNATS_WiresAsyncHandlersToLogger(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	logger, _ := captureLogger()
	bus, err := NewNATS(logger, NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer bus.nc.Close()

	opts := bus.nc.Opts
	if opts.AsyncErrorCB == nil {
		t.Error("nats.Conn.Opts.AsyncErrorCB is nil — async errors (e.g. slow-consumer drops) bypass the structured logger")
	}
	if opts.DisconnectedErrCB == nil {
		t.Error("nats.Conn.Opts.DisconnectedErrCB is nil — disconnect events bypass the structured logger")
	}
	if opts.ReconnectedCB == nil {
		t.Error("nats.Conn.Opts.ReconnectedCB is nil — reconnect events bypass the structured logger")
	}
}

// TestNewNATS_DisconnectReachesStructuredLogger guards end-to-end: a
// real disconnect (the broker going away underneath a live client) must
// produce a structured log line through b.logger — not an unstructured
// os.Stderr write nats.go's default AsyncErrorCB would otherwise produce,
// and not silence (the pre-fix DisconnectedCB default).
func TestNewNATS_DisconnectReachesStructuredLogger(t *testing.T) {
	url, shutdown := startTestNATS(t)

	registry := NewLocalRegistry()
	logger, buf := captureLogger()
	bus, err := NewNATS(logger, NATSConfig{URL: url}, registry)
	if err != nil {
		shutdown()
		t.Fatalf("NewNATS: %v", err)
	}
	defer bus.nc.Close()

	// Kill the broker out from under the live connection — triggers
	// nats.go's DisconnectedErrCB asynchronously.
	shutdown()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(buf.String(), "eventbus: NATS disconnected") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("did not observe a structured disconnect log line within 3s; log = %s", buf.String())
}

// startTestNATS spins up an in-process NATS server bound to a random
// loopback port and returns the dial URL plus a Shutdown closure. Used
// by every NATSBus test so we never depend on an external broker.
func startTestNATS(t *testing.T) (url string, shutdown func()) {
	t.Helper()
	srv := natstest.RunRandClientPortServer()
	if !srv.ReadyForConnections(2 * time.Second) {
		srv.Shutdown()
		t.Fatal("NATS test server not ready in 2s")
	}
	return srv.ClientURL(), func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	}
}

// natsRoundTripEvent mirrors a generated domain event: pure data
// fields with json tags + private occurredAt. EventName is fixed.
type natsRoundTripEvent struct {
	UserID string `json:"user_id"`
	Email  string `json:"email"`

	occurredAt time.Time
}

func (e natsRoundTripEvent) EventName() string     { return "user.registered" }
func (e natsRoundTripEvent) OccurredAt() time.Time { return e.occurredAt }

func newSilentLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestNATSBus_RoundTrip_PublisherSubscriber(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	// Publisher and subscriber are two independent NATSBus instances —
	// the round-trip is what matters; in-process NATS just routes the
	// bytes between them.
	pub, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS pub: %v", err)
	}
	defer pub.Close()

	sub, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS sub: %v", err)
	}
	defer sub.Close()

	got := make(chan DomainEvent, 1)
	sub.Subscribe("user.registered", func(_ context.Context, e DomainEvent) error {
		got <- e
		return nil
	})

	// nats.Subscribe is async w.r.t. server-side propagation; flush
	// the subscriber's connection so the server has the interest
	// before we publish.
	if err := sub.Conn().Flush(); err != nil {
		t.Fatalf("sub flush: %v", err)
	}

	want := natsRoundTripEvent{UserID: "u-1", Email: "a@b.com"}
	if err := pub.Publish(context.Background(), want); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	select {
	case ev := <-got:
		we, ok := ev.(natsRoundTripEvent)
		if !ok {
			t.Fatalf("decoded type = %T, want natsRoundTripEvent", ev)
		}
		if we.UserID != want.UserID || we.Email != want.Email {
			t.Errorf("decoded fields = %+v, want %+v", we, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for delivered event")
	}
}

func TestNATSBus_MultipleHandlers_AllRunOnSingleSubject(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer bus.Close()

	var count atomic.Int32
	var wg sync.WaitGroup
	wg.Add(3)
	for range 3 {
		bus.Subscribe("user.registered", func(_ context.Context, _ DomainEvent) error {
			count.Add(1)
			wg.Done()
			return nil
		})
	}
	if err := bus.Conn().Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	if err := bus.Publish(context.Background(), natsRoundTripEvent{UserID: "u-x"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("only %d/3 handlers fired", count.Load())
	}
	if count.Load() != 3 {
		t.Errorf("count = %d, want 3", count.Load())
	}
}

func TestNATSBus_OnlyMatchingEventNameDelivered(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })
	registry.Register("user.suspended", func() DomainEvent { return otherEvent{} })

	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer bus.Close()

	var registeredCount, suspendedCount atomic.Int32
	bus.Subscribe("user.registered", func(_ context.Context, _ DomainEvent) error {
		registeredCount.Add(1)
		return nil
	})
	bus.Subscribe("user.suspended", func(_ context.Context, _ DomainEvent) error {
		suspendedCount.Add(1)
		return nil
	})
	if err := bus.Conn().Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	_ = bus.Publish(context.Background(), natsRoundTripEvent{UserID: "u-1"})
	_ = bus.Publish(context.Background(), natsRoundTripEvent{UserID: "u-2"})
	_ = bus.Publish(context.Background(), otherEvent{Reason: "policy"})

	// Wait for the dispatch goroutine to drain.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if registeredCount.Load() == 2 && suspendedCount.Load() == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("registered=%d suspended=%d, want 2 / 1", registeredCount.Load(), suspendedCount.Load())
}

func TestNewNATS_RejectsEmptyURL(t *testing.T) {
	registry := NewLocalRegistry()
	_, err := NewNATS(newSilentLogger(), NATSConfig{URL: ""}, registry)
	if err == nil {
		t.Fatal("expected error for empty URL, got nil")
	}
}

func TestNewNATS_RejectsNilRegistry(t *testing.T) {
	_, err := NewNATS(newSilentLogger(), NATSConfig{URL: "nats://127.0.0.1:0"}, nil)
	if err == nil {
		t.Fatal("expected error for nil registry, got nil")
	}
}

// TestNewNATS_DialFailureSurfacesWhenFailFast pins the explicit
// opt-out path: a caller that sets cfg.FailFast (or passes
// nats.NoReconnect(), which overrides the degrade-and-report default)
// still gets a hard error when NATS is unreachable at construction.
// This is the rare one-shot-CLI shape, NOT the default service shape
// (see TestNewNATS_DownAtBoot_DegradesNotErrors for the default).
func TestNewNATS_DialFailureSurfacesWhenFailFast(t *testing.T) {
	registry := NewLocalRegistry()
	// FailFast omits the RetryOnFailedConnect default; NoReconnect +
	// short Timeout keep the test fast.
	cfg := NATSConfig{
		URL:      fmt.Sprintf("nats://127.0.0.1:%d", findClosedPort(t)),
		FailFast: true,
		Options: []nats.Option{
			nats.NoReconnect(),
			nats.Timeout(200 * time.Millisecond),
		},
	}
	_, err := NewNATS(newSilentLogger(), cfg, registry)
	if err == nil {
		t.Fatal("expected dial error with FailFast, got nil")
	}
	if !errors.Is(err, errors.Unwrap(err)) && err.Error() == "" {
		t.Errorf("expected non-empty wrapped error, got %v", err)
	}
}

// TestNewNATS_DownAtBoot_DegradesNotErrors is the regression
// backstop. Pre-fix, NewNATS against an unreachable broker returned an
// error and the generated cmd/<svc>/main.go did os.Exit(1) — so the
// dependency-aware /readyz NATS check could never observe the
// down-at-boot case (the HTTP server never started). Post-fix the
// DEFAULT (FailFast unset) is degrade-and-report: NewNATS returns a
// usable bus with NO error, and bus.HealthCheck("nats").Probe reports
// the connection red so /readyz can surface it as a 503 while the
// process stays live. This test FAILS on pre-fix code (err != nil).
func TestNewNATS_DownAtBoot_DegradesNotErrors(t *testing.T) {
	registry := NewLocalRegistry()
	// A port with no broker listening. Default config (FailFast unset)
	// must NOT error — the bus enters RECONNECTING and stays usable.
	cfg := NATSConfig{
		URL: fmt.Sprintf("nats://127.0.0.1:%d", findClosedPort(t)),
	}
	bus, err := NewNATS(newSilentLogger(), cfg, registry)
	if err != nil {
		t.Fatalf("down-at-boot NATS must NOT error in default mode (#1173); got %v", err)
	}
	if bus == nil {
		t.Fatal("expected a usable bus handle, got nil")
		return
	}
	defer func() { _ = bus.Close() }()

	// The readyz NATS check must report the disconnected state — this is
	// the signal /readyz turns into a 503 while /healthz stays 200.
	check := bus.HealthCheck("nats")
	if probeErr := check.Probe(context.Background()); probeErr == nil {
		t.Error("HealthCheck.Probe must report NATS down (non-nil) when broker is unreachable at boot")
	}
}

func TestNATSBus_DecodeFailureLoggedNotPanicked(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	// Intentionally do NOT register the event — Decode will fail.
	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer bus.Close()

	delivered := make(chan DomainEvent, 1)
	bus.Subscribe("user.registered", func(_ context.Context, e DomainEvent) error {
		delivered <- e
		return nil
	})
	if err := bus.Conn().Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	// Re-register on a registry the publisher uses, separately, so the
	// publisher's bus can encode. The subscriber's registry stays
	// blank, so its Decode fails. We assert the handler does NOT fire.
	pubRegistry := NewLocalRegistry()
	pubRegistry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })
	pub, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, pubRegistry)
	if err != nil {
		t.Fatalf("pub NewNATS: %v", err)
	}
	defer pub.Close()
	if err := pub.Publish(context.Background(), natsRoundTripEvent{UserID: "u-x"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	select {
	case ev := <-delivered:
		t.Fatalf("handler unexpectedly fired with %+v after decode failure", ev)
	case <-time.After(150 * time.Millisecond):
		// Expected: handler never ran because decode failed.
	}
}

// otherEvent is used to verify subject-isolation in
// TestNATSBus_OnlyMatchingEventNameDelivered.
type otherEvent struct {
	Reason     string `json:"reason"`
	occurredAt time.Time
}

func (e otherEvent) EventName() string     { return "user.suspended" }
func (e otherEvent) OccurredAt() time.Time { return e.occurredAt }

// findClosedPort returns a TCP port that was listening at function
// start but is closed by the time it returns — gives a deterministically
// closed port for dial-failure tests.
func findClosedPort(t *testing.T) int {
	t.Helper()
	srv := natstest.RunRandClientPortServer()
	port := srv.Addr().(*net.TCPAddr).Port
	srv.Shutdown()
	srv.WaitForShutdown()
	// Tiny pause to make sure the listener is unbound on slow CI hosts.
	time.Sleep(20 * time.Millisecond)
	return port
}

// captureLogger returns a slog.Logger that writes JSON records into the
// returned bytes.Buffer. Tests use it to assert that warn / error lines
// fired (rather than silently swallowed), without coupling to the exact
// human-readable text.
func captureLogger() (*slog.Logger, *threadSafeBuffer) {
	buf := &threadSafeBuffer{}
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})), buf
}

// threadSafeBuffer is a minimal io.Writer that's safe to share across
// goroutines — slog handler writes can race with test-thread reads
// otherwise (the NATS msg handler runs in a goroutine).
type threadSafeBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (b *threadSafeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *threadSafeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

// TestNATSBus_Publish_TypoGuardWarnsForUnregisteredEvent pins the
// typo-guard property: when a publisher uses
// an event name not present in the LocalRegistry, the publish still
// proceeds (we don't block the operator's call) but a warning is
// logged so the typo doesn't disappear into NATS unnoticed.
func TestNATSBus_Publish_TypoGuardWarnsForUnregisteredEvent(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	// Note: do NOT register the event — that's the typo case.
	logger, buf := captureLogger()
	bus, err := NewNATS(logger, NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer bus.Close()

	// Publish should still succeed — typo-guard only logs.
	if err := bus.Publish(context.Background(), natsRoundTripEvent{UserID: "u-1"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	logs := buf.String()
	if !strings.Contains(logs, "typo guard") {
		t.Errorf("expected 'typo guard' warning log, got: %s", logs)
	}
}

// TestNATSBus_Publish_MarshalFailureSurfaces pins the marshal-error
// branch at nats.go:144-146: events whose JSON marshalling fails (here
// caused by a chan field, which json.Marshal rejects) must yield a
// non-nil typed error from Publish — not a silent drop.
func TestNATSBus_Publish_MarshalFailureSurfaces(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("bad.event", func() DomainEvent { return badEvent{} })

	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer bus.Close()

	if err := bus.Publish(context.Background(), badEvent{Ch: make(chan int)}); err == nil {
		t.Fatal("expected marshal error for event with chan field, got nil")
	}
}

// TestNATSBus_Publish_OnClosedConnection pins the publish-error branch
// at nats.go:147-149: once the underlying nats.Conn is closed, a
// publish call must surface the connection-closed error rather than
// drop the event silently.
func TestNATSBus_Publish_OnClosedConnection(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	// Close the raw connection directly so Publish hits the error
	// branch. Drain (Close) would also work but races with publish; a
	// hard close is deterministic.
	bus.Conn().Close()

	if err := bus.Publish(context.Background(), natsRoundTripEvent{UserID: "u-x"}); err == nil {
		t.Fatal("expected publish error on closed NATS connection, got nil")
	}
}

// TestNATSBus_Publish_ExpiredContextSkipsDispatch guards the expired-context path:
// before the fix, NATSBus.Publish had no
// ctx.Err() fail-fast, so publishing on an already-cancelled context
// still marshaled the event and called nc.PublishMsg — unlike
// LocalBus.Publish, which has skipped dispatch on an already-Done ctx
// since the LocalBus guard. This pins the two repro shapes from both issues: an
// explicitly-cancelled context and an already-past deadline. Neither
// should reach the wire; Publish must still return nil (matching
// LocalBus's "skipped, not an error" contract) and log a Warn.
func TestNATSBus_Publish_ExpiredContextSkipsDispatch(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	t.Run("explicitly_cancelled", func(t *testing.T) {
		logger, buf := captureLogger()
		bus, err := NewNATS(logger, NATSConfig{URL: url}, registry)
		if err != nil {
			t.Fatalf("NewNATS: %v", err)
		}
		defer bus.Close()

		got := make(chan DomainEvent, 1)
		bus.Subscribe("user.registered", func(_ context.Context, e DomainEvent) error {
			got <- e
			return nil
		})
		if err := bus.Conn().Flush(); err != nil {
			t.Fatalf("flush: %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancel() // already Done before Publish is called

		if err := bus.Publish(ctx, natsRoundTripEvent{UserID: "u-cancelled"}); err != nil {
			t.Errorf("Publish(cancelled ctx) = %v, want nil (matches LocalBus's fire-and-forget skip)", err)
		}
		select {
		case ev := <-got:
			t.Fatalf("handler was invoked with %+v for an already-cancelled ctx; expected the message to never reach the wire", ev)
		case <-time.After(200 * time.Millisecond):
			// Expected: nothing arrived.
		}
		if !strings.Contains(buf.String(), "context already done") {
			t.Errorf("expected a Warn skip-log containing %q; got: %s", "context already done", buf.String())
		}
	})

	t.Run("already_past_deadline", func(t *testing.T) {
		logger, buf := captureLogger()
		bus, err := NewNATS(logger, NATSConfig{URL: url}, registry)
		if err != nil {
			t.Fatalf("NewNATS: %v", err)
		}
		defer bus.Close()

		got := make(chan DomainEvent, 1)
		bus.Subscribe("user.registered", func(_ context.Context, e DomainEvent) error {
			got <- e
			return nil
		})
		if err := bus.Conn().Flush(); err != nil {
			t.Fatalf("flush: %v", err)
		}

		pastCtx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-1*time.Second))
		defer cancel()

		if err := bus.Publish(pastCtx, natsRoundTripEvent{UserID: "u-expired"}); err != nil {
			t.Errorf("Publish(expired-deadline ctx) = %v, want nil", err)
		}
		select {
		case ev := <-got:
			t.Fatalf("handler was invoked with %+v for an already-expired-deadline ctx; expected the message to never reach the wire", ev)
		case <-time.After(200 * time.Millisecond):
			// Expected: nothing arrived.
		}
		if !strings.Contains(buf.String(), "context already done") {
			t.Errorf("expected a Warn skip-log containing %q; got: %s", "context already done", buf.String())
		}
	})
}

// TestNATSBus_Publish_LiveContextStillDispatches is the negative-space
// guard for that fix: a live (not-yet-Done) ctx must still publish and
// deliver normally — the fix must not make Publish skip on every input.
func TestNATSBus_Publish_LiveContextStillDispatches(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer bus.Close()

	got := make(chan DomainEvent, 1)
	bus.Subscribe("user.registered", func(_ context.Context, e DomainEvent) error {
		got <- e
		return nil
	})
	if err := bus.Conn().Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	if err := bus.Publish(context.Background(), natsRoundTripEvent{UserID: "u-live"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	select {
	case ev := <-got:
		we, ok := ev.(natsRoundTripEvent)
		if !ok || we.UserID != "u-live" {
			t.Errorf("got %+v, want natsRoundTripEvent{UserID: u-live}", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for delivered event on a live context")
	}
}

// TestNATSBus_Subscribe_TypoGuardWarnsForUnregisteredEvent guards the missing subscribe-side typo guard:
// Subscribe previously had no registry-backed typo guard even though
// Publish did, so a typo'd event name passed to
// Subscribe silently installed a subscription that would never receive
// anything, with zero observability. This mirrors
// TestNATSBus_Publish_TypoGuardWarnsForUnregisteredEvent for the
// subscribe side.
func TestNATSBus_Subscribe_TypoGuardWarnsForUnregisteredEvent(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	// Note: do NOT register the event — that's the typo case.
	logger, buf := captureLogger()
	bus, err := NewNATS(logger, NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer bus.Close()

	// Subscribe should still succeed (install the subscription) — the
	// typo-guard only logs, matching Publish's non-blocking contract.
	bus.Subscribe("typo'd.event.nmae", func(context.Context, DomainEvent) error { return nil })

	logs := buf.String()
	if !strings.Contains(logs, "typo guard") {
		t.Errorf("expected 'typo guard' warning log, got: %s", logs)
	}
}

// TestNATSBus_Subscribe_NoTypoGuardWarnForRegisteredEvent is the
// negative-space guard for the subscribe typo guard: a Subscribe call for an event name
// that IS registered must not log the typo-guard warning.
func TestNATSBus_Subscribe_NoTypoGuardWarnForRegisteredEvent(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })
	logger, buf := captureLogger()
	bus, err := NewNATS(logger, NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer bus.Close()

	bus.Subscribe("user.registered", func(context.Context, DomainEvent) error { return nil })

	if logs := buf.String(); strings.Contains(logs, "typo guard") {
		t.Errorf("unexpected 'typo guard' warning for a registered event name: %s", logs)
	}
}

// TestNATSBus_Close_DrainErrorSurfaces pins the drain-error branch at
// nats.go:170-172: when Drain returns an error (here forced by closing
// the underlying connection first), Close must wrap and surface that
// error rather than swallow it.
func TestNATSBus_Close_DrainErrorSurfaces(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	// Hard-close the underlying connection; subsequent Drain on a
	// closed conn returns nats.ErrConnectionClosed.
	bus.Conn().Close()
	if err := bus.Close(); err == nil {
		t.Fatal("expected drain error after underlying conn closed, got nil")
	}
}

// TestNATSBus_Close_HappyPathReturnsNil pins the success branch at
// nats.go:170+173: Drain on a healthy connection must return nil and
// Close must surface that nil to the caller — generated services use
// the return value to gate shutdown ordering.
func TestNATSBus_Close_HappyPathReturnsNil(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	if err := bus.Close(); err != nil {
		t.Errorf("Close on healthy bus = %v, want nil", err)
	}
	if status := bus.Conn().Status(); status != nats.CLOSED {
		t.Errorf("connection status after Close = %v, want CLOSED — Close must block until the drain genuinely completes (#4201)", status)
	}
}

// TestNATSBus_Close_BlocksUntilConnectionGenuinelyCloses pins the fix.
// [nats.Conn.Drain] only flips connection status and launches its
// own drain-completion work in a background goroutine, returning nil
// immediately (nats.go@v1.52.0 nats.go:6182-6202 — its own godoc says
// "Use the ClosedCB option to know when the connection has moved from
// draining to closed"). Before the fix, NATSBus.Close returned as soon as
// that call returned rather than once the drain actually finished, so an
// in-flight subscription handler could still be mid-flight (and the
// process could exit) after Close had already returned.
//
// This test forces a message handler to block in-flight, then asserts
// Close does NOT return while the handler is still running, and only
// returns — with the connection genuinely at [nats.CLOSED] — once the
// handler is released.
func TestNATSBus_Close_BlocksUntilConnectionGenuinelyCloses(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}

	handlerStarted := make(chan struct{})
	release := make(chan struct{})
	bus.Subscribe("user.registered", func(_ context.Context, _ DomainEvent) error {
		close(handlerStarted)
		<-release
		return nil
	})
	if err := bus.Conn().Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	if err := bus.Publish(context.Background(), natsRoundTripEvent{UserID: "u-1"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	select {
	case <-handlerStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for handler to start")
	}

	closeDone := make(chan error, 1)
	go func() { closeDone <- bus.Close() }()

	// The handler is still blocked in-flight — Close must NOT have
	// returned yet. This is the decisive assertion: the pre-fix
	// implementation returned as soon as nc.Drain() returned (a few
	// microseconds), well before this window elapses.
	select {
	case err := <-closeDone:
		t.Fatalf("Close returned (err=%v) while the handler was still in-flight — Close must block until the drain genuinely completes", err)
	case <-time.After(150 * time.Millisecond):
	}

	close(release)

	select {
	case err := <-closeDone:
		if err != nil {
			t.Errorf("Close after handler released = %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Close to return after the handler released")
	}

	if status := bus.Conn().Status(); status != nats.CLOSED {
		t.Errorf("connection status after Close = %v, want CLOSED", status)
	}
}

// TestNATSBus_Close_TimesOutWhenDrainNeverCompletes pins the bounded-wait
// half of the fix: Close must not block forever when the
// connection's configured drain timeout elapses before the connection
// reaches CLOSED — it returns a timeout error instead of hanging, so a
// stuck server can't wedge a service's shutdown path.
func TestNATSBus_Close_TimesOutWhenDrainNeverCompletes(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	bus, err := NewNATS(newSilentLogger(), NATSConfig{
		URL:     url,
		Options: []nats.Option{nats.DrainTimeout(50 * time.Millisecond)},
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}

	handlerStarted := make(chan struct{})
	release := make(chan struct{})
	defer close(release) // avoid leaking the blocked handler goroutine

	bus.Subscribe("user.registered", func(_ context.Context, _ DomainEvent) error {
		close(handlerStarted)
		<-release
		return nil
	})
	if err := bus.Conn().Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if err := bus.Publish(context.Background(), natsRoundTripEvent{UserID: "u-1"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	select {
	case <-handlerStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for handler to start")
	}

	start := time.Now()
	err = bus.Close()
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected Close to return a timeout error while the handler was still in-flight, got nil")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Errorf("Close error = %q, want it to mention timing out", err.Error())
	}
	// the connection reaches CLOSED whether the drain completed or
	// timed out, and Close used to race an equal-length timer against that
	// transition — returning nil on a coin flip after a drain that had
	// already cut the handler off. The error must now carry the client's
	// own verdict, deterministically.
	if !errors.Is(err, nats.ErrDrainTimeout) {
		t.Errorf("Close error = %v, want it to wrap nats.ErrDrainTimeout (the client's recorded drain verdict)", err)
	}
	if elapsed < 50*time.Millisecond {
		t.Errorf("Close returned after %s, want it to have blocked for at least the configured 50ms drain timeout", elapsed)
	}
}

// TestNATSBus_Subscribe_ErrorOnClosedConnLogged pins the subscribe-
// error branch at nats.go:111-118: when nc.Subscribe fails (here forced
// by a closed connection), the error is logged and the in-process
// handler list is still updated — Bus.Subscribe doesn't return errors.
// The post-condition is that no subscription appears in b.subs.
func TestNATSBus_Subscribe_ErrorOnClosedConnLogged(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	logger, buf := captureLogger()
	bus, err := NewNATS(logger, NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	bus.Conn().Close()

	// Should not panic; the failure is logged.
	bus.Subscribe("user.registered", func(_ context.Context, _ DomainEvent) error { return nil })

	logs := buf.String()
	if !strings.Contains(logs, "NATS subscribe failed") {
		t.Errorf("expected 'NATS subscribe failed' log line, got: %s", logs)
	}
}

// TestNATSBus_HandlerErrorJoinedAndLogged pins the handler-failure
// dispatch contract at nats.go:206-220: when a handler returns an
// error during NATS-side dispatch, the error is logged AND included in
// the joined-error end-of-dispatch log; subsequent handlers still run.
// (Unlike LocalBus's Publish, the joined error doesn't flow back to
// the publisher — NATS publish is fire-and-forget.)
func TestNATSBus_HandlerErrorJoinedAndLogged(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	logger, buf := captureLogger()
	bus, err := NewNATS(logger, NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer bus.Close()

	var ranSecond atomic.Bool
	failure := errors.New("handler boom")
	bus.Subscribe("user.registered", func(_ context.Context, _ DomainEvent) error {
		return failure
	})
	bus.Subscribe("user.registered", func(_ context.Context, _ DomainEvent) error {
		ranSecond.Store(true)
		return nil
	})
	if err := bus.Conn().Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	if err := bus.Publish(context.Background(), natsRoundTripEvent{UserID: "u-1"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	// Wait for dispatch goroutine to finish and emit logs.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ranSecond.Load() && strings.Contains(buf.String(), "NATS dispatch had failures") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if !ranSecond.Load() {
		t.Error("second handler did not run after first returned error; dispatch must continue")
	}
	logs := buf.String()
	if !strings.Contains(logs, "NATS handler failed") {
		t.Errorf("expected per-handler error log, got: %s", logs)
	}
	if !strings.Contains(logs, "NATS dispatch had failures") {
		t.Errorf("expected joined-error dispatch log, got: %s", logs)
	}
}

// badEvent is a DomainEvent with a chan field — chan values are not
// JSON-marshallable, so json.Marshal(badEvent{}) returns an error.
// Used to force the NATSBus.Publish marshal-error branch.
type badEvent struct {
	Ch chan int `json:"ch"`

	occurredAt time.Time
}

func (e badEvent) EventName() string     { return "bad.event" }
func (e badEvent) OccurredAt() time.Time { return e.occurredAt }

// TestNATSBus_HealthCheck_ConnectedReturnsNil pins the happy-path
// contract: a connected NATSBus's HealthCheck Probe returns nil, and
// the returned Check's Name matches the argument passed to HealthCheck.
// NATSCheck must be auto-wired by WireEventBusNATS so
// /readyz reports NATS health out of the box.
func TestNATSBus_HealthCheck_ConnectedReturnsNil(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer func() { _ = bus.Close() }()

	check := bus.HealthCheck("nats-test")
	if check.Name() != "nats-test" {
		t.Errorf("HealthCheck.Name() = %q; want %q", check.Name(), "nats-test")
	}
	if err := check.Probe(context.Background()); err != nil {
		t.Errorf("HealthCheck.Probe on connected bus returned error: %v", err)
	}
}

// TestNATSBus_HealthCheck_DefaultNameIsNATS pins the empty-name
// fallback: passing "" to HealthCheck defaults the Check name to "nats".
func TestNATSBus_HealthCheck_DefaultNameIsNATS(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer func() { _ = bus.Close() }()

	check := bus.HealthCheck("")
	if check.Name() != "nats" {
		t.Errorf("HealthCheck(\"\").Name() = %q; want %q", check.Name(), "nats")
	}
}

// TestNATSBus_HealthCheck_IsComparable pins that a caller can compare two
// health checks and key a map by one: a field of an uncomparable type would
// turn both into a runtime panic.
func TestNATSBus_HealthCheck_IsComparable(t *testing.T) {
	bus, other := &NATSBus{}, &NATSBus{}
	seen := map[any]bool{bus.HealthCheck("x"): true}
	if !seen[bus.HealthCheck("x")] {
		t.Error("a second check of one bus under one name does not find the first")
	}
	first, second := bus.HealthCheck("x"), bus.HealthCheck("x")
	if first != second {
		t.Error("two checks of one bus under one name are not equal")
	}
	if first == bus.HealthCheck("y") || first == other.HealthCheck("x") {
		t.Error("checks that differ in name or bus are equal")
	}
}

// TestNATSBus_HealthCheck_CancelledContextReturnsError pins the
// ctx.Err() propagation in natsHealthCheck.Probe — a cancelled context
// must surface as an error even when the connection is healthy.
func TestNATSBus_HealthCheck_CancelledContextReturnsError(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer func() { _ = bus.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // immediately cancel

	check := bus.HealthCheck("nats")
	if err := check.Probe(ctx); err == nil {
		t.Error("expected non-nil error for cancelled context; got nil")
	}
}

// TestNATSBus_PanicingHandler_GorgineSurvivesAndSiblingsRun is the
// regression backstop for a panicking handler. Before the fix, a panicking
// handler in makeMsgHandler caused the NATS subscription goroutine to
// crash (the panic propagated to the NATS library) and skipped all
// sibling handlers registered for the same event. After the fix:
//   - the subscription goroutine survives (no panic escapes to caller)
//   - sibling handlers that come after the panicking handler still run
//   - the joined-error log still fires (the panic is converted to an error)
func TestNATSBus_PanicingHandler_GorgineSurvivesAndSiblingsRun(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	logger, buf := captureLogger()
	bus, err := NewNATS(logger, NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer bus.Close()

	// Three handlers: before-panic runs first, then the panicking handler,
	// then after-panic. The after-panic handler is the critical proof that
	// siblings still execute after a panic in a preceding handler.
	var beforeRan, afterRan atomic.Bool
	bus.Subscribe("user.registered", func(_ context.Context, _ DomainEvent) error {
		beforeRan.Store(true)
		return nil
	})
	bus.Subscribe("user.registered", func(_ context.Context, _ DomainEvent) error {
		panic("NATS handler exploded")
	})
	bus.Subscribe("user.registered", func(_ context.Context, _ DomainEvent) error {
		afterRan.Store(true)
		return nil
	})

	if err := bus.Conn().Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	// Publish must not panic in the caller; the subscription goroutine
	// must survive the panic so it can receive future messages.
	if err := bus.Publish(context.Background(), natsRoundTripEvent{UserID: "u-panic"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	// Wait for the dispatch goroutine to drain — BOTH handler atomics AND
	// the coordinator's log lines. The "NATS dispatch had failures" summary
	// (and the "NATS handler panicked" entry) are written by the dispatch
	// coordinator AFTER the per-handler goroutines finish, so beforeRan and
	// afterRan can both be set while those log lines haven't been flushed to
	// buf yet. Breaking on the atomics alone let the assertions below read buf
	// in that gap and intermittently fail — a flaky-gate source. Requiring the
	// log lines here closes the read-before-write race; a genuine regression
	// (log line never appears) still fails the assertions after the deadline,
	// so detection power is unchanged.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if beforeRan.Load() && afterRan.Load() &&
			strings.Contains(buf.String(), "NATS handler panicked") &&
			strings.Contains(buf.String(), "NATS dispatch had failures") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if !beforeRan.Load() {
		t.Error("before-panic handler did not run")
	}
	if !afterRan.Load() {
		t.Error("after-panic sibling handler did not run; subscription goroutine may have crashed")
	}

	// The panic must be logged with the "NATS handler panicked" key and
	// end up in the "NATS dispatch had failures" joined-error line.
	logs := buf.String()
	if !strings.Contains(logs, "NATS handler panicked") {
		t.Errorf("expected 'NATS handler panicked' log, got: %s", logs)
	}
	if !strings.Contains(logs, "NATS dispatch had failures") {
		t.Errorf("expected 'NATS dispatch had failures' log, got: %s", logs)
	}
}

// requiresHealthzCheck is a compile-time pin: if natsHealthCheck no
// longer satisfies healthzCheck, this function will fail to compile
// because the call site passes the concrete return value where the
// interface is expected. Named so the test body reads like documentation.
func requiresHealthzCheck(_ healthzCheck) {}

// plainSignerStub satisfies intersvcauth.Signer but does NOT implement
// SignWithTenantID. Used to exercise the fallback-warn path in Publish.
type plainSignerStub struct{}

func (plainSignerStub) Sign(_ context.Context, _, _ string) (string, error) {
	return "stub-token", nil
}

// TestNewNATS_ValidationErrors is the failing-first regression
// test for the configuration checks. NewNATS must return a clear configuration error
// when IntersvcCaller is empty with a Signer, or IntersvcCallee is empty
// with a Verifier — rather than silently allowing construction and failing
// later with a misleading verification error per message.
func TestNewNATS_ValidationErrors(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	key := makeTestKey(0x01)
	signer, err := intersvcauth.NewJWTSigner(key)
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	verifier, err := intersvcauth.NewJWTVerifier(key)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}
	registry := NewLocalRegistry()

	tests := []struct {
		name       string
		cfg        NATSConfig
		wantErrSub string
	}{
		{
			name: "signer_without_caller",
			cfg: NATSConfig{
				URL:            url,
				IntersvcSigner: signer,
				// IntersvcCaller intentionally omitted
				IntersvcCallee: "subscriber-svc",
			},
			wantErrSub: "IntersvcCaller",
		},
		{
			name: "verifier_without_callee",
			cfg: NATSConfig{
				URL:              url,
				IntersvcVerifier: verifier,
				IntersvcCaller:   "publisher-svc",
				// IntersvcCallee intentionally omitted
			},
			wantErrSub: "IntersvcCallee",
		},
		{
			name: "signer_and_verifier_both_missing_caller_callee",
			cfg: NATSConfig{
				URL:              url,
				IntersvcSigner:   signer,
				IntersvcVerifier: verifier,
				// Neither Caller nor Callee set
			},
			wantErrSub: "IntersvcCaller",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			bus, err := NewNATS(newSilentLogger(), tc.cfg, registry)
			if err == nil {
				_ = bus.Close()
				t.Fatalf("NewNATS succeeded; want error containing %q", tc.wantErrSub)
			}
			if !strings.Contains(err.Error(), tc.wantErrSub) {
				t.Errorf("error = %q; want it to contain %q", err.Error(), tc.wantErrSub)
			}
		})
	}
}

// TestNATSBus_Publish_PlainSigner_WarnsFallback is the
// failing-first regression test for the fallback warning. When the IntersvcSigner
// does not implement SignWithTenantID, Publish must emit a WarnContext log
// so operators know the tenant ID is silently dropped from the JWT rather
// than quietly degrading.
func TestNATSBus_Publish_PlainSigner_WarnsFallback(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	logger, buf := captureLogger()
	bus, err := NewNATS(logger, NATSConfig{
		URL:            url,
		IntersvcSigner: plainSignerStub{},
		IntersvcCaller: "publisher-svc",
		IntersvcCallee: "subscriber-svc",
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer func() { _ = bus.Close() }()

	// Publish with a tenant in ctx — the plain signer has no SignWithTenantID.
	ctx := intersvcauth.WithTenantContext(context.Background(), "tenant-123")
	if err := bus.Publish(ctx, natsRoundTripEvent{UserID: "u1"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	logs := buf.String()
	if !strings.Contains(logs, "SignWithTenantID") {
		t.Errorf("expected SignWithTenantID fallback warning in logs, got: %s", logs)
	}
}

// TestNATSBus_HealthCheck_ImplementsHealthzCheckInterface is a
// compile-time pin: natsHealthCheck must satisfy the healthzCheck
// interface defined on NATSBus. If HealthCheck's return type drifts
// away from the Name()/Probe() surface, this test fails to compile.
func TestNATSBus_HealthCheck_ImplementsHealthzCheckInterface(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer func() { _ = bus.Close() }()

	// Compile-time interface check — requiresHealthzCheck accepts
	// healthzCheck; if natsHealthCheck ever loses Name() or Probe(),
	// the call site fails to compile.
	requiresHealthzCheck(bus.HealthCheck("nats"))
}

// TestNATSBus_Close_DuringReconnectReportsDrainSkipped pins the drain-skipped case: with
// the server gone and the client RECONNECTING, nothing can be drained —
// the client's Drain() refuses with its bare ErrConnectionReconnecting
// after closing. Close must classify that as ErrDrainSkipped, name the
// status, return promptly (it must not wait out the reconnect), and still
// leave the connection CLOSED. Without the guard the error is the client's
// unclassified "nats: connection reconnecting" (never nil — the negative
// control for this test shows exactly that string).
func TestNATSBus_Close_DuringReconnectReportsDrainSkipped(t *testing.T) {
	url, shutdown := startTestNATS(t)
	var once sync.Once
	stop := func() { once.Do(shutdown) }
	defer stop()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })
	bus, err := NewNATS(newSilentLogger(), NATSConfig{
		URL:     url,
		Options: []nats.Option{nats.ReconnectWait(20 * time.Millisecond)},
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	bus.Subscribe("user.registered", func(context.Context, DomainEvent) error { return nil })
	if err := bus.Conn().Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	stop() // the server goes away; the client (MaxReconnects(-1)) starts reconnecting
	deadline := time.Now().Add(5 * time.Second)
	for bus.Conn().Status() != nats.RECONNECTING {
		if time.Now().After(deadline) {
			t.Fatalf("connection never entered RECONNECTING after the server stopped; status=%v", bus.Conn().Status())
		}
		time.Sleep(10 * time.Millisecond)
	}

	start := time.Now()
	err = bus.Close()
	elapsed := time.Since(start)
	if !errors.Is(err, ErrDrainSkipped) {
		t.Fatalf("Close during RECONNECTING = %v, want an error wrapping ErrDrainSkipped that says nothing was drained (the client's bare ErrConnectionReconnecting is not classifiable)", err)
	}
	if !strings.Contains(err.Error(), "RECONNECTING") {
		t.Errorf("Close error = %q, want it to name the connection status", err.Error())
	}
	if st := bus.Conn().Status(); st != nats.CLOSED {
		t.Errorf("connection status after Close = %v, want CLOSED", st)
	}
	if elapsed > 2*time.Second {
		t.Errorf("Close took %s; a skipped drain must return promptly, not wait out the reconnect", elapsed)
	}
}
