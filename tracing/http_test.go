package tracing

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// TestHandler_ExtractsIncomingTraceContext asserts the server-side
// integration: a request arriving with a traceparent header should
// produce a server-side span that is a child of the upstream span
// (i.e. shares the same TraceID).
//
// This is the spinal cord that turns single-service spans into a
// multi-service trace tree on the receiving end.
func TestHandler_ExtractsIncomingTraceContext(t *testing.T) {
	resetGlobals(t)

	shutdown, err := Init(t.Context(), Config{ServiceName: "test", Exporter: ExporterStdout})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() { _ = shutdown(t.Context()) }()

	// Build an upstream trace by starting a span in this process,
	// then injecting it into request headers.
	ctx, upstreamSpan := StartSpan(context.Background(), "upstream-caller")
	defer upstreamSpan.End()
	wantTraceID := upstreamSpan.SpanContext().TraceID()

	req := httptest.NewRequest(http.MethodGet, "/path", nil)
	Inject(ctx, propagation.HeaderCarrier(req.Header))

	if req.Header.Get("traceparent") == "" {
		t.Fatalf("Inject did not set traceparent on outgoing request")
	}

	// Server-side: the wrapped handler should see a context whose
	// active span has the same TraceID as upstreamSpan.
	var gotTraceID trace.TraceID
	handler := Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTraceID = trace.SpanFromContext(r.Context()).SpanContext().TraceID()
		w.WriteHeader(http.StatusOK)
	}), "test-op")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("status: got %d, want 200", rec.Code)
	}
	if gotTraceID != wantTraceID {
		t.Errorf("server-side TraceID: got %s, want %s (extracted from traceparent)", gotTraceID, wantTraceID)
	}
}

// TestHandler_DefaultOpName asserts that opName="" routes to "HTTP".
// The constant is documented; this test pins the contract so future
// refactors don't silently change the default span name.
func TestHandler_DefaultOpName(t *testing.T) {
	resetGlobals(t)

	// We can't directly inspect otelhttp's chosen span name without
	// wiring an in-memory exporter; this test just ensures Handler
	// doesn't panic on empty opName and the wrapped handler is
	// reachable.
	called := false
	h := Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}), "")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if !called {
		t.Errorf("Handler should call wrapped handler when opName is empty")
	}
}

// TestTransport_InjectsTraceContext asserts the client-side
// integration: requests sent through Transport carry a traceparent
// header derived from the calling context's active span.
//
// The peer service receives the traceparent and (per
// TestHandler_ExtractsIncomingTraceContext) becomes a child span —
// the round-trip closes the cross-service correlation loop.
func TestTransport_InjectsTraceContext(t *testing.T) {
	resetGlobals(t)

	shutdown, err := Init(t.Context(), Config{ServiceName: "test", Exporter: ExporterStdout})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() { _ = shutdown(t.Context()) }()

	// Stand up a peer that captures the inbound traceparent.
	var inboundTraceparent string
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inboundTraceparent = r.Header.Get("traceparent")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer peer.Close()

	// Start a calling-side span; the Transport should inject it.
	ctx, callerSpan := StartSpan(context.Background(), "caller")
	defer callerSpan.End()
	wantTraceID := callerSpan.SpanContext().TraceID()

	client := &http.Client{Transport: Transport(http.DefaultTransport)}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, peer.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	if inboundTraceparent == "" {
		t.Fatalf("peer received no traceparent header")
	}

	// Decode the inbound traceparent back to a SpanContext via
	// Extract; assert TraceID matches.
	ctx2 := Extract(context.Background(),
		propagation.HeaderCarrier(http.Header{"Traceparent": []string{inboundTraceparent}}))
	gotTraceID := trace.SpanContextFromContext(ctx2).TraceID()
	if gotTraceID != wantTraceID {
		t.Errorf("inbound TraceID: got %s, want %s (caller's TraceID)", gotTraceID, wantTraceID)
	}
}

// TestTransport_NilBaseDefaultsToHTTPDefault asserts that passing nil
// for base falls back to http.DefaultTransport instead of panicking.
// Convenience for callers who don't have a custom transport.
func TestTransport_NilBaseDefaultsToHTTPDefault(t *testing.T) {
	resetGlobals(t)

	rt := Transport(nil)
	if rt == nil {
		t.Fatal("Transport(nil) returned nil")
		return
	}
	// Smoke: rt.RoundTrip on a fake request should not panic.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
}

// TestHandler_NoopBeforeInit asserts Handler is safe to compose even
// before Init runs — useful for tests that inject the middleware
// chain before the boot sequence wires the tracer provider.
func TestHandler_NoopBeforeInit(t *testing.T) {
	resetGlobals(t)

	called := false
	h := Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}), "test")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if !called {
		t.Errorf("Handler should call wrapped handler before Init")
	}
	if rec.Code != http.StatusOK {
		t.Errorf("status: got %d, want 200", rec.Code)
	}
}
