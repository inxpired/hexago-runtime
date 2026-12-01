// Package middleware provides stdlib-compatible HTTP middleware primitives
// and a Default convenience chain. Middleware are plain
// func(http.Handler) http.Handler values so they compose with anything
// that targets net/http.
package middleware

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/inxpired/hexago-runtime/tracing"
)

// Middleware is the canonical stdlib middleware signature.
type Middleware = func(http.Handler) http.Handler

// Chain composes middleware so the first argument runs outermost.
// Chain(A, B, C)(h) is equivalent to A(B(C(h))) — A sees the request
// first, C wraps the final handler.
func Chain(mws ...Middleware) Middleware {
	return func(next http.Handler) http.Handler {
		for _, v := range slices.Backward(mws) {
			next = v(next)
		}
		return next
	}
}

// Default is the standard middleware chain: distributed tracing
// (extract incoming trace context + start server-side span), request
// ID, structured access logging, panic recovery. Ordering matters:
//
//   - Tracing is OUTERMOST so the server-side span captures the full
//     request lifetime (including RequestID generation + access
//     logging + Recover's panic conversion). Before [tracing.Init]
//     runs, Tracing is small per-request wrapping overhead with no
//     observable output (global tracer is noop).
//   - RequestID runs second so the access log can stamp request_id
//     from context.
//   - SlogLogger wraps Recover so the deferred access log fires after
//     Recover converts a panic into a 500 (the logged status reflects
//     what the client actually received).
//   - Recover intercepts handler panics before they unwind past
//     SlogLogger's defer.
//   - BodyReadDeadline is innermost: it bounds how long a handler may spend
//     reading a request body (30 s idle gap, 10 min total), closing the
//     slow-body hole left by the server's deliberately unbounded
//     ReadTimeout (#5307). On a server that sets its own ReadTimeout
//     (server.NewWithConfig) it stands aside and the server's bound
//     applies unchanged (#5564).
//
// If logger is nil, slog.Default() is used in each middleware that needs it,
// matching the nil-fallback convention established by eventbus.
func Default(logger *slog.Logger) Middleware {
	return Chain(
		Tracing,
		RequestID,
		SlogLogger(logger),
		Recover(logger),
		BodyReadDeadline(DefaultBodyIdleTimeout, DefaultBodyTotalTimeout),
	)
}

// Tracing wraps the next handler with [tracing.Handler] using the
// default span name ("HTTP"). Always present in [Default] — when
// [tracing.Init] has not been called the global tracer is noop and
// Tracing adds small per-request wrapping overhead but produces no
// spans. Projects that want a custom span name (e.g. derived from a
// route group) should compose [tracing.Handler] directly with their
// own opName.
func Tracing(next http.Handler) http.Handler {
	return tracing.Handler(next, "")
}

// recoverWriter wraps an http.ResponseWriter to track whether the response
// has been committed (status written or body bytes sent). Recover uses this
// to suppress its own WriteHeader call when the handler already began writing —
// a second WriteHeader after body bytes produces a net/http "superfluous
// WriteHeader" warning and corrupts the partial response the client already
// received (#2291).
type recoverWriter struct {
	http.ResponseWriter
	committed bool
}

// WriteHeader marks the response as committed when a final (≥200) status is
// forwarded, then delegates to the underlying ResponseWriter.
func (rw *recoverWriter) WriteHeader(code int) {
	if code >= 200 {
		rw.committed = true
	}
	rw.ResponseWriter.WriteHeader(code)
}

// Write marks the response as committed (any body write implies headers are
// sent) and delegates to the underlying ResponseWriter.
func (rw *recoverWriter) Write(b []byte) (int, error) {
	rw.committed = true
	return rw.ResponseWriter.Write(b)
}

// Flush forwards to the embedded ResponseWriter when it implements
// http.Flusher. Without this, wrapping a Flusher-capable writer in
// recoverWriter erases the http.Flusher interface — direct type-assertion
// callers (streaming.Shell asserts w.(http.Flusher) before writing SSE
// events) would fall back to the non-streaming path and return
// streaming.ErrNoFlusher for every SSE handler behind middleware.Default.
// Fixes #2960. It is [recoverWriter.FlushError] with the error dropped, so
// a no-op when no writer underneath can flush.
func (rw *recoverWriter) Flush() {
	_ = rw.FlushError()
}

// FlushError flushes the underlying writer through
// [http.ResponseController] and returns its error ([http.ErrNotSupported]
// when nothing underneath can flush). It is the method
// http.ResponseController calls on this wrapper: with Flush alone a flush
// that never happened read as success, so idempotency.HTTPMiddleware
// recorded a 200 nobody received (#5931).
func (rw *recoverWriter) FlushError() error {
	return http.NewResponseController(rw.ResponseWriter).Flush()
}

// Unwrap returns the underlying http.ResponseWriter so
// http.NewResponseController can traverse the chain.
func (rw *recoverWriter) Unwrap() http.ResponseWriter {
	return rw.ResponseWriter
}

// Recover converts a downstream panic into a 500 response and logs the
// panic value plus stack trace via the supplied logger. The response body
// is JSON ({"error":"internal server error"}) with Content-Type
// application/json — consistent with httperr.Write output and unambiguous
// for clients that branch on Content-Type.
//
// If the handler began writing the response before panicking (committed
// state), Recover logs the panic but does NOT attempt to write a 500
// body — doing so would produce a superfluous WriteHeader call and
// corrupt the partial response the client already received (#2291).
//
// http.ErrAbortHandler carve-out (#4020). net/http documents
// http.ErrAbortHandler as a sentinel a handler panics with to abort the
// response WITHOUT net/http logging a stack trace. Recover sits ahead of
// net/http's own recover in the call stack, so without a carve-out that
// stdlib suppression never gets a chance to apply: every ErrAbortHandler
// panic was logged as a full ERROR-level "panic" with a stack trace and a
// 500 was attempted, contradicting the documented silent-abort contract.
// Recover now re-panics with the original value (no log, no 500 write)
// when the recovered value is — or wraps — http.ErrAbortHandler, letting
// the sentinel keep propagating to net/http's own recover.
//
// If logger is nil, slog.Default() is used, matching the nil-fallback
// convention established by eventbus.
func Recover(logger *slog.Logger) Middleware {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rw := &recoverWriter{ResponseWriter: w}
			defer func() {
				if rec := recover(); rec != nil {
					// http.ErrAbortHandler carve-out (#4020): net/http documents
					// this sentinel as a way for a handler to abort the response
					// WITHOUT a logged stack trace — its own recover special-cases
					// it. Recover sits ahead of that stdlib recover, so without
					// this check the sentinel would always be logged as a full
					// ERROR-level panic here first. Re-panic with the original
					// value (unmodified) so it keeps propagating and net/http's
					// suppression still applies; do not log or attempt a 500 write.
					if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
						panic(rec)
					}
					// Stamp the same trace-correlation fields the SlogLogger
					// access line carries (request_id / trace_id / span_id) so
					// an operator filtering on level=ERROR can correlate the
					// panic with its trace, not just its path (#3456).
					attrs := []any{
						"panic_type", fmt.Sprintf("%T", rec),
						"stack", string(debug.Stack()),
						"path", r.URL.Path,
					}
					if id := RequestIDFromContext(r.Context()); id != "" {
						attrs = append(attrs, "request_id", id)
					}
					if sc := trace.SpanFromContext(r.Context()).SpanContext(); sc.IsValid() {
						attrs = append(attrs,
							"trace_id", sc.TraceID().String(),
							"span_id", sc.SpanID().String(),
						)
					}
					logger.ErrorContext(r.Context(), "panic", attrs...)
					if !rw.committed {
						rw.ResponseWriter.Header().Set("Content-Type", "application/json")
						rw.ResponseWriter.WriteHeader(http.StatusInternalServerError)
						// Trailing \n matches json.Encoder.Encode output used by
						// httperr.Write — line-delimited JSON consumers and
						// downstream parsers see a consistent body format regardless
						// of whether the 500 was produced by a panic or a domain
						// error. Fixes #2199.
						_, _ = rw.ResponseWriter.Write([]byte("{\"error\":\"internal server error\"}\n"))
					}
				}
			}()
			next.ServeHTTP(rw, r)
		})
	}
}

type requestIDKey struct{}

// RequestIDHeader is the HTTP header RequestID reads incoming IDs from
// and echoes outbound IDs into.
const RequestIDHeader = "X-Request-ID"

// requestIDMaxLen is the maximum byte length of an accepted inbound
// X-Request-ID value. Values longer than this limit are treated as
// untrusted and replaced with a freshly generated ID (log-pollution
// defense — an unbounded echo would let callers stuff arbitrarily large
// strings into structured log fields).
const requestIDMaxLen = 128

// requestIDValid reports whether s is safe to echo verbatim as an
// X-Request-ID header value. Only ASCII alphanumerics, hyphens, and
// underscores are accepted; everything else (Unicode, whitespace,
// control characters, header-injection bytes) causes the caller to
// discard the inbound value and generate a fresh ID instead.
func requestIDValid(s string) bool {
	if s == "" || len(s) > requestIDMaxLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z':
		case c >= 'A' && c <= 'Z':
		case c >= '0' && c <= '9':
		case c == '-' || c == '_':
		default:
			return false
		}
	}
	return true
}

// RequestID attaches a request ID to the request context and mirrors it
// into the X-Request-ID response header. An incoming X-Request-ID
// header is honored when it passes the length (≤128 bytes) and charset
// (ASCII alnum / dash / underscore) guard; otherwise a fresh 16-byte
// hex ID is generated.
func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(RequestIDHeader)
		if !requestIDValid(id) {
			id = newRequestID()
		}
		w.Header().Set(RequestIDHeader, id)
		ctx := context.WithValue(r.Context(), requestIDKey{}, id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequestIDFromContext returns the request ID attached by RequestID.
// Empty string if the middleware did not run.
func RequestIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// requestIDFallbackCounter is incremented on each newRequestIDFallback call so
// that two goroutines racing at the same UnixNano produce distinct IDs (the
// upper 8 bytes carry the counter; the lower 8 bytes carry the timestamp).
// The counter is process-global and intentionally never wraps back to produce
// a prior value within a single process lifetime. Mirrors the identical guard
// in grpcserver (issue #2439, backported under #3313).
var requestIDFallbackCounter atomic.Uint64

// newRequestIDFallback generates a request ID using only the timestamp+counter
// path, bypassing crypto/rand. It is the fallback used by [newRequestID] when
// crypto/rand fails.
//
// The 16-byte buffer is split as:
//
//	b[:8]  — big-endian UnixNano (lower 8 bytes of time entropy)
//	b[8:]  — big-endian atomic counter (upper 8 bytes; differentiates same-ns calls)
//
// Before issue #2439/#3313 was fixed, only b[:8] was written; b[8:16] stayed
// zero, so two goroutines calling at the same nanosecond produced the same
// 32-char hex ID — contradicting the request-ID uniqueness guarantee.
func newRequestIDFallback() string {
	var b [16]byte
	ns := uint64(time.Now().UnixNano()) //nolint:gosec // G703: nanosecond timestamp, no secrets
	binary.BigEndian.PutUint64(b[:8], ns)
	// Upper half: per-call counter guarantees uniqueness even when two goroutines
	// race to the same nanosecond (the pre-fix zero-upper-half collision case).
	seq := requestIDFallbackCounter.Add(1)
	binary.BigEndian.PutUint64(b[8:], seq)
	return hex.EncodeToString(b[:])
}

func newRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failure is extremely rare (OS entropy exhausted).
		// Delegate to newRequestIDFallback which fills ALL 16 bytes (timestamp
		// in b[:8], atomic counter in b[8:]) — the pre-#3313 code filled only
		// b[:8], leaving b[8:16] zero and allowing concurrent same-nanosecond
		// callers to produce identical IDs.
		return newRequestIDFallback()
	}
	return hex.EncodeToString(b[:])
}

// SlogLogger logs one structured line per request with method, path,
// status, size, and duration. If a RequestID is present in context, it
// is included as "request_id". The log call is deferred so a panicking
// downstream handler still produces an access-log entry — provided
// Recover is composed inside SlogLogger (Default does this) so the panic
// is converted to a 500 before this defer reads sw.status.
//
// If logger is nil, slog.Default() is used, matching the nil-fallback
// convention established by eventbus.
func SlogLogger(logger *slog.Logger) Middleware {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
			defer func() {
				attrs := []any{
					"method", r.Method,
					"path", r.URL.Path,
					"status", sw.status,
					"bytes", sw.bytes,
					"duration_ms", time.Since(start).Milliseconds(),
				}
				if id := RequestIDFromContext(r.Context()); id != "" {
					attrs = append(attrs, "request_id", id)
				}
				if sc := trace.SpanFromContext(r.Context()).SpanContext(); sc.IsValid() {
					attrs = append(attrs,
						"trace_id", sc.TraceID().String(),
						"span_id", sc.SpanID().String(),
					)
				}
				// Server errors (5xx) are emitted at ERROR level so severity-based
				// log routing (Datadog/Loki/GCP level=ERROR filters) surfaces a
				// non-panic 500 the same way it surfaces a panic; 4xx and 2xx stay
				// at INFO (#3457).
				level := slog.LevelInfo
				if sw.status >= http.StatusInternalServerError {
					level = slog.LevelError
					// Name the cause on the same line the operator already
					// filters on. Only for 5xx: a 4xx's cause is client input
					// and would only add noise. The client body never carries
					// this text (httperr.friendlyMessage flattens it).
					if sw.err != nil {
						attrs = append(attrs, "error", sw.err.Error())
					}
				}
				logger.LogAttrs(r.Context(), level, "http", toAttrs(attrs)...)
			}()
			next.ServeHTTP(sw, r)
		})
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int
	wrote  bool
	// err is the cause an adapter handed us via httperr.Record (through the
	// ErrorRecorder interface); SlogLogger attaches it to the access-log line
	// when the status is a 5xx. Never sent to the client.
	err error
}

// RecordError implements httperr.ErrorRecorder: it keeps the cause of the
// error the adapter is encoding so the "http" access-log line of a 5xx names
// it. A 500 that logs only its status is undiagnosable from the log (#4775).
func (s *statusWriter) RecordError(err error) {
	s.err = err
}

// WriteHeader captures the final HTTP status code and forwards it once to the
// underlying ResponseWriter. Interim 1xx codes (e.g. 103 Early Hints) are
// forwarded but do NOT latch s.status — only codes ≥ 200 set the logged status.
// A second call after the final status is captured is a no-op for both capture
// and forward, preventing the net/http "superfluous WriteHeader" condition.
func (s *statusWriter) WriteHeader(code int) {
	if code >= 200 {
		// Final status: capture once and forward once.
		if !s.wrote {
			s.status = code
			s.wrote = true
			s.ResponseWriter.WriteHeader(code)
		}
		// Second call after final status: swallow entirely (no duplicate forward).
		return
	}
	// Interim 1xx (e.g. 103 Early Hints): always forward, never latch.
	s.ResponseWriter.WriteHeader(code)
}

// Unwrap returns the underlying http.ResponseWriter so http.ResponseController
// can traverse the chain to reach net.Conn for per-chunk write deadlines and
// Hijack. Without Unwrap, ResponseController.SetWriteDeadline returns
// http.ErrNotSupported for streaming handlers behind Default middleware.
func (s *statusWriter) Unwrap() http.ResponseWriter {
	return s.ResponseWriter
}

// Write records the byte count and delegates to the underlying ResponseWriter.
func (s *statusWriter) Write(b []byte) (int, error) {
	s.wrote = true
	n, err := s.ResponseWriter.Write(b)
	s.bytes += n
	return n, err
}

// Flush forwards to the embedded ResponseWriter when it implements
// http.Flusher. Without this, wrapping a Flusher-capable writer in
// statusWriter erases the Flusher interface (Go does not auto-promote
// methods declared on a concrete type behind an embedded interface
// type — only the embedded interface's own methods are promoted).
// streaming.Shell asserts http.Flusher on the writer it
// receives; without this method, every handler downstream of
// middleware.Default falls back to the non-streaming path. It is
// [statusWriter.FlushError] with the error dropped, so a no-op when no
// writer underneath can flush.
func (s *statusWriter) Flush() {
	_ = s.FlushError()
}

// FlushError flushes the underlying writer through
// [http.ResponseController] and returns its error ([http.ErrNotSupported]
// when nothing underneath can flush), so a flush that did not happen is
// never reported as success (#5931).
func (s *statusWriter) FlushError() error {
	return http.NewResponseController(s.ResponseWriter).Flush()
}

func toAttrs(kv []any) []slog.Attr {
	attrs := make([]slog.Attr, 0, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		k, _ := kv[i].(string)
		attrs = append(attrs, slog.Any(k, kv[i+1]))
	}
	return attrs
}
