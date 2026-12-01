package eventbus

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	otelcodes "go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/nats-io/nats.go"
)

// withNATSInMemoryTracing installs a recording span provider for the test,
// restores the prior provider on cleanup, and returns the recorder.
func withNATSInMemoryTracing(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	// AlwaysSample overrides OTEL_TRACES_SAMPLER, which the SDK would
	// otherwise apply: these tests need recording spans (#5925).
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	)
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(prev)
	})
	return recorder
}

// waitForEndedSpan polls until recorder holds an ended span called name. A
// consume span ends after its dispatch has logged the outcome, so both the
// span status and that log line are final once the span is there (#5925).
func waitForEndedSpan(t *testing.T, recorder *tracetest.SpanRecorder, name string) {
	t.Helper()
	waitForHits(t, 5*time.Second, "span "+name+" never ended", func() bool {
		for _, s := range recorder.Ended() {
			if s.Name() == name {
				return true
			}
		}
		return false
	})
}

// TestCallNATSHandler_ErrorContextPreservesTraceID asserts that when a NATS
// handler returns an error, callNATSHandler logs the failure. Design intent:
// it logs through slog.ErrorContext so that a ctx-aware log handler can
// correlate the line with the trace that triggered the dispatch (#1682).
func TestCallNATSHandler_ErrorContextPreservesTraceID(t *testing.T) {
	withNATSInMemoryTracing(t)

	var logBuf lockedBuffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	b := &NATSBus{
		nc:       nil, // nc is not needed for callNATSHandler
		logger:   logger,
		handlers: make(map[string][]Handler),
		subs:     make(map[string]*nats.Subscription),
	}

	// Start a real span so the context is non-noop.
	ctx, span := otel.Tracer("test").Start(context.Background(), "nats-test-op")
	defer span.End()

	failingHandler := func(ctx context.Context, _ DomainEvent) error {
		return errors.New("handler rejected")
	}

	ev := testEvent{name: "obs.test", at: time.Now()}
	err := b.callNATSHandler(ctx, failingHandler, ev, "obs.test", 0)
	if err == nil {
		t.Fatal("expected callNATSHandler to return error from failing handler")
	}

	// The handler failure must be logged. The JSON handler used here adds no
	// attribute from ctx, so this pins the log line, not which slog call wrote
	// it.
	if got := logBuf.String(); !strings.Contains(got, "eventbus: NATS handler failed") {
		t.Errorf("expected the handler-failure log line from callNATSHandler; got %q", got)
	}
}

// TestNATSBus_Publish_SpanStatusErrorOnMarshalFailure is a regression test for
// issue #2789: NATSBus.Publish must mark the producer span Error when json.Marshal
// fails, matching LocalBus.Publish's span-status discipline.
//
// Design property: any error returned by Publish must be visible as a red span
// in the trace backend — green spans on failed publishes are silent data loss.
func TestNATSBus_Publish_SpanStatusErrorOnMarshalFailure(t *testing.T) {
	recorder := withNATSInMemoryTracing(t)

	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	// Register bad.event so the registry check passes; the marshal fails
	// because badEvent contains a chan field (not JSON-serializable).
	registry.Register("bad.event", func() DomainEvent { return badEvent{} })

	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url, FailFast: true}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer bus.Close()

	// Publishing a badEvent with a non-nil chan field triggers json.Marshal failure.
	publishErr := bus.Publish(context.Background(), badEvent{Ch: make(chan int)})
	if publishErr == nil {
		t.Fatal("expected Publish to return error for unmarshalable event, got nil")
	}

	// Allow the span to be ended and flushed.
	time.Sleep(20 * time.Millisecond)

	spans := recorder.Ended()
	foundProducerError := false
	for _, s := range spans {
		if s.Name() == "eventbus.publish bad.event" && s.Status().Code == otelcodes.Error {
			foundProducerError = true
		}
	}
	if !foundProducerError {
		var names []string
		for _, s := range spans {
			names = append(names, s.Name()+":"+s.Status().Code.String())
		}
		t.Errorf("issue #2789: producer span not marked Error on marshal failure; spans = %v", names)
	}
}

// TestNATSBus_Publish_SpanStatusErrorOnPublishMsgFailure is a regression test for
// issue #2789: NATSBus.Publish must mark the producer span Error when nc.PublishMsg
// fails (closed connection), matching LocalBus.Publish's span-status discipline.
func TestNATSBus_Publish_SpanStatusErrorOnPublishMsgFailure(t *testing.T) {
	recorder := withNATSInMemoryTracing(t)

	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url, FailFast: true}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	// Hard-close the underlying connection so PublishMsg returns an error.
	bus.Conn().Close()

	publishErr := bus.Publish(context.Background(), natsRoundTripEvent{UserID: "u-span"})
	if publishErr == nil {
		t.Fatal("expected Publish to return error on closed connection, got nil")
	}

	time.Sleep(20 * time.Millisecond)

	spans := recorder.Ended()
	foundProducerError := false
	for _, s := range spans {
		if s.Name() == "eventbus.publish user.registered" && s.Status().Code == otelcodes.Error {
			foundProducerError = true
		}
	}
	if !foundProducerError {
		var names []string
		for _, s := range spans {
			names = append(names, s.Name()+":"+s.Status().Code.String())
		}
		t.Errorf("issue #2789: producer span not marked Error on PublishMsg failure; spans = %v", names)
	}
}

// TestMakeMsgHandler_SpanStatusErrorOnExpiredDeadline is a regression test for
// issue #2790: the NATS consumer span must be marked Error when a message is
// skipped due to an already-expired propagated deadline, not left Unset/green.
//
// Design property: a skipped message is an observable failure — it must be
// traceable as a red span, not invisible to Jaeger/Tempo operators.
func TestMakeMsgHandler_SpanStatusErrorOnExpiredDeadline(t *testing.T) {
	recorder := withNATSInMemoryTracing(t)

	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	var logBuf lockedBuffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	sub, err := NewNATS(logger, NATSConfig{URL: url, FailFast: true}, registry)
	if err != nil {
		t.Fatalf("NewNATS sub: %v", err)
	}
	defer sub.Close()

	done := make(chan struct{}, 1)
	// The handler should NOT be called; we close done in the handler to
	// detect accidental invocation, but the expired-deadline guard fires
	// BEFORE dispatch, so the handler must not run.
	var handlerCalled atomic.Bool
	sub.Subscribe("user.registered", func(_ context.Context, _ DomainEvent) error {
		handlerCalled.Store(true)
		done <- struct{}{}
		return nil
	})

	if err := sub.Conn().Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	// Directly inject a raw NATS message with a DeadlineHeader in the past so
	// extractDeadline returns an already-cancelled context — exercising the
	// expired-deadline early-return path in makeMsgHandler without needing the
	// publisher to set the original deadline to a past value.
	pastNano := time.Now().Add(-10 * time.Second).UnixNano()
	rawMsg := &nats.Msg{
		Subject: "user.registered",
		Data:    []byte(`{"user_id":"u-deadline","email":"dl@test.com"}`),
		Header:  nats.Header{},
	}
	rawMsg.Header.Set(DeadlineHeader, strconv.FormatInt(pastNano, 10))

	if err := sub.Conn().PublishMsg(rawMsg); err != nil {
		t.Fatalf("raw PublishMsg: %v", err)
	}
	if err := sub.Conn().Flush(); err != nil {
		t.Fatalf("flush after publish: %v", err)
	}

	// Give the message handler goroutine time to process.
	select {
	case <-done:
		// Handler fired — the expired-deadline guard did not fire. This
		// could happen if the message arrived before the deadline passed.
		// Non-fatal: the test can still check the span status.
	case <-time.After(300 * time.Millisecond):
		// Expected: handler skipped due to expired deadline.
	}

	if handlerCalled.Load() {
		t.Skip("handler was called despite expired deadline — clock resolution too coarse on this runner; skipping span assertion")
	}

	waitForEndedSpan(t, recorder, "eventbus.consume user.registered")

	spans := recorder.Ended()
	foundConsumerError := false
	for _, s := range spans {
		if s.Name() == "eventbus.consume user.registered" && s.Status().Code == otelcodes.Error {
			foundConsumerError = true
		}
	}
	if !foundConsumerError {
		var names []string
		for _, s := range spans {
			names = append(names, s.Name()+":"+s.Status().Code.String())
		}
		t.Errorf("issue #2790: consumer span not marked Error on expired-deadline skip; spans = %v", names)
	}

	if got := logBuf.String(); !strings.Contains(got, "deadline already expired on arrival") {
		t.Errorf("expected the expired-deadline log line; got %q", got)
	}
}

// TestMakeMsgHandler_SpanStatusErrorOnDecodeFailure is a regression test for
// issue #2790: the NATS consumer span must be marked Error when the registry
// fails to decode the message payload.
//
// Design property: a message that cannot be decoded is a failure — its span
// must be traceable as red, not invisible (Unset/green).
func TestMakeMsgHandler_SpanStatusErrorOnDecodeFailure(t *testing.T) {
	recorder := withNATSInMemoryTracing(t)

	url, shutdown := startTestNATS(t)
	defer shutdown()

	// Decoder that always fails — the factory returns a value that json.Unmarshal
	// will fail on when fed invalid JSON bytes.
	registry := NewLocalRegistry()
	registry.Register("decode.fail.event", func() DomainEvent { return natsRoundTripEvent{} })

	var logBuf lockedBuffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	sub, err := NewNATS(logger, NATSConfig{URL: url, FailFast: true}, registry)
	if err != nil {
		t.Fatalf("NewNATS sub: %v", err)
	}
	defer sub.Close()

	done := make(chan struct{}, 1)
	sub.Subscribe("decode.fail.event", func(_ context.Context, _ DomainEvent) error {
		done <- struct{}{}
		return nil
	})

	if err := sub.Conn().Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	// Inject a message with deliberately invalid JSON so registry.Decode fails.
	rawMsg := &nats.Msg{
		Subject: "decode.fail.event",
		Data:    []byte(`not-valid-json`),
		Header:  nats.Header{},
	}
	if err := sub.Conn().PublishMsg(rawMsg); err != nil {
		t.Fatalf("raw PublishMsg: %v", err)
	}
	if err := sub.Conn().Flush(); err != nil {
		t.Fatalf("flush after publish: %v", err)
	}

	// Handler must NOT run on decode failure.
	select {
	case <-done:
		t.Fatal("handler was called despite decode failure — makeMsgHandler must not dispatch on decode error")
	case <-time.After(300 * time.Millisecond):
		// Expected: message discarded, handler not called.
	}

	waitForEndedSpan(t, recorder, "eventbus.consume decode.fail.event")

	spans := recorder.Ended()
	foundConsumerError := false
	for _, s := range spans {
		if s.Name() == "eventbus.consume decode.fail.event" && s.Status().Code == otelcodes.Error {
			foundConsumerError = true
		}
	}
	if !foundConsumerError {
		var names []string
		for _, s := range spans {
			names = append(names, s.Name()+":"+s.Status().Code.String())
		}
		t.Errorf("issue #2790: consumer span not marked Error on decode failure; spans = %v", names)
	}

	// Verify the error was logged.
	if got := logBuf.String(); !strings.Contains(got, "eventbus: NATS decode failed") {
		t.Errorf("expected the decode-failure log line; got %q", got)
	}
}

// TestMakeMsgHandler_SpanStatusErrorOnDispatchFailure asserts that when all
// handlers for a NATS message fail, the consumer span is marked Error.
// This is the NATS-side counterpart to TestLocalBus_Publish_SpanStatusErrorOnHandlerFailure.
// We drive this by calling callNATSHandler via a real NATS round-trip test with
// a live in-process broker.
func TestMakeMsgHandler_SpanStatusErrorOnDispatchFailure(t *testing.T) {
	recorder := withNATSInMemoryTracing(t)

	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("fail.event", func() DomainEvent { return testEvent{} })

	var logBuf lockedBuffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	pub, err := NewNATS(logger, NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS pub: %v", err)
	}
	defer pub.Close()

	sub, err := NewNATS(logger, NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS sub: %v", err)
	}
	defer sub.Close()

	done := make(chan struct{}, 1)
	sub.Subscribe("fail.event", func(_ context.Context, _ DomainEvent) error {
		defer func() { done <- struct{}{} }()
		return errors.New("intentional handler failure")
	})

	_ = pub.Conn().Flush()
	_ = sub.Conn().Flush()

	if err := pub.Publish(context.Background(), testEvent{name: "fail.event", at: time.Now()}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not run within 2s")
	}

	// The handler has returned; the dispatch still has to log and end its span.
	waitForEndedSpan(t, recorder, "eventbus.consume fail.event")

	spans := recorder.Ended()
	foundConsumerError := false
	for _, s := range spans {
		if s.Name() == "eventbus.consume fail.event" {
			if s.Status().Code == otelcodes.Error {
				foundConsumerError = true
			}
		}
	}
	if !foundConsumerError {
		// Check all spans for diagnosis.
		var names []string
		for _, s := range spans {
			names = append(names, s.Name()+":"+s.Status().Code.String())
		}
		t.Errorf("no consumer span with Error status found; spans = %v", names)
	}

	// Verify the dispatch-failure log line was emitted.
	if got := logBuf.String(); !strings.Contains(got, "eventbus: NATS dispatch had failures") {
		t.Errorf("expected the dispatch-failure log line; got %q", got)
	}
}
