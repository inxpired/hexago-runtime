package eventbus

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// piiSentinel is a marker string that stands in for real PII (an email,
// a token, a customer name) that might end up embedded in a panic value —
// e.g. `panic(fmt.Sprintf("invalid record: %+v", customerRecord))`. The
// tests below assert this sentinel never reaches an error string or a log
// line, only the panic's Go *type*.
const piiSentinel = "user@example.com-super-secret-pii-9f3c1b"

// piiPanicValue is a struct type (not a plain string) so its %T rendering
// ("eventbus.piiPanicValue") is unambiguous and can't accidentally overlap
// with the sentinel text.
type piiPanicValue struct {
	Payload string
}

// TestLocalBus_CallHandler_PanicRecovery_DoesNotLeakRawValue is the
// regression backstop for a leak. An earlier change hardened the HTTP
// (middleware.Recover) and gRPC (grpcserver.RecoveryInterceptor)
// panic-recovery paths to log only the panic's Go type (`panic_type`,
// via %T), never the raw recovered value (%v) — because a panic payload
// built from request/event data can carry PII. LocalBus.callHandler and
// NATSBus.callNATSHandler reintroduced the raw-value leak. This test pins
// the design property for the in-memory (LocalBus) path: neither the
// returned error nor the log output may contain the sentinel PII string
// carried in the panic value — only its type.
func TestLocalBus_CallHandler_PanicRecovery_DoesNotLeakRawValue(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	b := New(logger)

	b.Subscribe("x", func(context.Context, DomainEvent) error {
		panic(piiPanicValue{Payload: piiSentinel})
	})

	err := b.Publish(context.Background(), testEvent{name: "x", at: time.Now()})
	if err == nil {
		t.Fatal("expected error from panicking handler, got nil")
	}

	if strings.Contains(err.Error(), piiSentinel) {
		t.Errorf("returned error leaks the raw panic payload: %q", err.Error())
	}
	if strings.Contains(logBuf.String(), piiSentinel) {
		t.Errorf("log output leaks the raw panic payload: %s", logBuf.String())
	}

	// The error and the log must still be informative — carrying the
	// panic's type — so operators can triage without the raw value.
	if !strings.Contains(err.Error(), "panicked") {
		t.Errorf("error should mention the panic, got: %q", err.Error())
	}
	if !strings.Contains(err.Error(), "piiPanicValue") {
		t.Errorf("error should mention the panic's type, got: %q", err.Error())
	}
	if !strings.Contains(logBuf.String(), "panic_type") {
		t.Errorf("log output missing panic_type field: %s", logBuf.String())
	}
	if !strings.Contains(logBuf.String(), "piiPanicValue") {
		t.Errorf("log output missing the panic's type name: %s", logBuf.String())
	}
}

// TestNATSBus_CallNATSHandler_PanicRecovery_DoesNotLeakRawValue mirrors
// TestLocalBus_CallHandler_PanicRecovery_DoesNotLeakRawValue for the NATS
// path. It invokes callNATSHandler directly (matching the
// pattern in TestCallNATSHandler_ErrorContextPreservesTraceID) rather than
// standing up a real NATS server — callNATSHandler owns the panic-recovery
// logic under test and doesn't touch b.nc.
func TestNATSBus_CallNATSHandler_PanicRecovery_DoesNotLeakRawValue(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	b := &NATSBus{
		nc:       nil, // nc is not needed for callNATSHandler
		logger:   logger,
		handlers: make(map[string][]Handler),
		subs:     make(map[string]*nats.Subscription),
	}

	panickingHandler := func(context.Context, DomainEvent) error {
		panic(piiPanicValue{Payload: piiSentinel})
	}

	ev := testEvent{name: "obs.pii", at: time.Now()}
	err := b.callNATSHandler(context.Background(), panickingHandler, ev, "obs.pii", 0)
	if err == nil {
		t.Fatal("expected error from panicking handler, got nil")
	}

	if strings.Contains(err.Error(), piiSentinel) {
		t.Errorf("returned error leaks the raw panic payload: %q", err.Error())
	}
	if strings.Contains(logBuf.String(), piiSentinel) {
		t.Errorf("log output leaks the raw panic payload: %s", logBuf.String())
	}

	if !strings.Contains(err.Error(), "panicked") {
		t.Errorf("error should mention the panic, got: %q", err.Error())
	}
	if !strings.Contains(err.Error(), "piiPanicValue") {
		t.Errorf("error should mention the panic's type, got: %q", err.Error())
	}
	if !strings.Contains(logBuf.String(), "panic_type") {
		t.Errorf("log output missing panic_type field: %s", logBuf.String())
	}
	if !strings.Contains(logBuf.String(), "piiPanicValue") {
		t.Errorf("log output missing the panic's type name: %s", logBuf.String())
	}
}

type testEvent struct {
	name string
	at   time.Time
}

func (e testEvent) EventName() string     { return e.name }
func (e testEvent) OccurredAt() time.Time { return e.at }

func newTestBus() *LocalBus {
	return New(slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestPublish_NoSubscribersIsNoop(t *testing.T) {
	b := newTestBus()
	if err := b.Publish(context.Background(), testEvent{name: "x"}); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestPublish_RunsHandlersInRegistrationOrder(t *testing.T) {
	b := newTestBus()
	var order []string
	b.Subscribe("order.created", func(ctx context.Context, _ DomainEvent) error {
		order = append(order, "A")
		return nil
	})
	b.Subscribe("order.created", func(ctx context.Context, _ DomainEvent) error {
		order = append(order, "B")
		return nil
	})
	b.Subscribe("order.created", func(ctx context.Context, _ DomainEvent) error {
		order = append(order, "C")
		return nil
	})

	if err := b.Publish(context.Background(), testEvent{name: "order.created"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if got := order; len(got) != 3 || got[0] != "A" || got[1] != "B" || got[2] != "C" {
		t.Errorf("order = %v, want [A B C]", got)
	}
}

func TestPublish_OneHandlerFails_OthersStillRun(t *testing.T) {
	b := newTestBus()
	var count atomic.Int32

	b.Subscribe("x", func(context.Context, DomainEvent) error {
		count.Add(1)
		return errors.New("h1 bad")
	})
	b.Subscribe("x", func(context.Context, DomainEvent) error {
		count.Add(1)
		return nil
	})
	b.Subscribe("x", func(context.Context, DomainEvent) error {
		count.Add(1)
		return errors.New("h3 bad")
	})

	err := b.Publish(context.Background(), testEvent{name: "x"})
	if err == nil {
		t.Fatal("expected joined error, got nil")
	}
	if count.Load() != 3 {
		t.Errorf("handlers run = %d, want 3 (all should run even on failure)", count.Load())
	}
	msg := err.Error()
	if !contains(msg, "h1 bad") || !contains(msg, "h3 bad") {
		t.Errorf("joined error missing originals: %q", msg)
	}
}

func TestPublish_OnlyMatchingEventNameFires(t *testing.T) {
	b := newTestBus()
	var fooCount, barCount int
	b.Subscribe("foo", func(context.Context, DomainEvent) error {
		fooCount++
		return nil
	})
	b.Subscribe("bar", func(context.Context, DomainEvent) error {
		barCount++
		return nil
	})
	_ = b.Publish(context.Background(), testEvent{name: "foo"})
	_ = b.Publish(context.Background(), testEvent{name: "foo"})
	_ = b.Publish(context.Background(), testEvent{name: "bar"})

	if fooCount != 2 || barCount != 1 {
		t.Errorf("foo=%d bar=%d, want foo=2 bar=1", fooCount, barCount)
	}
}

func TestPublish_PassesContextToHandler(t *testing.T) {
	b := newTestBus()
	type ctxKey struct{}
	ctx := context.WithValue(context.Background(), ctxKey{}, "carried")

	var got any
	b.Subscribe("x", func(ctx context.Context, _ DomainEvent) error {
		got = ctx.Value(ctxKey{})
		return nil
	})
	_ = b.Publish(ctx, testEvent{name: "x"})
	if got != "carried" {
		t.Errorf("ctx value = %v, want 'carried'", got)
	}
}

// TestPublish_ExpiredContextSkipsDispatch guards a divergence: LocalBus and
// NATSBus previously diverged on an already-expired-context Publish —
// NATSBus's makeMsgHandler fail-fast skipped dispatch entirely
// on an already-expired deadline, while LocalBus unconditionally ran
// every handler regardless of ctx state, so identical application code
// behaved oppositely depending on which Bus backend was wired. The
// handler must NOT be invoked, and Publish must still return nil (no
// handlers ran, matching the "no subscribers" no-op contract).
func TestPublish_ExpiredContextSkipsDispatch(t *testing.T) {
	var buf threadSafeStringBuffer
	b := New(slog.New(slog.NewTextHandler(&buf, nil)))

	handlerInvoked := false
	b.Subscribe("order.created", func(_ context.Context, _ DomainEvent) error {
		handlerInvoked = true
		return nil
	})

	// Synthesize an already-expired deadline — context.WithDeadline in
	// the past returns a context already in the "Done" state.
	pastCtx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-1*time.Second))
	defer cancel()

	if err := b.Publish(pastCtx, testEvent{name: "order.created"}); err != nil {
		t.Errorf("Publish(expired ctx) = %v, want nil (matches NATSBus's fire-and-forget skip)", err)
	}
	if handlerInvoked {
		t.Error("handler was invoked for an already-expired ctx; expected dispatch to be skipped")
	}
	if !strings.Contains(buf.String(), "context already done") {
		t.Errorf("expected a Warn skip-log containing %q; got: %s", "context already done", buf.String())
	}
}

// TestPublish_LiveContextStillDispatches is the negative-space guard
// for the expired-context fast path: a ctx that is NOT yet Done must still dispatch normally —
// the fix must not make Publish skip on every input.
func TestPublish_LiveContextStillDispatches(t *testing.T) {
	b := newTestBus()
	handlerInvoked := false
	b.Subscribe("order.created", func(_ context.Context, _ DomainEvent) error {
		handlerInvoked = true
		return nil
	})
	if err := b.Publish(context.Background(), testEvent{name: "order.created"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if !handlerInvoked {
		t.Error("handler was not invoked for a live ctx; expected normal dispatch")
	}
}

// threadSafeStringBuffer is a minimal concurrency-safe io.Writer for
// tests asserting on slog output — mirrors threadSafeBuffer in
// nats_test.go but lives here since eventbus_test.go doesn't otherwise
// depend on the NATS test helpers.
type threadSafeStringBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (b *threadSafeStringBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *threadSafeStringBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

func TestSubscribe_DuringPublishDoesNotAffectInFlight(t *testing.T) {
	b := newTestBus()
	var ran []string
	b.Subscribe("x", func(ctx context.Context, _ DomainEvent) error {
		ran = append(ran, "first")
		// Register a new handler mid-flight — should not fire this time.
		b.Subscribe("x", func(context.Context, DomainEvent) error {
			ran = append(ran, "late")
			return nil
		})
		return nil
	})
	_ = b.Publish(context.Background(), testEvent{name: "x"})
	if len(ran) != 1 || ran[0] != "first" {
		t.Errorf("ran = %v, want [first]", ran)
	}
	// Second publish: late handler now fires.
	_ = b.Publish(context.Background(), testEvent{name: "x"})
	if len(ran) != 3 {
		t.Errorf("second publish ran = %v, want 3 entries", ran)
	}
}

func TestNew_NilLoggerUsesDefault(t *testing.T) {
	b := New(nil)
	if b.logger == nil {
		t.Fatal("nil logger not replaced")
		return
	}
	// Publish should not panic.
	_ = b.Publish(context.Background(), testEvent{name: "x"})
}

// TestPublish_PanicingHandlerIsRecovered_RemainingHandlersStillRun is the
// regression backstop for a panicking handler. Before the fix, a panicking handler
// propagated the panic to the publisher AND silently skipped all remaining
// registered handlers, violating the "all handlers run even if one fails"
// contract of the bus.
func TestPublish_PanicingHandlerIsRecovered_RemainingHandlersStillRun(t *testing.T) {
	b := newTestBus()
	var ran []string

	b.Subscribe("x", func(context.Context, DomainEvent) error {
		ran = append(ran, "before-panic")
		return nil
	})
	b.Subscribe("x", func(context.Context, DomainEvent) error {
		// This handler panics — the bus must recover it and continue.
		panic("handler exploded")
	})
	b.Subscribe("x", func(context.Context, DomainEvent) error {
		ran = append(ran, "after-panic")
		return nil
	})

	// Publish must NOT panic in the caller.
	err := b.Publish(context.Background(), testEvent{name: "x"})

	// A recovered panic must surface as an error to the publisher.
	if err == nil {
		t.Fatal("expected error from panicking handler, got nil")
	}
	if !contains(err.Error(), "panicked") {
		t.Errorf("error should mention the panic, got: %q", err.Error())
	}

	// Both non-panicking handlers must have run.
	if len(ran) != 2 {
		t.Errorf("handlers that ran = %v, want [before-panic after-panic]", ran)
	}
	if ran[0] != "before-panic" || ran[1] != "after-panic" {
		t.Errorf("unexpected run order: %v", ran)
	}
}

// TestPublish_PanicAndErrorHandlers_AllRunAndBothSurfaced verifies that
// when a mix of panicking and error-returning handlers is registered, every
// handler runs, and both failures are present in the joined error returned
// to the publisher.
func TestPublish_PanicAndErrorHandlers_AllRunAndBothSurfaced(t *testing.T) {
	b := newTestBus()
	var count atomic.Int32

	b.Subscribe("y", func(context.Context, DomainEvent) error {
		count.Add(1)
		return errors.New("normal error")
	})
	b.Subscribe("y", func(context.Context, DomainEvent) error {
		count.Add(1)
		panic("intentional panic")
	})
	b.Subscribe("y", func(context.Context, DomainEvent) error {
		count.Add(1)
		return nil
	})

	err := b.Publish(context.Background(), testEvent{name: "y"})
	if err == nil {
		t.Fatal("expected joined error, got nil")
	}
	if count.Load() != 3 {
		t.Errorf("handlers run = %d, want 3", count.Load())
	}
	if !contains(err.Error(), "normal error") {
		t.Errorf("joined error missing normal error: %q", err.Error())
	}
	if !contains(err.Error(), "panicked") {
		t.Errorf("joined error missing panic error: %q", err.Error())
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// TestLocalBus_RetryLaterIsNotAPublishError pins the in-process
// contract: a handler that defers with RetryLater (an in-flight
// duplicate seen by idempotency.ConsumerWrap) is not a publish failure —
// LocalBus has no redelivery a publisher could act on — so Publish keeps
// returning nil for it, while a real sibling failure still surfaces
// without the retry-later noise.
func TestLocalBus_RetryLaterIsNotAPublishError(t *testing.T) {
	b := newTestBus()
	b.Subscribe("order.created", func(context.Context, DomainEvent) error {
		return RetryLater(time.Second)
	})
	if err := b.Publish(context.Background(), testEvent{name: "order.created"}); err != nil {
		t.Fatalf("Publish returned %v for a retry-later-only dispatch; want nil", err)
	}

	boom := errors.New("boom")
	b.Subscribe("order.created", func(context.Context, DomainEvent) error { return boom })
	err := b.Publish(context.Background(), testEvent{name: "order.created"})
	if !errors.Is(err, boom) {
		t.Fatalf("Publish = %v; want the real sibling failure", err)
	}
	if errors.Is(err, ErrRetryLater) {
		t.Fatalf("Publish = %v; the retry-later outcome must be dropped from the joined error", err)
	}
}
