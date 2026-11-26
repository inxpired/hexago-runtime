package tracing

import (
	"net/http"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// Handler wraps h with OpenTelemetry HTTP server-side instrumentation:
//
//   - Extracts incoming W3C Trace Context (traceparent + tracestate)
//     from request headers via the global propagator installed by
//     [Init].
//   - Starts a server-side span around the request whose name is
//     opName (or "HTTP" when opName is empty).
//   - Records method, scheme, and status code as span attributes
//     (handled by otelhttp internally).
//   - Ends the span when the wrapped handler returns, including the
//     panic path — otelhttp's defer-driven span.End fires regardless
//     of how the handler unwinds.
//
// Behavior is meaningful only after [Init]; before Init the global
// tracer is OTEL's noop tracer and spans are no-ops (small per-request
// wrapping overhead remains, but no spans export). Projects that don't
// want even the wrapping overhead before Init runs should add Handler
// conditionally on a config flag.
//
// In a typical Hexago project Handler is composed as the outermost
// layer of [middleware.Default] so the server-side span captures the
// full request lifetime (including RequestID generation + access
// logging + Recover's panic conversion).
func Handler(h http.Handler, opName string) http.Handler {
	if opName == "" {
		opName = "HTTP"
	}
	return otelhttp.NewHandler(h, opName)
}

// Transport wraps base with OpenTelemetry HTTP client-side
// instrumentation: starts a client-side span around each request,
// injects the active trace context into request headers (via the
// global propagator installed by [Init]), records the response
// status code on the span, ends the span when the response body
// is closed.
//
// Pass into [http.Client.Transport] at composition time:
//
//	client := &http.Client{
//	    Transport: tracing.Transport(http.DefaultTransport),
//	    Timeout:   5 * time.Second,
//	}
//
// Same noop-when-uninit semantics as [Handler] — meaningful spans
// only after [Init]; small wrapping overhead remains otherwise.
func Transport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return otelhttp.NewTransport(base)
}
