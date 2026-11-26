// Package tracing provides distributed tracing primitives for Hexago
// projects: a configurable global tracer (no-op by default), W3C Trace
// Context propagation, and convenience helpers for starting spans.
//
// # Design
//
// Hexago's microservices-framework reframe makes distributed tracing
// table stakes. This package wraps the OpenTelemetry Go SDK with three
// Hexago-specific affordances:
//
//  1. **No-op default.** Projects that don't opt in pay zero runtime
//     overhead — the global tracer is OTEL's noop tracer until
//     [Init] is called. A new project gets a tracing-shaped API
//     surface even when no exporter is wired, so adding tracing
//     later is a config-only change.
//
//  2. **Env-driven exporter selection.** The standard
//     HEXAGO_TRACE_EXPORTER env var (read via [FromEnv]) selects
//     between `none`, `stdout`, and `otlp`. Operators wire whichever
//     fits the environment; OTLP defers endpoint configuration to
//     OTEL's own conventions (OTEL_EXPORTER_OTLP_ENDPOINT etc.).
//
//  3. **W3C Trace Context propagator preset.** [Init] installs the
//     W3C TraceContext propagator (and the Baggage propagator) as
//     the global propagator, so [Inject] / [Extract] work
//     interoperably with any OTEL-compatible peer service.
//
// # Wired integration points
//
// This package is the foundation. It is wired into:
//
//   - `middleware` — [Handler] wraps inbound HTTP requests in a
//     server span; [Transport] wraps outbound *http.Client calls in a
//     client span. [SlogLogger] appends trace_id/span_id to every access
//     log line when the request context carries a valid OTEL span.
//   - `grpcserver` — [GRPCServerHandler] / [GRPCClientHandler]
//     are wired as stats handlers on the server and generated gRPC-client
//     adapters so every inbound and outbound gRPC call appears in the
//     trace tree.
//   - `eventbus` — [Inject] / [Extract] propagate the W3C
//     traceparent header through NATS message envelopes; in-process
//     LocalBus calls carry the span context through the goroutine boundary.
package tracing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.41.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// ExporterKind enumerates the span exporters [Init] can wire. The
// allowed values mirror [HEXAGO_TRACE_EXPORTER]'s accepted values.
type ExporterKind string

const (
	// ExporterNone disables span export entirely. The tracer is
	// OTEL's noop tracer; calls to StartSpan / Inject / Extract are
	// safe but produce no observable output. Default for unconfigured
	// projects (zero runtime overhead).
	ExporterNone ExporterKind = "none"

	// ExporterStdout writes spans as JSON to os.Stdout via the
	// stdouttrace exporter. Suitable for local development and
	// tests; not for production (no batching, no backpressure).
	ExporterStdout ExporterKind = "stdout"

	// ExporterOTLP exports spans over OTLP/HTTP. Endpoint and
	// auth are taken from the standard OTEL_EXPORTER_OTLP_*
	// env vars (see https://opentelemetry.io/docs/specs/otel/protocol/exporter/).
	ExporterOTLP ExporterKind = "otlp"
)

// HEXAGO_TRACE_EXPORTER is the env var [FromEnv] reads. Operators
// set it to one of the [ExporterKind] string values to opt the
// service into a particular exporter.
const HEXAGO_TRACE_EXPORTER = "HEXAGO_TRACE_EXPORTER"

// Config bundles the parameters [Init] uses to wire the tracer
// provider. Zero-value Config is invalid (Init will return an error
// when ServiceName is empty); callers should populate at minimum
// ServiceName from cmd/app/main.go's main-binary identity.
type Config struct {
	// ServiceName is the OTEL `service.name` resource attribute —
	// shows up in trace UIs as the service that produced the span.
	// Per-binary distinct in microservices topology (e.g.
	// "blog-svc", "auth-svc"); shared in monolith topology.
	ServiceName string

	// Exporter selects the span exporter. ExporterNone is a valid
	// configuration (and the recommended default for projects that
	// haven't yet wired a backend).
	Exporter ExporterKind
}

// Shutdown flushes any buffered spans and tears down the tracer
// provider. Safe to call multiple times — the second call no-ops.
// Callers typically defer Shutdown(ctx) at the boot site of cmd/app/main.go.
type Shutdown func(ctx context.Context) error

// Errors returned by [Init].
var (
	// ErrServiceNameRequired is returned when Init is called with
	// an empty Config.ServiceName. Tracer providers without a
	// service name produce spans that are unidentifiable in the
	// trace UI; making it required up-front catches the misconfig
	// at boot rather than at first-debug-session.
	ErrServiceNameRequired = errors.New("tracing: Config.ServiceName is required")

	// ErrUnknownExporter is returned for an ExporterKind value
	// that doesn't match any of the constants in this package.
	// This is the error path FromEnv-then-Init takes when the
	// HEXAGO_TRACE_EXPORTER env var has a typo.
	ErrUnknownExporter = errors.New("tracing: unknown exporter kind")

	// ErrAlreadyInitialized is returned by [Init] when it is called a
	// second time with a DIFFERENT service name than the first call.
	// The first Init won (sync.Once semantics): the global tracer is
	// already bound to the first service name and the new name would be
	// silently dropped. Returning an error here surfaces the mismatch at
	// boot rather than producing spans with the wrong service.name in
	// production.
	//
	// Same-service-name repeated calls continue to return the original
	// Shutdown (idempotent). Callers that need an isolated provider per
	// service (multi-service test harnesses, 3-hop integration tests)
	// should call [NewProvider] instead of [Init].
	ErrAlreadyInitialized = errors.New("tracing: already initialized with a different service name")
)

var (
	// initMu serializes Init attempts. Unlike sync.Once, a mutex
	// lets a failed first Init be retried with a corrected Config —
	// only a SUCCESSFUL Init latches initDone, preventing
	// otel.SetTracerProvider from being called more than once.
	initMu sync.Mutex

	// initDone is set true only after a successful doInit. Once true,
	// subsequent Init calls skip doInit and return initShutdown
	// (idempotent) or ErrAlreadyInitialized (different service name).
	initDone bool

	// initShutdown captures the Shutdown produced by the first
	// successful Init for return on subsequent calls.
	initShutdown Shutdown

	// initServiceName is the service name supplied to the first
	// successful Init call. Used to detect second calls with a
	// different service name so they return ErrAlreadyInitialized
	// rather than silently dropping the new name.
	initServiceName string

	// initWired records whether the latched Init actually installed a real
	// global provider via otel.SetTracerProvider (Stdout/OTLP) or only
	// installed the propagator and left the global tracer noop (ExporterNone).
	// A same-service-name Init that arrives while initWired is false and asks
	// for a real exporter UPGRADES the noop to the real provider instead of
	// being swallowed by the idempotency branch (issue #3270).
	initWired bool

	// initExporterKind records the [ExporterKind] that was actually wired
	// the moment initWired transitioned to true. A later same-service-name
	// Init call requesting a DIFFERENT real exporter kind (e.g. the first
	// call wired ExporterStdout, a later call asks for ExporterOTLP) hits
	// the initWired idempotency branch and its Exporter is silently
	// ignored — no error, no log — even though an analogous
	// service-name mismatch is surfaced as [ErrAlreadyInitialized]. Init
	// compares the incoming cfg.Exporter against this field to Warn on
	// that mismatch instead (issue #4006).
	initExporterKind ExporterKind
)

// Init configures the global tracer + propagator and returns a
// [Shutdown] func. Behavior on subsequent calls depends on the service
// name:
//
//   - Same service name: returns the original Shutdown + nil error
//     (idempotent). This is the safe path for projects where both
//     main.go and a test fixture call Init with the same service name.
//     One exception UPGRADES rather than no-ops: if the prior Init used
//     [ExporterNone] (which installs only the propagator and leaves the
//     global tracer noop), a later same-name Init requesting a real
//     exporter ([ExporterStdout] / [ExporterOTLP]) wires the real provider
//     now instead of silently returning the noop Shutdown (issue #3270).
//     A prior real exporter is never downgraded by a later ExporterNone,
//     and never replaced by a later call requesting a DIFFERENT real
//     exporter kind either — but the latter case now logs a
//     [log/slog.Default] Warn naming both the wired and the ignored
//     requested exporter kind, instead of silently discarding the
//     mismatch (issue #4006).
//   - Different service name: returns a no-op Shutdown + [ErrAlreadyInitialized].
//     The global tracer is already bound to the first service name; a
//     second Init with a different name would silently produce spans
//     with the wrong service.name, so the mismatch surfaces as an
//     error at boot rather than in the trace UI.
//
// On error (service name empty, unknown exporter, or
// ErrAlreadyInitialized), the global state is left as-is (noop
// tracer); callers can choose to fail-fast or proceed with no-op
// tracing. The returned Shutdown is always non-nil and safe to call.
//
// A failed first Init (e.g. empty service name, bad exporter) does
// NOT permanently latch the error — a second call with a corrected
// [Config] will retry and succeed. Only a successful Init is
// idempotent; once tracing is wired the global provider is not
// replaced on further calls.
//
// # Multi-service test harnesses
//
// Same-process test binaries that initialise tracing for service A
// then service B (e.g. a 3-hop integration test) must use
// [NewProvider] instead of Init. NewProvider creates an isolated
// *sdktrace.TracerProvider without touching global state — each
// service gets its own provider, tracer, and Shutdown closure.
func Init(ctx context.Context, cfg Config) (Shutdown, error) {
	noopShutdown := func(context.Context) error { return nil }

	initMu.Lock()
	defer initMu.Unlock()

	if initDone {
		// A prior successful Init already latched. A different service name
		// surfaces the mismatch rather than silently corrupting in-flight
		// spans on the first service.
		if cfg.ServiceName != initServiceName {
			return noopShutdown, ErrAlreadyInitialized
		}
		// Same service name. If a real provider was already wired the call is
		// idempotent — return the original Shutdown (and never downgrade a
		// real provider to noop on a later ExporterNone call).
		if initWired {
			// The wired exporter is never replaced by a same-name call — but
			// unlike the service-name mismatch above, a request for a
			// DIFFERENT real exporter kind (e.g. wired Stdout, this call asks
			// for OTLP) was previously silently ignored: no error, no log,
			// indistinguishable from the benign idempotent-retry case. Warn
			// so the mismatch is at least surfaced at boot (issue #4006). A
			// same-kind repeat, or a request for ExporterNone (the documented
			// "never downgrade" case), stays silent — those are the
			// legitimately idempotent shapes.
			if cfg.Exporter != "" && cfg.Exporter != ExporterNone && cfg.Exporter != initExporterKind {
				slog.Default().Warn(
					"tracing: Init called again for an already-wired service with a different exporter kind; the new Exporter is ignored and the originally wired exporter stays active",
					"service_name", cfg.ServiceName,
					"wired_exporter", initExporterKind,
					"requested_exporter", cfg.Exporter,
				)
			}
			return initShutdown, nil
		}
		// The latched Init used ExporterNone (noop, propagator only). Re-run
		// doInit for the new config: if it asks for a real exporter this
		// UPGRADES the global tracer to the real provider instead of silently
		// returning the noop Shutdown (issue #3270). An ExporterNone re-run
		// stays noop (harmlessly re-installs the propagator); an unknown
		// exporter surfaces ErrUnknownExporter without disturbing the latched
		// noop state.
		shutdown, wired, err := doInit(ctx, cfg)
		if err != nil {
			return noopShutdown, err
		}
		initShutdown = shutdown
		initWired = wired
		if wired {
			initExporterKind = cfg.Exporter
		}
		return initShutdown, nil
	}

	// Not yet successfully initialised — attempt (or retry after a
	// previous failure). Only a successful doInit latches initDone,
	// so a caller that fixes a config error can succeed on retry.
	shutdown, wired, err := doInit(ctx, cfg)
	if err != nil {
		// Failed: leave initDone=false so a corrected retry can succeed.
		// Always return a non-nil Shutdown for caller convenience —
		// `defer shutdown(ctx)` at the call site stays valid on error.
		return noopShutdown, err
	}

	// Success: latch state so subsequent calls are idempotent and the
	// OTEL global provider is not overwritten on further Init calls.
	// initWired records whether a real provider was installed so a later
	// same-name Init can upgrade a noop (ExporterNone) to a real exporter.
	initDone = true
	initShutdown = shutdown
	initServiceName = cfg.ServiceName
	initWired = wired
	if wired {
		initExporterKind = cfg.Exporter
	}
	return initShutdown, nil
}

// doInit installs the propagator and (for a real exporter) wires the global
// tracer provider. The returned bool reports whether a real global provider
// was installed via otel.SetTracerProvider: true for Stdout/OTLP, false for
// ExporterNone (which leaves the global tracer noop). [Init] uses that flag to
// decide whether a later same-name Init may upgrade a noop to a real exporter
// (issue #3270).
func doInit(ctx context.Context, cfg Config) (Shutdown, bool, error) {
	if cfg.ServiceName == "" {
		return nil, false, ErrServiceNameRequired
	}

	// Install the W3C Trace Context + Baggage propagators
	// regardless of exporter choice — propagation is independent
	// of export, and projects using ExporterNone still want to
	// participate in inbound trace context (e.g. log a request_id
	// derived from traceparent).
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	switch cfg.Exporter {
	case ExporterNone, "":
		// Leave the global tracer as the noop default; just install
		// the propagator (already done above). Shutdown is a no-op and
		// no real provider was wired (wired=false).
		return func(context.Context) error { return nil }, false, nil

	case ExporterStdout:
		exp, err := stdouttrace.New(stdouttrace.WithPrettyPrint())
		if err != nil {
			return nil, false, fmt.Errorf("tracing: stdout exporter: %w", err)
		}
		return wireProvider(cfg.ServiceName, exp), true, nil

	case ExporterOTLP:
		exp, err := otlptracehttp.New(ctx)
		if err != nil {
			return nil, false, fmt.Errorf("tracing: otlp exporter: %w", err)
		}
		return wireProvider(cfg.ServiceName, exp), true, nil
	}
	return nil, false, fmt.Errorf("%w: %q (valid: %s, %s, %s)",
		ErrUnknownExporter, cfg.Exporter, ExporterNone, ExporterStdout, ExporterOTLP)
}

// NewProvider creates an isolated *sdktrace.TracerProvider from cfg and
// returns a Tracer and Shutdown for that provider WITHOUT touching the
// global OTEL tracer provider set by [Init]. It is the correct choice for
// same-process multi-service scenarios such as 3-hop integration tests,
// where each service needs its own provider with its own service.name
// resource attribute.
//
// Contrast with [Init], which installs the provider as the process-global
// default via otel.SetTracerProvider — a second [Init] call with a
// different service name returns [ErrAlreadyInitialized] because
// overwriting the global would silently corrupt in-flight spans on the
// first service.
//
// The returned Shutdown flushes + closes only the provider returned by
// this call. It does not affect the global tracer installed by [Init].
//
// [ExporterNone] is accepted: the returned Tracer is a noop tracer (safe
// to call with zero overhead). [ExporterOTLP] reads the standard
// OTEL_EXPORTER_OTLP_* env vars for endpoint configuration.
func NewProvider(ctx context.Context, cfg Config) (trace.Tracer, Shutdown, error) {
	noopShutdown := func(context.Context) error { return nil }
	if cfg.ServiceName == "" {
		return nil, noopShutdown, ErrServiceNameRequired
	}
	switch cfg.Exporter {
	case ExporterNone, "":
		// No exporter: return a noop tracer so callers can still call
		// StartSpan without branching. Shutdown is trivially a no-op.
		return noop.NewTracerProvider().Tracer("hexago"), noopShutdown, nil

	case ExporterStdout:
		exp, err := stdouttrace.New(stdouttrace.WithPrettyPrint())
		if err != nil {
			return nil, noopShutdown, fmt.Errorf("tracing: stdout exporter: %w", err)
		}
		tp, shutdown := buildProvider(cfg.ServiceName, exp)
		return tp.Tracer("hexago"), shutdown, nil

	case ExporterOTLP:
		exp, err := otlptracehttp.New(ctx)
		if err != nil {
			return nil, noopShutdown, fmt.Errorf("tracing: otlp exporter: %w", err)
		}
		tp, shutdown := buildProvider(cfg.ServiceName, exp)
		return tp.Tracer("hexago"), shutdown, nil
	}
	return nil, noopShutdown, fmt.Errorf("%w: %q (valid: %s, %s, %s)",
		ErrUnknownExporter, cfg.Exporter, ExporterNone, ExporterStdout, ExporterOTLP)
}

// buildProvider creates a sdktrace.TracerProvider with the given exporter
// and returns both the provider and its Shutdown closure. Unlike
// wireProvider it does NOT call otel.SetTracerProvider — the caller
// decides whether to set the global or keep the provider isolated.
func buildProvider(serviceName string, exp sdktrace.SpanExporter) (*sdktrace.TracerProvider, Shutdown) {
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp),
		sdktrace.WithResource(serviceResource(serviceName)),
	)
	return tp, tp.Shutdown
}

// wireProvider installs a sdktrace.TracerProvider with the supplied
// exporter (wrapped in a BatchSpanProcessor for production-grade
// throughput) and returns its Shutdown closure.
func wireProvider(serviceName string, exp sdktrace.SpanExporter) Shutdown {
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp),
		sdktrace.WithResource(serviceResource(serviceName)),
	)
	otel.SetTracerProvider(tp)
	return tp.Shutdown
}

// serviceResource builds a resource.Resource carrying the OTEL
// `service.name` attribute merged with the SDK's default resource.
// Used by wireProvider and buildProvider; keeps the
// resource-construction shape in one place so future additions
// (deployment env, host name, etc.) have a single edit site.
//
// resource.Default() supplies the telemetry.sdk.* identity
// attributes (telemetry.sdk.name=opentelemetry, telemetry.sdk.language=go,
// telemetry.sdk.version=<sdk-version>) via the SDK's telemetrySDK detector,
// plus any OTEL_RESOURCE_ATTRIBUTES from the environment. The OTEL
// specification requires those SDK-identity attributes so backends can
// identify the emitting SDK, run language-specific analysis, and route to
// SDK-aware plugins. Building the resource with resource.NewWithAttributes
// alone (service.name only) omitted them from every emitted span
// (issue #3308); merging Default() restores them.
//
// Our service.name is the `b` argument to resource.Merge, so it wins
// (last-value-wins) over Default()'s "unknown_service" placeholder. The
// package's semconv import is pinned to the SDK's own version so the two
// resources share a schema URL and Merge does not report a conflict.
func serviceResource(serviceName string) *resource.Resource {
	base := resource.NewWithAttributes(
		semconv.SchemaURL,
		semconv.ServiceName(serviceName),
	)
	// resource.Merge only returns a non-nil error on a schema-URL conflict,
	// and even then returns a fully-merged (schemaless) resource whose
	// attributes — telemetry.sdk.* AND our service.name — are all present.
	// Because semconv is pinned to the SDK's schema version the URLs match and
	// no conflict arises here; the merged resource is always safe to use, so
	// the (impossible-in-practice) error is deliberately ignored.
	merged, _ := resource.Merge(resource.Default(), base)
	return merged
}

// Tracer returns the configured global tracer. Before [Init] is
// called this is OTEL's noop tracer — calls to Start are safe and
// produce a non-nil span that satisfies the [trace.Span] interface
// without exporting anything.
//
// instrumentationName is the conventional OTEL "instrumentation
// library" identifier — typically the importing package's import
// path. Pass an empty string to use Hexago's default ("hexago").
//
// otel.GetTracerProvider always returns a non-nil delegating provider
// (the OTEL SDK stores a non-nil default); the nil guard that was
// here prior to this change was unreachable dead code.
func Tracer(instrumentationName string) trace.Tracer {
	if instrumentationName == "" {
		instrumentationName = "hexago"
	}
	return otel.GetTracerProvider().Tracer(instrumentationName)
}

// StartSpan is a convenience wrapper that starts a span on the
// global tracer using "hexago" as the instrumentation library. For
// long-lived instrumentation libraries (custom HTTP middleware,
// gRPC interceptors), prefer [Tracer] with a stable identifier.
//
// The returned context carries the new span; callers MUST defer
// span.End() to release the span back to the pool.
func StartSpan(ctx context.Context, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	return Tracer("hexago").Start(ctx, name, opts...)
}

// Inject writes the span context attached to ctx into the carrier
// using the global text-map propagator (W3C Trace Context +
// Baggage by default after [Init]). HTTP middleware uses this on
// outbound requests; eventbus envelope carries it across pub/sub.
//
// Carrier is any type implementing [propagation.TextMapCarrier];
// [propagation.HeaderCarrier] adapts http.Header to the interface.
func Inject(ctx context.Context, carrier propagation.TextMapCarrier) {
	otel.GetTextMapPropagator().Inject(ctx, carrier)
}

// Extract reads span context from the carrier into a new context.
// HTTP middleware uses this on inbound requests so server-side
// spans become children of the upstream caller's span.
//
// When the carrier holds no traceparent, Extract returns the
// passed-in context unchanged.
func Extract(ctx context.Context, carrier propagation.TextMapCarrier) context.Context {
	return otel.GetTextMapPropagator().Extract(ctx, carrier)
}

// FromEnv returns the [ExporterKind] selected by the
// [HEXAGO_TRACE_EXPORTER] env var. Unset / empty returns
// [ExporterNone]; case-insensitive match against ExporterStdout /
// ExporterOTLP. Unknown values return [ExporterNone] —
// callers that need stricter validation should call [Init] with
// an explicit Config.Exporter and inspect the returned error.
func FromEnv() ExporterKind {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(HEXAGO_TRACE_EXPORTER))) {
	case "stdout":
		return ExporterStdout
	case "otlp":
		return ExporterOTLP
	}
	return ExporterNone
}
