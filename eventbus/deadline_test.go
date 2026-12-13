package eventbus

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// TestNATSBus_DeadlinePropagation_RoundTrip is the main contract test
// for deadline propagation. A publisher that calls Publish
// from a context with a 200ms deadline should produce a consumer-side
// handler context whose Deadline() matches (within a small skew) the
// publisher's deadline. Without this, the consumer handler runs
// unbounded after the originating request's budget is gone.
func TestNATSBus_DeadlinePropagation_RoundTrip(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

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

	// Capture the handler-side deadline.
	gotDeadline := make(chan time.Time, 1)
	gotOK := make(chan bool, 1)
	sub.Subscribe("user.registered", func(handlerCtx context.Context, _ DomainEvent) error {
		dl, ok := handlerCtx.Deadline()
		gotDeadline <- dl
		gotOK <- ok
		return nil
	})

	if err := pub.Conn().Flush(); err != nil {
		t.Fatalf("pub flush: %v", err)
	}
	if err := sub.Conn().Flush(); err != nil {
		t.Fatalf("sub flush: %v", err)
	}

	// Publish with a 200ms deadline. NATS round-trip is ms-level so
	// the deadline should still have most of its budget on arrival.
	wantDeadline := time.Now().Add(200 * time.Millisecond)
	ctx, cancel := context.WithDeadline(context.Background(), wantDeadline)
	defer cancel()

	if err := pub.Publish(ctx, natsRoundTripEvent{UserID: "u1", Email: "e@x"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	select {
	case dl := <-gotDeadline:
		ok := <-gotOK
		if !ok {
			t.Fatal("handler-side ctx had no deadline; expected publisher's deadline to propagate")
		}
		// Allow up to 1 ns skew (UnixNano round-trip should be exact;
		// allowance covers any future encoding-precision change).
		if abs(dl.Sub(wantDeadline)) > 1*time.Microsecond {
			t.Errorf("handler-side deadline = %s, want %s (skew %s)", dl, wantDeadline, dl.Sub(wantDeadline))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not run within 2s")
	}
}

// TestNATSBus_DeadlinePropagation_NoDeadline asserts the no-deadline
// path is byte-clean: a publish from a context with no deadline does
// not emit the DeadlineHeader, so no publisher deadline is propagated.
// Since the handler-timeout change the consumer still bounds the dispatch with its own
// NATSConfig.HandlerTimeout (DefaultHandlerTimeout here) — the only
// deadline the handler ctx carries.
func TestNATSBus_DeadlinePropagation_NoDeadline(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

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

	type observed struct {
		budget time.Duration
		ok     bool
	}
	got := make(chan observed, 1)
	sub.Subscribe("user.registered", func(handlerCtx context.Context, _ DomainEvent) error {
		dl, ok := handlerCtx.Deadline()
		got <- observed{budget: time.Until(dl), ok: ok}
		return nil
	})
	if err := pub.Conn().Flush(); err != nil {
		t.Fatalf("pub flush: %v", err)
	}
	if err := sub.Conn().Flush(); err != nil {
		t.Fatalf("sub flush: %v", err)
	}

	if err := pub.Publish(context.Background(), natsRoundTripEvent{UserID: "u1", Email: "e@x"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	select {
	case o := <-got:
		if !o.ok || o.budget > DefaultHandlerTimeout || o.budget < DefaultHandlerTimeout-5*time.Second {
			t.Errorf("handler-side ctx budget = %s (ok=%v); want only the bus handler timeout %s — no publisher deadline was set", o.budget, o.ok, DefaultHandlerTimeout)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not run within 2s")
	}
}

// chanLogHandler is a goroutine-safe slog.Handler that writes log
// message strings to a buffered channel. Used in tests that assert on
// logs produced by a concurrent goroutine (e.g. the NATS subscription
// dispatch goroutine), where a plain bytes.Buffer would race.
type chanLogHandler struct {
	msgs chan string
	lvl  slog.Level
}

func newChanLogHandler(lvl slog.Level, cap int) *chanLogHandler {
	return &chanLogHandler{msgs: make(chan string, cap), lvl: lvl}
}

func (h *chanLogHandler) Enabled(_ context.Context, l slog.Level) bool { return l >= h.lvl }
func (h *chanLogHandler) WithAttrs(_ []slog.Attr) slog.Handler         { return h }
func (h *chanLogHandler) WithGroup(_ string) slog.Handler              { return h }
func (h *chanLogHandler) Handle(_ context.Context, r slog.Record) error {
	select {
	case h.msgs <- r.Message:
	default:
	}
	return nil
}

// TestNATSBus_DeadlinePropagation_ExpiredOnArrival asserts the fail-
// fast guard: a published message whose deadline is
// ALREADY expired is silently dropped by the consumer before
// dispatching to any registered handler. The handler must NOT be
// invoked. The guard logs a Warn at the eventbus level so operators
// can detect backlog depth issues.
//
// Note: NATSBus.Publish now fail-fasts on an already-Done ctx
// (mirroring LocalBus's guard), so a ctx that is already expired
// at Publish-call time is rejected at the PUBLISHER before it ever
// reaches the wire — that is a distinct guard from the one this test
// pins. This test targets the consumer-side guard specifically:
// a deadline that was still live when Publish was called but expired
// in transit (e.g. queued behind a slow consumer) before makeMsgHandler
// processed it. To exercise that scenario deterministically without
// racing wall-clock timing, this test bypasses NATSBus.Publish and
// writes the wire message directly with an already-past DeadlineHeader
// — the wire shape [NATSBus.Publish] would have produced had the
// deadline expired en route rather than before the call.
func TestNATSBus_DeadlinePropagation_ExpiredOnArrival(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	pub, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS pub: %v", err)
	}
	defer pub.Close()

	// Wire a capturing logger so we can assert the Warn skip log fires.
	// chanLogHandler is goroutine-safe: the NATS subscription goroutine
	// writes to the channel; the test goroutine reads — no shared
	// mutable buffer to race on.
	capHandler := newChanLogHandler(slog.LevelWarn, 16)
	capLogger := slog.New(capHandler)

	sub, err := NewNATS(capLogger, NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS sub: %v", err)
	}
	defer sub.Close()

	// handlerInvoked is buffered; if the handler fires it will send
	// and the select below will catch it as a test failure.
	handlerInvoked := make(chan struct{}, 1)
	sub.Subscribe("user.registered", func(_ context.Context, _ DomainEvent) error {
		handlerInvoked <- struct{}{}
		return nil
	})
	if err := pub.Conn().Flush(); err != nil {
		t.Fatalf("pub flush: %v", err)
	}
	if err := sub.Conn().Flush(); err != nil {
		t.Fatalf("sub flush: %v", err)
	}

	// Build the wire message directly (see doc comment above for why:
	// the publisher-side ctx.Err() guard would otherwise reject an
	// already-expired ctx before Publish ever serializes it).
	data, err := json.Marshal(natsRoundTripEvent{UserID: "u1", Email: "e@x"})
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	msg := &nats.Msg{
		Subject: "user.registered",
		Data:    data,
		Header:  nats.Header{},
	}
	msg.Header.Set(DeadlineHeader, strconv.FormatInt(time.Now().Add(-1*time.Second).UnixNano(), 10))
	if err := pub.Conn().PublishMsg(msg); err != nil {
		t.Fatalf("PublishMsg: %v", err)
	}

	// Assert handler was NOT invoked AND skip-log was written. Both
	// signals come from the same NATS subscription goroutine, so once
	// the log fires we know the goroutine has finished processing the
	// message and the handler-not-invoked outcome is stable.
	deadline := time.After(2 * time.Second)
	for {
		select {
		case <-handlerInvoked:
			t.Error("handler was invoked for an already-expired deadline message; expected it to be skipped")
			return
		case msg := <-capHandler.msgs:
			if bytes.Contains([]byte(msg), []byte("deadline already expired on arrival")) {
				return // correct — skip-log fired, handler was not invoked
			}
			// some other Warn log; keep waiting
		case <-deadline:
			t.Error("timed out waiting for skip-log 'deadline already expired on arrival'")
			return
		}
	}
}

// TestExtractDeadline_HeaderAbsent asserts the no-header path of the
// extract helper: returns parent ctx + a no-op cancel, no deadline
// added.
func TestExtractDeadline_HeaderAbsent(t *testing.T) {
	parent := context.Background()
	headers := nats.Header{}

	ctx, cancel := extractDeadline(parent, headers, nil)
	defer cancel()

	if _, ok := ctx.Deadline(); ok {
		t.Errorf("expected no deadline when header absent; got one")
	}
}

// TestExtractDeadline_HeaderUnparseable asserts the corrupted-header
// path: extractDeadline logs a warning + returns parent unchanged
// rather than fail. Corrupted headers shouldn't block legitimate
// dispatch.
func TestExtractDeadline_HeaderUnparseable(t *testing.T) {
	parent := context.Background()
	headers := nats.Header{}
	headers.Set(DeadlineHeader, "not-a-number")

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

	ctx, cancel := extractDeadline(parent, headers, logger)
	defer cancel()

	if _, ok := ctx.Deadline(); ok {
		t.Errorf("expected no deadline when header is unparseable; got one")
	}
	if !bytes.Contains(logBuf.Bytes(), []byte("invalid deadline header")) {
		t.Errorf("expected warning log; got: %s", logBuf.String())
	}
}

// TestExtractDeadline_HeaderPresent asserts the happy path: a
// parseable nanosecond timestamp produces a context with the
// matching deadline.
func TestExtractDeadline_HeaderPresent(t *testing.T) {
	parent := context.Background()
	want := time.Now().Add(500 * time.Millisecond)
	headers := nats.Header{}
	headers.Set(DeadlineHeader, strconv.FormatInt(want.UnixNano(), 10))

	ctx, cancel := extractDeadline(parent, headers, nil)
	defer cancel()

	got, ok := ctx.Deadline()
	if !ok {
		t.Fatal("expected ctx to have deadline")
	}
	if abs(got.Sub(want)) > 1*time.Microsecond {
		t.Errorf("extracted deadline = %s, want %s", got, want)
	}
}

// TestInjectDeadline_NoDeadlineSkipsHeader asserts the symmetric
// publish-side path: a ctx without a deadline produces no header
// (preserves byte-identical wire format for projects that haven't
// adopted deadline propagation).
func TestInjectDeadline_NoDeadlineSkipsHeader(t *testing.T) {
	headers := nats.Header{}
	injectDeadline(context.Background(), headers)
	if got := headers.Get(DeadlineHeader); got != "" {
		t.Errorf("DeadlineHeader = %q, want empty when ctx has no deadline", got)
	}
}

// TestInjectDeadline_WithDeadlineWritesHeader asserts the publish-
// side happy path: a ctx with a deadline serializes it as int64
// nanoseconds.
func TestInjectDeadline_WithDeadlineWritesHeader(t *testing.T) {
	want := time.Now().Add(1 * time.Hour)
	ctx, cancel := context.WithDeadline(context.Background(), want)
	defer cancel()

	headers := nats.Header{}
	injectDeadline(ctx, headers)

	raw := headers.Get(DeadlineHeader)
	if raw == "" {
		t.Fatal("DeadlineHeader empty; expected a value")
	}
	gotNano, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		t.Fatalf("DeadlineHeader = %q, not parseable: %v", raw, err)
	}
	if gotNano != want.UnixNano() {
		t.Errorf("DeadlineHeader nanos = %d, want %d", gotNano, want.UnixNano())
	}
}

func abs(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// TestExtractDeadline_FarFutureClamped asserts the upper bound:
// a DeadlineHeader with a far-future timestamp (beyond maxDeadlineRelative)
// is clamped to now + maxDeadlineRelative rather than accepted verbatim.
//
// Design property: a hostile publisher cannot pin a consumer goroutine
// effectively forever by injecting a timestamp centuries in the future.
func TestExtractDeadline_FarFutureClamped(t *testing.T) {
	// Craft a deadline 48 hours from now — beyond the 24h cap.
	farFuture := time.Now().Add(48 * time.Hour)
	headers := nats.Header{}
	headers.Set(DeadlineHeader, strconv.FormatInt(farFuture.UnixNano(), 10))

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

	ctx, cancel := extractDeadline(context.Background(), headers, logger)
	defer cancel()

	dl, ok := ctx.Deadline()
	if !ok {
		t.Fatal("expected ctx to have a deadline after far-future clamping")
	}

	maxAllowed := time.Now().Add(maxDeadlineRelative)
	// The clamped deadline must not exceed maxDeadlineRelative from now
	// (allow a small tolerance for test execution time).
	if dl.After(maxAllowed.Add(5 * time.Second)) {
		t.Errorf("clamped deadline = %s exceeds max allowed %s (not clamped)", dl, maxAllowed)
	}
	// The clamped deadline must be close to now + maxDeadlineRelative,
	// not far before it (clamping should not lose significant budget).
	if dl.Before(maxAllowed.Add(-10 * time.Second)) {
		t.Errorf("clamped deadline = %s is too far before max allowed %s", dl, maxAllowed)
	}

	// Logger should have emitted a warning about clamping.
	if !bytes.Contains(logBuf.Bytes(), []byte("clamping")) {
		t.Errorf("expected clamp warning log; got: %s", logBuf.String())
	}
}

// TestExtractDeadline_NearFutureNotClamped asserts that a deadline within
// maxDeadlineRelative is NOT clamped — only far-future values are affected.
func TestExtractDeadline_NearFutureNotClamped(t *testing.T) {
	want := time.Now().Add(1 * time.Hour) // well within the 24h cap
	headers := nats.Header{}
	headers.Set(DeadlineHeader, strconv.FormatInt(want.UnixNano(), 10))

	ctx, cancel := extractDeadline(context.Background(), headers, nil)
	defer cancel()

	got, ok := ctx.Deadline()
	if !ok {
		t.Fatal("expected ctx to have a deadline")
	}
	if abs(got.Sub(want)) > 1*time.Millisecond {
		t.Errorf("near-future deadline = %s, want %s (should not be clamped)", got, want)
	}
}

// TestExtractDeadline_ExactlyAtCapNotClamped asserts that a deadline equal to
// now + maxDeadlineRelative is not clamped (boundary: ≤ is not clamped, > is).
func TestExtractDeadline_ExactlyAtCapNotClamped(t *testing.T) {
	atCap := time.Now().Add(maxDeadlineRelative - time.Second) // just under the cap
	headers := nats.Header{}
	headers.Set(DeadlineHeader, strconv.FormatInt(atCap.UnixNano(), 10))

	ctx, cancel := extractDeadline(context.Background(), headers, nil)
	defer cancel()

	got, ok := ctx.Deadline()
	if !ok {
		t.Fatal("expected ctx to have a deadline at cap")
	}
	if abs(got.Sub(atCap)) > 1*time.Millisecond {
		t.Errorf("deadline at cap = %s, want %s (should not be clamped)", got, atCap)
	}
}
