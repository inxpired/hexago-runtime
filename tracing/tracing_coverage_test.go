package tracing

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestInit_ExporterOTLP_Reachable covers the ExporterOTLP branch inside
// doInit via the public Init path. otlptracehttp connects lazily, so the
// provider construction itself succeeds even when no collector is running;
// the branch under test is the "wire a real provider" arm, not any network
// path. Shutdown is called with a short deadline so the test stays fast.
//
// This is the delta that covers doInit lines 241-246, which are unreachable
// through NewProvider (NewProvider has its own OTLP branch tested elsewhere)
// and unreachable through the none/stdout Init paths that existing tests use.
func TestInit_ExporterOTLP_Reachable(t *testing.T) {
	resetGlobals(t)

	ctx := t.Context()
	shutdown, err := Init(ctx, Config{
		ServiceName: "svc-otlp-init",
		Exporter:    ExporterOTLP,
	})
	if err != nil {
		t.Fatalf("Init(ExporterOTLP): %v", err)
	}
	if shutdown == nil {
		t.Fatal("Init(ExporterOTLP) must return non-nil Shutdown")
		return
	}
	// Drive the Shutdown with a tight deadline so the export attempt
	// (which will fail: no collector) doesn't hold up the test.
	shutCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	// Error is expected (no collector reachable) but we don't assert on it;
	// the branch under test is the provider-construction arm, not the
	// flush-to-collector arm.
	_ = shutdown(shutCtx)
}

// TestInit_ExporterOTLP_SameServiceNameIdempotent verifies the same-name
// idempotency rule continues to hold when the first Init used ExporterOTLP:
// a second call with the same service name must return the original Shutdown
// without error (no ErrAlreadyInitialized).
func TestInit_ExporterOTLP_SameServiceNameIdempotent(t *testing.T) {
	resetGlobals(t)

	ctx := t.Context()
	_, err := Init(ctx, Config{ServiceName: "svc-otlp-idem", Exporter: ExporterOTLP})
	if err != nil {
		t.Fatalf("first Init(ExporterOTLP): %v", err)
	}
	_, err = Init(ctx, Config{ServiceName: "svc-otlp-idem", Exporter: ExporterOTLP})
	if err != nil {
		t.Errorf("second Init same service name: got %v, want nil", err)
	}
}

// TestInit_ExporterOTLP_ErrorBranch covers the doInit ExporterOTLP error arm:
// the error is triggered by passing a pre-cancelled context to Init.
// otlptracehttp.New propagates the context cancellation through its Start
// call, producing a non-nil error that doInit must wrap and surface.
//
// This test must use a fresh process-global state (resetGlobals) because Init
// stores success state in a mutex-guarded bool; a failed first call leaves
// initDone=false (retryable), but we want a clean slate regardless.
func TestInit_ExporterOTLP_ErrorBranch(t *testing.T) {
	resetGlobals(t)

	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel() // pre-cancel so otlptracehttp.New propagates the cancellation

	shutdown, err := Init(cancelledCtx, Config{
		ServiceName: "svc-otlp-err",
		Exporter:    ExporterOTLP,
	})
	// The error must wrap context.Canceled; the exact chain is:
	// "tracing: otlp exporter: context canceled"
	if err == nil {
		t.Fatal("Init with cancelled context + ExporterOTLP must return an error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Init OTLP error should wrap context.Canceled; got: %v", err)
	}
	// Returned Shutdown must be non-nil and safe (it's the noopShutdown).
	if shutdown == nil {
		t.Fatal("Init must return non-nil Shutdown even on error")
		return
	}
	if err := shutdown(context.Background()); err != nil {
		t.Errorf("noopShutdown on OTLP error path: %v", err)
	}
}

// TestNewProvider_ExporterOTLP_ErrorBranch covers the NewProvider ExporterOTLP
// error arm (tracing.go:292-294) via the same cancelled-context technique.
// NewProvider's OTLP path is independent of Init so it doesn't need resetGlobals.
func TestNewProvider_ExporterOTLP_ErrorBranch(t *testing.T) {
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	_, shutdown, err := NewProvider(cancelledCtx, Config{
		ServiceName: "svc-np-otlp-err",
		Exporter:    ExporterOTLP,
	})
	if err == nil {
		t.Fatal("NewProvider with cancelled context + ExporterOTLP must return an error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("NewProvider OTLP error should wrap context.Canceled; got: %v", err)
	}
	if shutdown == nil {
		t.Fatal("NewProvider must return non-nil Shutdown even on error")
		return
	}
	if err := shutdown(context.Background()); err != nil {
		t.Errorf("noopShutdown on NewProvider OTLP error path: %v", err)
	}
}

// TestTracer_NonNilProviderPath pins Tracer()'s simplified path after the
// dead nil-guard was removed (issue #2049): otel.GetTracerProvider() always
// returns a non-nil delegating provider (OTEL SDK invariant, v1.43.0+), so
// Tracer() now calls it directly without a nil-check.
//
// This test documents the contract and confirms the code path runs without
// panic, returning a usable non-nil tracer.
func TestTracer_NonNilProviderPath(t *testing.T) {
	resetGlobals(t)
	// Call Tracer with a custom name (not the "" path, which is exercised
	// by TestTracer_DefaultInstrumentationName) to confirm the direct
	// GetTracerProvider().Tracer(...) path.
	tr := Tracer("custom-instrumentation")
	if tr == nil {
		t.Fatal("Tracer(custom) returned nil; expected non-nil tracer")
		return
	}
	_, span := tr.Start(context.Background(), "custom-smoke")
	span.End()
}
