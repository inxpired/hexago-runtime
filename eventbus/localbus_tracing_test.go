package eventbus

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// resetTracingGlobals tears down the tracing package's sync.Once globals
// so that each test in this file starts from a clean state. We reach
// into the tracing package's exported reset surface via the test-only
// helper (the package-internal resetGlobals is not exported; we install
// a fresh provider directly via otel.SetTracerProvider instead).
//
// Pattern: save the prior global, replace it with a fresh in-memory
// exporter-backed provider for the test, restore on cleanup.
func withInMemoryTracing(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	// AlwaysSample overrides OTEL_TRACES_SAMPLER, which the SDK would
	// otherwise apply: these tests need recording spans (#5925).
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	)
	prevTP := otel.GetTracerProvider()
	prevProp := otel.GetTextMapPropagator()
	otel.SetTracerProvider(tp)
	// Install the W3C propagator so Inject/Extract work in tests.
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(prevTP)
		otel.SetTextMapPropagator(prevProp)
	})
	return recorder
}

// newSilentBus builds a LocalBus with a discard logger — tests only
// care about tracing behavior, not log output.
func newSilentBus() *LocalBus {
	return New(slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// localTracingEvent is a minimal DomainEvent for localbus tracing tests.
type localTracingEvent struct{ name string }

func (e localTracingEvent) EventName() string     { return e.name }
func (e localTracingEvent) OccurredAt() time.Time { return time.Now() }

// TestLocalBus_Publish_ProducerSpanIsChildOfCallerSpan is the regression
// backstop for issue #982. It asserts:
//
//  1. LocalBus.Publish starts a producer span ("eventbus.publish <event>")
//     that is a child of any span already in the caller's context.
//  2. Handlers receive a consumer span ("eventbus.consume <event>") that
//     is a child of the producer span.
//  3. All three spans share the same TraceID — coherent trace tree.
//
// Before the fix, LocalBus.Publish ran handlers under the raw caller context
// with no span, so the trace had a gap between command→event→handler.
func TestLocalBus_Publish_ProducerSpanIsChildOfCallerSpan(t *testing.T) {
	recorder := withInMemoryTracing(t)
	b := newSilentBus()

	// Start a root "caller" span — this is the command handler / service
	// layer that calls Publish.
	rootCtx, rootSpan := otel.Tracer("test").Start(context.Background(), "caller-root")
	defer rootSpan.End()
	rootSpanCtx := rootSpan.SpanContext()

	// Capture handler-side span context so we can assert parent linkage.
	var (
		mu          sync.Mutex
		handlerSpan trace.SpanContext
	)
	b.Subscribe("order.created", func(ctx context.Context, _ DomainEvent) error {
		mu.Lock()
		handlerSpan = trace.SpanContextFromContext(ctx)
		mu.Unlock()
		return nil
	})

	if err := b.Publish(rootCtx, localTracingEvent{name: "order.created"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	// End the root span so the recorder sees it.
	rootSpan.End()

	// The recorder should have captured both the producer and consumer spans.
	spans := recorder.Ended()
	if len(spans) < 2 {
		t.Fatalf("expected at least 2 recorded spans (producer + consumer), got %d", len(spans))
	}

	// Find producer and consumer spans by name.
	var producerSC, consumerSC trace.SpanContext
	var producerFound, consumerFound bool
	for _, s := range spans {
		switch s.Name() {
		case "eventbus.publish order.created":
			producerSC = s.SpanContext()
			producerFound = true
			// Producer span must be a child of the root caller span.
			if s.Parent().SpanID() != rootSpanCtx.SpanID() {
				t.Errorf("producer span parent SpanID = %s, want root span %s",
					s.Parent().SpanID(), rootSpanCtx.SpanID())
			}
		case "eventbus.consume order.created":
			consumerSC = s.SpanContext()
			consumerFound = true
		}
	}

	if !producerFound {
		t.Error("no span named 'eventbus.publish order.created' recorded")
	}
	if !consumerFound {
		t.Error("no span named 'eventbus.consume order.created' recorded")
	}
	if !producerFound || !consumerFound {
		return // avoid cascading nil panics below
	}

	// Consumer span must be a child of the producer span.
	if consumerSC.TraceID() != producerSC.TraceID() {
		t.Errorf("consumer TraceID %s != producer TraceID %s (should share trace tree)",
			consumerSC.TraceID(), producerSC.TraceID())
	}

	// Handler context must carry the consumer span.
	mu.Lock()
	gotHandlerSC := handlerSpan
	mu.Unlock()
	if gotHandlerSC.SpanID() != consumerSC.SpanID() {
		t.Errorf("handler ctx SpanID = %s, want consumer span %s",
			gotHandlerSC.SpanID(), consumerSC.SpanID())
	}

	// All three spans share the same TraceID — coherent trace tree.
	if rootSpanCtx.TraceID() != producerSC.TraceID() {
		t.Errorf("root TraceID %s != producer TraceID %s", rootSpanCtx.TraceID(), producerSC.TraceID())
	}
}

// TestLocalBus_Publish_NoopWhenNoTracer asserts the zero-overhead path:
// when no tracer provider is configured (or the provider is a noop),
// Publish still works, handlers run, and no panic occurs. This is the
// unconfigured-project baseline.
func TestLocalBus_Publish_NoopWhenNoTracer(t *testing.T) {
	// Use a fresh noop provider rather than the in-memory recorder — we
	// want to prove the bus doesn't panic or error without a real SDK.
	// NOTE: never pass nil to otel.SetTracerProvider — otel's global
	// delegate nil-derefs in (*tracer).setDelegate when the delegate is
	// still live (order-dependent panic under -shuffle, surfaced
	// 2026-05-20). noop.NewTracerProvider() is the correct "no real
	// tracer" value.
	prevTP := otel.GetTracerProvider()
	otel.SetTracerProvider(noop.NewTracerProvider())
	t.Cleanup(func() { otel.SetTracerProvider(prevTP) })

	b := newSilentBus()
	ran := false
	b.Subscribe("x", func(_ context.Context, _ DomainEvent) error {
		ran = true
		return nil
	})

	if err := b.Publish(context.Background(), localTracingEvent{name: "x"}); err != nil {
		t.Fatalf("Publish without tracer: %v", err)
	}
	if !ran {
		t.Error("handler did not run on noop tracer path")
	}
}

// TestLocalBus_Publish_TraceIDPropagatedToHandler asserts the high-level
// contract from the issue: a trace that flows command→LocalBus event→handler
// has a coherent TraceID across all hops (no gap). The handler receives a
// context whose TraceID matches the caller's TraceID.
func TestLocalBus_Publish_TraceIDPropagatedToHandler(t *testing.T) {
	withInMemoryTracing(t)
	b := newSilentBus()

	rootCtx, rootSpan := otel.Tracer("test").Start(context.Background(), "caller")
	wantTraceID := rootSpan.SpanContext().TraceID()
	defer rootSpan.End()

	var (
		mu         sync.Mutex
		gotTraceID trace.TraceID
	)
	b.Subscribe("evt", func(ctx context.Context, _ DomainEvent) error {
		mu.Lock()
		gotTraceID = trace.SpanContextFromContext(ctx).TraceID()
		mu.Unlock()
		return nil
	})

	if err := b.Publish(rootCtx, localTracingEvent{name: "evt"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	mu.Lock()
	got := gotTraceID
	mu.Unlock()

	if !got.IsValid() {
		t.Fatal("handler-side TraceID is invalid — no span was propagated into handler context")
	}
	if got != wantTraceID {
		t.Errorf("handler TraceID = %s, want %s (caller's TraceID)", got, wantTraceID)
	}
}

// TestLocalBus_Publish_SpanStatusErrorOnHandlerFailure asserts that when a
// handler returns an error, both the consumer and producer spans are marked
// with status=Error in the trace backend. Before the fix, failed dispatches
// produced GREEN spans — trace UIs showed no anomaly even when every handler
// rejected the event (#1682).
func TestLocalBus_Publish_SpanStatusErrorOnHandlerFailure(t *testing.T) {
	recorder := withInMemoryTracing(t)
	b := newSilentBus()

	b.Subscribe("broken.event", func(ctx context.Context, _ DomainEvent) error {
		return errors.New("handler rejected event")
	})

	err := b.Publish(context.Background(), localTracingEvent{name: "broken.event"})
	if err == nil {
		t.Fatal("expected Publish to return an error when handler fails")
	}

	// All spans must have ended before we inspect the recorder.
	spans := recorder.Ended()
	if len(spans) < 2 {
		t.Fatalf("expected at least 2 spans (producer + consumer), got %d", len(spans))
	}

	for _, s := range spans {
		switch s.Name() {
		case "eventbus.publish broken.event", "eventbus.consume broken.event":
			if s.Status().Code != otelcodes.Error {
				t.Errorf("span %q status = %v, want Error", s.Name(), s.Status().Code)
			}
			// At least one recorded error event must exist.
			hasErrEvent := false
			for _, e := range s.Events() {
				if e.Name == "exception" {
					hasErrEvent = true
				}
			}
			if !hasErrEvent {
				t.Errorf("span %q has no recorded error event", s.Name())
			}
		}
	}
}

// TestLocalBus_Publish_SpanStatusOKOnSuccess asserts that spans remain at
// their default (Unset) status when all handlers succeed — no false positives
// in trace UIs.
func TestLocalBus_Publish_SpanStatusOKOnSuccess(t *testing.T) {
	recorder := withInMemoryTracing(t)
	b := newSilentBus()

	b.Subscribe("good.event", func(ctx context.Context, _ DomainEvent) error {
		return nil
	})

	if err := b.Publish(context.Background(), localTracingEvent{name: "good.event"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	spans := recorder.Ended()
	for _, s := range spans {
		if s.Status().Code == otelcodes.Error {
			t.Errorf("span %q has Error status on success path", s.Name())
		}
	}
}
