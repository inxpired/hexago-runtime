package middleware

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"time"
)

// maxDeadlineRelative is the upper bound on the deadline window accepted from
// the X-Deadline-Ms header. A caller whose system clock is wrong or who crafts
// a maliciously large value (e.g. math.MaxInt64) could otherwise pin a
// goroutine effectively forever. The server's ReadTimeout/WriteTimeout are NOT
// a defence here: server leaves both at zero (unbounded) on purpose,
// and only ReadHeaderTimeout/IdleTimeout are set. This cap is the guard,
// symmetric with the NATS extractDeadline cap; slow request
// bodies are bounded separately by [BodyReadDeadline] (#5307).
//
// 24 hours is consistent with the longest-lived background-job patterns in the
// codebase and well above the 5-minute inter-service token TTL — generous
// enough for legitimate long-running requests while bounding hostile values.
// Adjust via a route-specific middleware wrapper if a specific endpoint
// genuinely needs a longer horizon.
const maxDeadlineRelative = 24 * time.Hour

// DeadlineFromHeader returns an HTTP middleware that reads an absolute
// deadline from the named request header and wraps the request context
// with [context.WithDeadline]. The middleware is an opt-in HTTP
// analogue of the NATS deadline-propagation ([github.com/inxpired/hexago-runtime/eventbus.DeadlineHeader]):
// REST→gRPC service chains can forward the originating request's
// deadline budget so downstream gRPC calls time out at the right moment
// instead of waiting for their own hard-coded timeouts.
//
// # Header format
//
// The header value MUST be the deadline as milliseconds since the Unix
// epoch (int64, decimal string). For example, a deadline of 500ms from
// now is:
//
//	X-Deadline-Ms: <time.Now().Add(500*time.Millisecond).UnixMilli()>
//
// This is an absolute wall-clock value (not a relative duration) for
// the same reasons as [github.com/inxpired/hexago-runtime/eventbus.DeadlineHeader]: absolute values
// survive header forwarding through reverse proxies without needing to
// record "when was this stamped" alongside the value.
//
// # Behavior
//
//   - Header absent → fallback deadline applied when fallback > 0;
//     otherwise the request context is passed through unchanged.
//   - Header present and parseable → context.WithDeadline applied.
//     If the parsed deadline is already in the past, the returned
//     context is immediately cancelled (correct fail-fast for stale
//     requests that arrive after the originating budget has expired).
//     If the parsed deadline exceeds now+24h ([maxDeadlineRelative]),
//     it is clamped to now+24h (defence-in-depth against hostile or
//     clock-skewed callers; symmetric with NATS extractDeadline).
//     A warning is emitted via [slog.Default] when clamping occurs.
//   - Header present but unparseable → treated as absent (fallback
//     applied when > 0; request not rejected). Non-conforming clients
//     should not block legitimate requests.
//   - The middleware never rejects requests itself; deadline-exceeded
//     is an in-handler concern surfaced by context cancellation.
//
// # Parameters
//
//   - headerName: the HTTP header to read, e.g. "X-Deadline-Ms".
//     Use a named constant in your project rather than an inline string.
//   - fallback: when > 0 and the header is absent (or unparseable),
//     the context is wrapped with context.WithTimeout(r.Context(),
//     fallback). Pass 0 to disable the fallback — the middleware
//     becomes a no-op on requests without the header.
//
// # Wire-up
//
// Compose into [Default] or a route-specific chain:
//
//	const DeadlineHeader = "X-Deadline-Ms"
//
//	mux.Handle("/orders/", middleware.Chain(
//	    middleware.Default(logger),
//	    middleware.DeadlineFromHeader(DeadlineHeader, 5*time.Second),
//	)(ordersHandler))
//
// Or add it to the generated Default chain in cmd/app/main.go between
// the @hexago:wire:middleware markers.
func DeadlineFromHeader(headerName string, fallback time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			var cancel context.CancelFunc

			if raw := r.Header.Get(headerName); raw != "" {
				if ms, err := strconv.ParseInt(raw, 10, 64); err == nil {
					dl := time.UnixMilli(ms)
					// #2793: cap far-future deadlines symmetrically with
					// NATS extractDeadline. A hostile or clock-skewed caller
					// sending a huge X-Deadline-Ms value (e.g. math.MaxInt64)
					// would otherwise create an effectively-never deadline,
					// bypassing the intent of deadline propagation.
					if ceiling := time.Now().Add(maxDeadlineRelative); dl.After(ceiling) {
						slog.Default().Warn("middleware: X-Deadline-Ms exceeds maximum relative window — clamping",
							"header", headerName,
							"claimed_ms", ms,
							"capped_to", ceiling,
						)
						dl = ceiling
					}
					ctx, cancel = context.WithDeadline(ctx, dl)
					defer cancel()
				} else if fallback > 0 {
					// Header present but unparseable — fall back to the
					// configured duration budget.
					ctx, cancel = context.WithTimeout(ctx, fallback)
					defer cancel()
				}
			} else if fallback > 0 {
				// Header absent — apply the fallback budget.
				ctx, cancel = context.WithTimeout(ctx, fallback)
				defer cancel()
			}

			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
