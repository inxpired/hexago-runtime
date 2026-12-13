package tracing

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.41.0"
	"go.opentelemetry.io/otel/trace"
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
// dead nil-guard was removed: otel.GetTracerProvider() always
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

// TestFromEnv asserts the env-var → ExporterKind mapping. Bound to
// the documented contract in [HEXAGO_TRACE_EXPORTER]'s godoc; if a
// future PR adds an exporter (e.g. ExporterFile), update this table.
func TestFromEnv(t *testing.T) {
	cases := []struct {
		env  string
		want ExporterKind
	}{
		{"", ExporterNone},
		{"none", ExporterNone},
		{"NONE", ExporterNone},
		{"  none  ", ExporterNone},
		{"stdout", ExporterStdout},
		{"STDOUT", ExporterStdout},
		{"otlp", ExporterOTLP},
		{"OTLP", ExporterOTLP},
		{"unknown", ExporterNone}, // safe fallback per godoc
	}
	for _, tc := range cases {
		t.Setenv(HEXAGO_TRACE_EXPORTER, tc.env)
		if got := FromEnv(); got != tc.want {
			t.Errorf("FromEnv with env=%q: got %q, want %q", tc.env, got, tc.want)
		}
	}
}

// TestTracerNoopBeforeInit pins the zero-overhead default contract:
// an unconfigured project (no real exporter wired) gets a noop tracer
// whose spans carry an invalid SpanContext — nothing is exported.
//
// The SpanContext-invalid half is asserted via NewProvider(ExporterNone),
// the package's documented isolation seam that yields the noop tracer
// WITHOUT touching the process-global. This is deliberate, not
// incidental (per the test-authoring discipline: assert the design
// property, not an order-fragile shape): otel.SetTracerProvider is
// process-ONE-SHOT — the first caller wins and later sets (including
// resetGlobals' t.Cleanup restore) are silently ignored by otel. So
// "the global Tracer() is noop" becomes false the moment ANY sibling
// TestInit_<stdout/otlp> test runs first under -shuffle and permanently
// wires a real global provider. The design property is
// "unconfigured ⇒ noop ⇒ invalid SpanContext", which NewProvider
// expresses order-independently. The global Tracer()/StartSpan path is
// still smoke-checked for its order-INDEPENDENT guarantees (non-nil
// tracer/span/ctx, no panic).
func TestTracerNoopBeforeInit(t *testing.T) {
	resetGlobals(t)

	// Order-independent global-path smoke: Tracer()/StartSpan must
	// always return usable non-nil values and never panic, regardless
	// of whether a sibling test already consumed otel's one-shot global.
	if tr := Tracer(""); tr == nil {
		t.Fatal("Tracer() returned nil")
		return
	}
	ctx, span := StartSpan(context.Background(), "test")
	defer span.End()
	if span == nil {
		t.Fatal("StartSpan returned nil span")
		return
	}
	if ctx == nil {
		t.Error("StartSpan returned nil context")
	}

	// Property: the unconfigured (ExporterNone) tracer is a noop — its
	// spans have an invalid SpanContext (nothing exported). NewProvider
	// is the documented seam yielding this tracer WITHOUT touching the
	// one-shot process-global, so the assertion is order-independent
	// under -shuffle.
	noopTr, shutdown, err := NewProvider(context.Background(), Config{
		ServiceName: "noop-before-init",
		Exporter:    ExporterNone,
	})
	if err != nil {
		t.Fatalf("NewProvider(ExporterNone): %v", err)
	}
	defer func() { _ = shutdown(context.Background()) }()
	_, noopSpan := noopTr.Start(context.Background(), "test")
	defer noopSpan.End()
	if noopSpan.SpanContext().IsValid() {
		t.Error("expected unconfigured (ExporterNone) span to have invalid SpanContext")
	}
}

// TestInit_ServiceNameRequired asserts the up-front validation:
// Init with empty ServiceName returns ErrServiceNameRequired so
// misconfig surfaces at boot, not at the first debug session.
func TestInit_ServiceNameRequired(t *testing.T) {
	resetGlobals(t)

	_, err := Init(t.Context(), Config{})
	if !errors.Is(err, ErrServiceNameRequired) {
		t.Errorf("Init with empty ServiceName: got %v, want ErrServiceNameRequired", err)
	}
}

// TestInit_UnknownExporter asserts that ExporterKind values outside
// the documented set surface as ErrUnknownExporter — protects
// operators from silent fallbacks when HEXAGO_TRACE_EXPORTER has a typo
// AND callers explicitly pass it through Config.
func TestInit_UnknownExporter(t *testing.T) {
	resetGlobals(t)

	_, err := Init(t.Context(), Config{ServiceName: "test", Exporter: "garbage"})
	if !errors.Is(err, ErrUnknownExporter) {
		t.Errorf("Init with unknown exporter: got %v, want ErrUnknownExporter", err)
	}
}

// TestInit_NoneExporterShutdownIsNoop asserts that Init with
// ExporterNone returns a Shutdown that succeeds without doing any
// work — the contract for projects that haven't wired a backend.
func TestInit_NoneExporterShutdownIsNoop(t *testing.T) {
	resetGlobals(t)

	shutdown, err := Init(t.Context(), Config{ServiceName: "test", Exporter: ExporterNone})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if shutdown == nil {
		t.Fatal("Shutdown should be non-nil even for ExporterNone")
		return
	}
	if err := shutdown(t.Context()); err != nil {
		t.Errorf("Shutdown for ExporterNone: %v", err)
	}
	// Repeat call should still succeed (idempotent).
	if err := shutdown(t.Context()); err != nil {
		t.Errorf("Second Shutdown call: %v", err)
	}
}

// TestInit_StdoutExporterRoundtrip asserts that with ExporterStdout
// wired, StartSpan produces a span whose SpanContext is *valid* —
// i.e. has real trace + span IDs. Without exporting verification
// we rely on this signal as proof the SDK provider replaced the
// noop default.
func TestInit_StdoutExporterRoundtrip(t *testing.T) {
	resetGlobals(t)

	shutdown, err := Init(t.Context(), Config{ServiceName: "test", Exporter: ExporterStdout})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() { _ = shutdown(t.Context()) }()

	ctx, span := StartSpan(context.Background(), "test-span")
	defer span.End()

	if !span.SpanContext().IsValid() {
		t.Errorf("expected real span context after Init(ExporterStdout); got invalid")
	}
	if !span.SpanContext().HasTraceID() {
		t.Errorf("expected non-zero TraceID after Init(ExporterStdout)")
	}
	if !span.SpanContext().HasSpanID() {
		t.Errorf("expected non-zero SpanID after Init(ExporterStdout)")
	}
	assertSameSpan(t, trace.SpanFromContext(ctx), span)
}

// assertSameSpan checks, by span context, that got (read back from a context)
// is the span want. Comparing the two Span values panics for a span the
// sampler dropped: the SDK returns a value type there that holds a TraceState,
// which is not comparable.
func assertSameSpan(t *testing.T, got, want trace.Span) {
	t.Helper()
	if !got.SpanContext().Equal(want.SpanContext()) {
		t.Errorf("StartSpan should attach span to returned context: got span %s, want %s",
			got.SpanContext().SpanID(), want.SpanContext().SpanID())
	}
}

// TestInit_Idempotent_SameServiceName asserts that calling Init twice with
// the same service name is idempotent: the second call returns a non-nil
// Shutdown and nil error — safe for main.go + test fixture both calling
// Init with the same name.
func TestInit_Idempotent_SameServiceName(t *testing.T) {
	resetGlobals(t)

	shutdown1, err := Init(t.Context(), Config{ServiceName: "test", Exporter: ExporterNone})
	if err != nil {
		t.Fatalf("first Init: %v", err)
	}
	shutdown2, err := Init(t.Context(), Config{ServiceName: "test", Exporter: ExporterNone})
	if err != nil {
		t.Fatalf("second Init same name: %v", err)
	}
	if shutdown1 == nil || shutdown2 == nil {
		t.Fatal("both Init calls should return non-nil Shutdown")
	}
}

// TestInit_DifferentServiceName_ReturnsErrAlreadyInitialized asserts the
// multi-service footgun contract: calling Init a second time with a
// DIFFERENT service name returns ErrAlreadyInitialized rather than
// silently dropping the new name. The returned Shutdown is still non-nil
// and safe to call (deferred `shutdown(ctx)` at the call site stays safe).
// Callers that need per-service isolated providers should use NewProvider.
func TestInit_DifferentServiceName_ReturnsErrAlreadyInitialized(t *testing.T) {
	resetGlobals(t)

	_, err := Init(t.Context(), Config{ServiceName: "service-a", Exporter: ExporterNone})
	if err != nil {
		t.Fatalf("first Init: %v", err)
	}
	shutdown2, err := Init(t.Context(), Config{ServiceName: "service-b", Exporter: ExporterNone})
	if !errors.Is(err, ErrAlreadyInitialized) {
		t.Errorf("second Init with different service name: got %v, want ErrAlreadyInitialized", err)
	}
	if shutdown2 == nil {
		t.Error("second Init must return non-nil Shutdown even on ErrAlreadyInitialized (caller may defer it)")
	}
	// Verify the returned Shutdown is a safe no-op.
	if err := shutdown2(t.Context()); err != nil {
		t.Errorf("no-op Shutdown on ErrAlreadyInitialized path: %v", err)
	}
}

// TestInit_FailedInitIsRetryable is the regression backstop for a failed first Init:
// a failed first Init (e.g. ErrServiceNameRequired) must NOT permanently latch
// the error. A second call with a corrected Config must succeed and return a
// non-nil Shutdown with nil error — tracing must be fully operational after
// the retry.
//
// Prior to the fix, sync.Once consumed the first-call attempt regardless of
// outcome; the corrected call returned the stale cached error and tracing
// stayed no-op forever. The fix replaces sync.Once with a mutex + initDone
// bool that is set only on success, so failed attempts are retryable.
func TestInit_FailedInitIsRetryable(t *testing.T) {
	resetGlobals(t)

	// First call: intentionally invalid — empty ServiceName returns ErrServiceNameRequired.
	_, err := Init(t.Context(), Config{})
	if !errors.Is(err, ErrServiceNameRequired) {
		t.Fatalf("first Init with empty ServiceName: got %v, want ErrServiceNameRequired", err)
	}

	// Second call: corrected config — must succeed, not return the stale error.
	shutdown, err := Init(t.Context(), Config{ServiceName: "recovered-svc", Exporter: ExporterNone})
	if err != nil {
		t.Fatalf("second Init with corrected Config: got %v, want nil (retry must succeed)", err)
	}
	if shutdown == nil {
		t.Fatal("corrected Init must return non-nil Shutdown")
		return
	}
	if err := shutdown(t.Context()); err != nil {
		t.Errorf("Shutdown after recovered Init: %v", err)
	}

	// Third call with same service name must be idempotent (success latched).
	_, err = Init(t.Context(), Config{ServiceName: "recovered-svc", Exporter: ExporterNone})
	if err != nil {
		t.Errorf("third Init (idempotent same-name): got %v, want nil", err)
	}
}

// TestInit_FailedUnknownExporterIsRetryable is a second regression backstop
// for the same bug, using ErrUnknownExporter as the failure mode (ensures the
// fix covers all doInit error paths, not just ErrServiceNameRequired).
func TestInit_FailedUnknownExporterIsRetryable(t *testing.T) {
	resetGlobals(t)

	// First call: unknown exporter returns ErrUnknownExporter.
	_, err := Init(t.Context(), Config{ServiceName: "svc", Exporter: "badexporter"})
	if !errors.Is(err, ErrUnknownExporter) {
		t.Fatalf("first Init with bad exporter: got %v, want ErrUnknownExporter", err)
	}

	// Second call: valid config — must succeed.
	shutdown, err := Init(t.Context(), Config{ServiceName: "svc", Exporter: ExporterNone})
	if err != nil {
		t.Fatalf("second Init after ErrUnknownExporter: got %v, want nil", err)
	}
	if shutdown == nil {
		t.Fatal("corrected Init after ErrUnknownExporter must return non-nil Shutdown")
		return
	}
}

// TestInit_ExporterNoneThenRealExporter_UpgradesProvider is the regression
// backstop: an Init with ExporterNone must NOT permanently
// latch the service into a noop provider. A later Init with the SAME service
// name but a real exporter (Stdout/OTLP) must UPGRADE the global tracer to the
// real provider instead of being swallowed by the idempotency branch and
// silently returning the noop Shutdown with nil error.
//
// Before the fix, Init(ExporterNone) latched initDone/initServiceName while
// the global tracer stayed noop; the same-name Init(ExporterStdout) then hit
// the idempotency branch, returned the noop Shutdown, and the exporter was
// never wired — every span stayed noop for the service lifetime with no error
// surfaced. The design property pinned here: "a noop (ExporterNone) init does
// not block a later same-name real-exporter init from wiring the provider".
//
// The wire state is asserted via the package-internal initWired flag (this is
// white-box, package-scoped test — the same seam resetGlobals already pokes)
// because it is order-independent under -shuffle: otel.SetTracerProvider is
// process-one-shot, so asserting the *global* Tracer became non-noop would be
// order-fragile (a sibling test may have wired it first). initWired is reset
// per-test by resetGlobals, so it isolates THIS call's upgrade.
func TestInit_ExporterNoneThenRealExporter_UpgradesProvider(t *testing.T) {
	resetGlobals(t)

	// First: ExporterNone succeeds, installs only the propagator, leaves the
	// global tracer noop — and must not mark the provider as wired.
	if _, err := Init(t.Context(), Config{ServiceName: "svc", Exporter: ExporterNone}); err != nil {
		t.Fatalf("first Init(ExporterNone): %v", err)
	}
	if initWired {
		t.Fatal("ExporterNone must not mark the global provider as wired")
	}

	// Second: same service name, real exporter — must wire the real provider,
	// not return the swallowed noop Shutdown.
	shutdown, err := Init(t.Context(), Config{ServiceName: "svc", Exporter: ExporterStdout})
	if err != nil {
		t.Fatalf("second Init(ExporterStdout) same name: %v", err)
	}
	if shutdown == nil {
		t.Fatal("upgrade Init must return a non-nil Shutdown")
		return
	}
	defer func() { _ = shutdown(t.Context()) }()
	if !initWired {
		t.Error("Init(ExporterNone) then same-name Init(ExporterStdout) must wire the real provider (issue #3270)")
	}

	// Behavioral cross-check (order-safe as a *valid* assertion — see the
	// resetGlobals doc): the global StartSpan path now produces a valid span.
	_, span := StartSpan(context.Background(), "after-upgrade")
	defer span.End()
	if !span.SpanContext().IsValid() {
		t.Error("expected a valid span context after the ExporterNone→Stdout upgrade")
	}
}

// TestInit_RealExporterThenExporterNone_NoDowngrade pins the other half of the
// contract: once a real exporter is wired, a later same-name Init
// with ExporterNone must NOT tear it down — it stays idempotent and returns
// the original (real) Shutdown. Only a noop→real transition upgrades; a
// real→noop transition never downgrades.
func TestInit_RealExporterThenExporterNone_NoDowngrade(t *testing.T) {
	resetGlobals(t)

	shutdown1, err := Init(t.Context(), Config{ServiceName: "svc", Exporter: ExporterStdout})
	if err != nil {
		t.Fatalf("first Init(ExporterStdout): %v", err)
	}
	defer func() { _ = shutdown1(t.Context()) }()
	if !initWired {
		t.Fatal("Init(ExporterStdout) must wire the real provider")
	}

	if _, err := Init(t.Context(), Config{ServiceName: "svc", Exporter: ExporterNone}); err != nil {
		t.Fatalf("second Init(ExporterNone) same name: %v", err)
	}
	if !initWired {
		t.Error("a later ExporterNone must not downgrade an already-wired real provider (issue #3270)")
	}
}

// TestInit_SameName_DifferentRealExporter_WarnsButKeepsOriginal is the
// regression test: a same-service-name Init call that
// arrives while a DIFFERENT real exporter is already wired must Warn —
// surfacing the mismatch, mirroring how a service-name mismatch already
// surfaces ErrAlreadyInitialized — rather than silently discarding the
// request with no error and no log. The originally wired exporter must
// stay active; a same-name call never replaces it (only ever upgrades a
// noop → real exporter, as noted above).
func TestInit_SameName_DifferentRealExporter_WarnsButKeepsOriginal(t *testing.T) {
	resetGlobals(t)

	shutdown, err := Init(t.Context(), Config{ServiceName: "svc", Exporter: ExporterStdout})
	if err != nil {
		t.Fatalf("first Init(ExporterStdout): %v", err)
	}
	defer func() { _ = shutdown(t.Context()) }()
	if initExporterKind != ExporterStdout {
		t.Fatalf("initExporterKind = %q, want %q after first wire", initExporterKind, ExporterStdout)
	}

	var buf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prevLogger)

	if _, err := Init(t.Context(), Config{ServiceName: "svc", Exporter: ExporterOTLP}); err != nil {
		t.Fatalf("second Init(ExporterOTLP) same name: %v", err)
	}

	// The originally wired exporter kind must be unchanged.
	if initExporterKind != ExporterStdout {
		t.Errorf("#4006: a mismatched-exporter same-name Init must not replace the wired exporter kind; got %q", initExporterKind)
	}

	logged := buf.String()
	if !strings.Contains(logged, "different exporter kind") {
		t.Errorf("#4006: expected a Warn log surfacing the ignored exporter mismatch; got: %s", logged)
	}
	if !strings.Contains(logged, string(ExporterStdout)) || !strings.Contains(logged, string(ExporterOTLP)) {
		t.Errorf("#4006: expected the Warn log to name both the wired (%s) and requested (%s) exporter kinds; got: %s", ExporterStdout, ExporterOTLP, logged)
	}
}

// TestInit_SameName_SameRealExporter_NoWarn pins the negative space: a
// same-name, same-exporter-kind repeat call is the ordinary idempotent
// path (a test fixture calling Init with identical Config, for instance)
// and must NOT log a Warn — only an actual mismatch does.
func TestInit_SameName_SameRealExporter_NoWarn(t *testing.T) {
	resetGlobals(t)

	shutdown, err := Init(t.Context(), Config{ServiceName: "svc", Exporter: ExporterStdout})
	if err != nil {
		t.Fatalf("first Init(ExporterStdout): %v", err)
	}
	defer func() { _ = shutdown(t.Context()) }()

	var buf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prevLogger)

	if _, err := Init(t.Context(), Config{ServiceName: "svc", Exporter: ExporterStdout}); err != nil {
		t.Fatalf("second Init(ExporterStdout) same name/kind: %v", err)
	}
	if buf.Len() != 0 {
		t.Errorf("#4006: same-name same-exporter-kind repeat must not Warn; got: %s", buf.String())
	}
}

// TestServiceResource_IncludesTelemetrySDKAttributes is the regression backstop
// for the missing SDK identity: the resource attached to every provider must carry the
// OTEL-spec telemetry.sdk.* identity attributes (name/language/version) in
// addition to service.name, so backends can identify the emitting SDK. Before
// the fix serviceResource built the resource from resource.NewWithAttributes
// with only service.name and never merged resource.Default(), so
// telemetry.sdk.* were absent from all spans.
func TestServiceResource_IncludesTelemetrySDKAttributes(t *testing.T) {
	res := serviceResource("resource-test-svc")

	got := map[attribute.Key]string{}
	for _, kv := range res.Attributes() {
		got[kv.Key] = kv.Value.AsString()
	}

	// Our service.name must win over Default()'s "unknown_service" placeholder.
	if got[semconv.ServiceNameKey] != "resource-test-svc" {
		t.Errorf("service.name: got %q, want %q", got[semconv.ServiceNameKey], "resource-test-svc")
	}
	// The three OTEL-spec SDK-identity attributes must all be present.
	for _, key := range []attribute.Key{
		semconv.TelemetrySDKNameKey,
		semconv.TelemetrySDKLanguageKey,
		semconv.TelemetrySDKVersionKey,
	} {
		if _, ok := got[key]; !ok {
			t.Errorf("resource missing required OTEL attribute %q (issue #3308)", key)
		}
	}
	// telemetry.sdk.name is a fixed spec value; telemetry.sdk.language is "go".
	if got[semconv.TelemetrySDKNameKey] != "opentelemetry" {
		t.Errorf("telemetry.sdk.name: got %q, want %q", got[semconv.TelemetrySDKNameKey], "opentelemetry")
	}
	if got[semconv.TelemetrySDKLanguageKey] != "go" {
		t.Errorf("telemetry.sdk.language: got %q, want %q", got[semconv.TelemetrySDKLanguageKey], "go")
	}
	if got[semconv.TelemetrySDKVersionKey] == "" {
		t.Error("telemetry.sdk.version must be non-empty (issue #3308)")
	}
}

// TestPropagationRoundtrip asserts the W3C Trace Context propagator
// is wired post-Init: Inject of an active span context into a
// carrier produces a traceparent header; Extract reads it back and
// the resulting context has the same trace ID.
//
// This is the spinal cord that lets cross-service hops produce a
// coherent trace tree — without it, server-side spans on the
// downstream service would be roots instead of children.
func TestPropagationRoundtrip(t *testing.T) {
	resetGlobals(t)

	shutdown, err := Init(t.Context(), Config{ServiceName: "test", Exporter: ExporterStdout})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() { _ = shutdown(t.Context()) }()

	// Start a span; capture its span context for later comparison.
	ctx, span := StartSpan(context.Background(), "outbound")
	defer span.End()
	wantTraceID := span.SpanContext().TraceID()

	// Inject into an http.Header carrier (the canonical use-case
	// for HTTP middleware integration in subsequent PRs).
	headers := http.Header{}
	Inject(ctx, propagation.HeaderCarrier(headers))

	if headers.Get("traceparent") == "" {
		t.Fatalf("Inject did not set traceparent header: %+v", headers)
	}

	// Extract on a fresh context — simulates the receiving service.
	extracted := Extract(context.Background(), propagation.HeaderCarrier(headers))
	gotTraceID := trace.SpanContextFromContext(extracted).TraceID()

	if gotTraceID != wantTraceID {
		t.Errorf("propagation roundtrip: got TraceID %s, want %s", gotTraceID, wantTraceID)
	}
}

// TestExtract_NoTraceparentReturnsCtxUnchanged asserts the empty-carrier
// path: Extract with no traceparent leaves the resulting context's
// span context invalid (no upstream trace to participate in).
func TestExtract_NoTraceparentReturnsCtxUnchanged(t *testing.T) {
	resetGlobals(t)

	headers := http.Header{}
	ctx := Extract(context.Background(), propagation.HeaderCarrier(headers))
	if trace.SpanContextFromContext(ctx).IsValid() {
		t.Errorf("Extract with empty carrier should yield invalid SpanContext")
	}
}

// TestTracer_DefaultInstrumentationName pins the empty-string default:
// passing "" to Tracer() routes to the "hexago" instrumentation
// library so log lines / trace UI rows have a stable group key.
func TestTracer_DefaultInstrumentationName(t *testing.T) {
	resetGlobals(t)
	tr := Tracer("")
	if tr == nil {
		t.Fatal("Tracer(\"\") returned nil")
		return
	}
	// Smoke: starting a span should not panic regardless of
	// instrumentation name.
	_, span := tr.Start(context.Background(), "smoke")
	span.End()
}

// resetGlobals tears down the package-level mutex-guarded init state so
// each test runs against a fresh package init. Without this, a successful
// Init in one test would latch initDone=true and later TestInit_* assertions
// would observe the wrong shutdown.
//
// IMPORTANT: this resets the package-level mutex/vars but NOT otel's
// process-global tracer provider — otel.SetTracerProvider is
// process-ONE-SHOT (first caller wins; the t.Cleanup restore below is
// silently ignored by otel once any test has wired a real provider).
// Tests therefore MUST NOT assert that the global Tracer() is noop /
// has an invalid SpanContext — that is order-fragile under -shuffle.
// Assert order-independent contracts via NewProvider instead (see
// TestTracerNoopBeforeInit).
func resetGlobals(t *testing.T) {
	t.Helper()
	prevTP := otel.GetTracerProvider()
	prevProp := otel.GetTextMapPropagator()
	initMu = sync.Mutex{}
	initDone = false
	initShutdown = nil
	initServiceName = ""
	initWired = false
	initExporterKind = ""
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetTextMapPropagator(prevProp)
	})
}

// TestNewProvider_ServiceNameRequired pins the up-front validation for
// NewProvider: empty ServiceName returns ErrServiceNameRequired, matching
// the Init contract so callers have consistent error handling.
func TestNewProvider_ServiceNameRequired(t *testing.T) {
	_, _, err := NewProvider(t.Context(), Config{})
	if !errors.Is(err, ErrServiceNameRequired) {
		t.Errorf("NewProvider empty ServiceName: got %v, want ErrServiceNameRequired", err)
	}
}

// TestNewProvider_NonNilTracerAndShutdown asserts that a successful
// NewProvider call returns non-nil Tracer and Shutdown and that the
// Tracer's spans have valid SpanContexts (real SDK provider, not noop).
func TestNewProvider_NonNilTracerAndShutdown(t *testing.T) {
	tr, shutdown, err := NewProvider(t.Context(), Config{ServiceName: "svc-a", Exporter: ExporterStdout})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	defer func() { _ = shutdown(t.Context()) }()
	if tr == nil {
		t.Fatal("NewProvider returned nil Tracer")
		return
	}
	if shutdown == nil {
		t.Fatal("NewProvider returned nil Shutdown")
		return
	}
	_, span := tr.Start(t.Context(), "test-span")
	defer span.End()
	if !span.SpanContext().IsValid() {
		t.Error("NewProvider Tracer should produce valid spans (real SDK provider)")
	}
}

// TestNewProvider_TwoServicesIndependent is the regression backstop for
// two services with different names get isolated providers from
// NewProvider without ErrAlreadyInitialized and without corrupting each
// other's spans. This is the correct tool for same-process multi-service
// test harnesses (3-hop tracing scenarios etc.).
func TestNewProvider_TwoServicesIndependent(t *testing.T) {
	trA, shutdownA, err := NewProvider(t.Context(), Config{ServiceName: "service-a", Exporter: ExporterStdout})
	if err != nil {
		t.Fatalf("NewProvider service-a: %v", err)
	}
	defer func() { _ = shutdownA(t.Context()) }()

	trB, shutdownB, err := NewProvider(t.Context(), Config{ServiceName: "service-b", Exporter: ExporterStdout})
	if err != nil {
		t.Fatalf("NewProvider service-b: %v", err)
	}
	defer func() { _ = shutdownB(t.Context()) }()

	_, spanA := trA.Start(t.Context(), "span-a")
	defer spanA.End()
	_, spanB := trB.Start(t.Context(), "span-b")
	defer spanB.End()

	if !spanA.SpanContext().IsValid() {
		t.Error("service-a span should be valid")
	}
	if !spanB.SpanContext().IsValid() {
		t.Error("service-b span should be valid")
	}
	// The two providers are independent: their trace IDs are distinct root
	// spans (started from Background, no parent on either side).
	if spanA.SpanContext().TraceID() == spanB.SpanContext().TraceID() {
		t.Error("independent providers should not produce the same TraceID for unrelated root spans")
	}
}

// TestNewProvider_ExporterNone_ReturnsNoopTracer asserts that ExporterNone
// produces a noop tracer (spans are invalid) and the Shutdown is a safe
// no-op — matching the zero-overhead contract.
func TestNewProvider_ExporterNone_ReturnsNoopTracer(t *testing.T) {
	tr, shutdown, err := NewProvider(t.Context(), Config{ServiceName: "svc", Exporter: ExporterNone})
	if err != nil {
		t.Fatalf("NewProvider ExporterNone: %v", err)
	}
	if shutdown == nil {
		t.Fatal("Shutdown must be non-nil even for ExporterNone")
		return
	}
	if err := shutdown(t.Context()); err != nil {
		t.Errorf("noop Shutdown: %v", err)
	}
	_, span := tr.Start(t.Context(), "s")
	defer span.End()
	if span.SpanContext().IsValid() {
		t.Error("ExporterNone should produce noop tracer with invalid SpanContext")
	}
}

// TestNewProvider_UnknownExporter asserts that an unknown ExporterKind
// returns ErrUnknownExporter — same validation as Init.
func TestNewProvider_UnknownExporter(t *testing.T) {
	_, _, err := NewProvider(t.Context(), Config{ServiceName: "svc", Exporter: "unknown"})
	if !errors.Is(err, ErrUnknownExporter) {
		t.Errorf("NewProvider unknown exporter: got %v, want ErrUnknownExporter", err)
	}
}

// TestNewProvider_DoesNotAffectGlobalTracer asserts the key isolation
// guarantee: NewProvider does not install its provider as the global OTEL
// tracer, so existing callers of tracing.StartSpan / tracing.Tracer see
// the same provider they had before NewProvider ran.
func TestNewProvider_DoesNotAffectGlobalTracer(t *testing.T) {
	resetGlobals(t)

	// Capture the global provider before NewProvider.
	globalBefore := otel.GetTracerProvider()

	_, shutdown, err := NewProvider(t.Context(), Config{ServiceName: "isolated-svc", Exporter: ExporterStdout})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	defer func() { _ = shutdown(t.Context()) }()

	globalAfter := otel.GetTracerProvider()
	if globalBefore != globalAfter {
		t.Error("NewProvider must not replace the global OTEL TracerProvider")
	}
}
