package eventbus

import (
	"context"
	"sort"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/tracing"
	"github.com/nats-io/nats.go"
	"go.opentelemetry.io/otel/trace"
)

// TestNATSHeaderCarrier_Keys pins natsHeaderCarrier.Keys() — the
// propagation.TextMapCarrier method propagators rarely call (so the
// round-trip integration tests never reach it): it must return every
// header name present, and an empty slice (not nil-deref) for an empty
// carrier.
func TestNATSHeaderCarrier_Keys(t *testing.T) {
	c := natsHeaderCarrier(nats.Header{
		"Traceparent": {"00-abc-def-01"},
		"X-Tenant":    {"acme"},
		"Baggage":     {"k=v"},
	})
	got := c.Keys()
	sort.Strings(got)
	want := []string{"Baggage", "Traceparent", "X-Tenant"}
	if len(got) != len(want) {
		t.Fatalf("Keys() = %v; want the 3 header names %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Keys()[%d] = %q; want %q (full: %v)", i, got[i], want[i], got)
		}
	}

	if k := natsHeaderCarrier(nats.Header{}).Keys(); len(k) != 0 {
		t.Errorf("empty carrier Keys() = %v; want empty", k)
	}
}

// TestNATSBus_TracePropagation_RoundTrip is the spinal-cord test for
// PR D. It asserts a trace tree spanning publish → wire → consume:
//
//   - Publisher starts a span S0.
//   - NATSBus.Publish(ctx) starts a producer span S1 (child of S0)
//     and injects S1's trace context into the NATS message headers.
//   - Subscriber's makeMsgHandler extracts the headers, starts a
//     consumer span S2 (child of S1), and dispatches handlers under
//     S2's context.
//
// We assert: the handler-side trace.SpanContextFromContext has the
// SAME TraceID as S0 → S1 → S2 are coherent across the wire.
//
// This is the property a microservices project loses when the
// envelope drops trace context — and the property restored by
// eventbus/tracing.go's natsHeaderCarrier.
func TestNATSBus_TracePropagation_RoundTrip(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	// Wire a real OTEL tracer provider so spans actually get
	// TraceIDs. ExporterStdout produces the SDK provider; we don't
	// care about the printed output for this test, only that the
	// spans have non-zero TraceIDs to round-trip across the carrier.
	//
	// tracing.Init is sync.Once-protected — first call wins. If a
	// prior test in this binary already initialized tracing with a
	// different exporter, the subsequent SpanContext.IsValid()
	// check below catches the mismatch and Skips with a clear
	// reason rather than silently asserting on garbage.
	tracingShutdown, err := tracing.Init(t.Context(), tracing.Config{
		ServiceName: "eventbus-test",
		Exporter:    tracing.ExporterStdout,
	})
	if err != nil {
		t.Fatalf("tracing.Init: %v", err)
	}
	defer func() { _ = tracingShutdown(t.Context()) }()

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

	// Capture the handler-side TraceID so we can compare against
	// the publisher's.
	gotTraceID := make(chan trace.TraceID, 1)
	sub.Subscribe("user.registered", func(handlerCtx context.Context, _ DomainEvent) error {
		gotTraceID <- trace.SpanContextFromContext(handlerCtx).TraceID()
		return nil
	})

	if err := pub.Conn().Flush(); err != nil {
		t.Fatalf("pub flush: %v", err)
	}
	if err := sub.Conn().Flush(); err != nil {
		t.Fatalf("sub flush: %v", err)
	}

	// Publisher-side: start a root span, then publish from inside it.
	rootCtx, rootSpan := tracing.StartSpan(context.Background(), "publisher-root")
	defer rootSpan.End()
	wantTraceID := rootSpan.SpanContext().TraceID()
	if !wantTraceID.IsValid() {
		t.Skip("noop tracer produced an invalid TraceID; tracing.ExporterStdout was supposed to install a real provider")
	}

	if err := pub.Publish(rootCtx, natsRoundTripEvent{UserID: "u1", Email: "e@x"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	select {
	case got := <-gotTraceID:
		if got != wantTraceID {
			t.Errorf("handler-side TraceID = %s, want %s (publisher's root TraceID)", got, wantTraceID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not run within 2s")
	}
}

// TestNATSBus_TracePropagation_NoUpstreamTrace asserts the
// without-tracing path stays clean: a Publish from a context that
// has no active span still works (consumer side gets an invalid /
// fresh SpanContext as expected). Protects against a regression
// where a missing span context panics at the carrier or causes a
// publish-side error.
func TestNATSBus_TracePropagation_NoUpstreamTrace(t *testing.T) {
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

	delivered := make(chan struct{}, 1)
	sub.Subscribe("user.registered", func(_ context.Context, _ DomainEvent) error {
		delivered <- struct{}{}
		return nil
	})

	if err := pub.Conn().Flush(); err != nil {
		t.Fatalf("pub flush: %v", err)
	}
	if err := sub.Conn().Flush(); err != nil {
		t.Fatalf("sub flush: %v", err)
	}

	// No tracing.Init / no rootSpan — publish straight from Background.
	if err := pub.Publish(context.Background(), natsRoundTripEvent{UserID: "u1", Email: "e@x"}); err != nil {
		t.Fatalf("Publish without tracing: %v", err)
	}

	select {
	case <-delivered:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not run within 2s on no-tracing path")
	}
}
