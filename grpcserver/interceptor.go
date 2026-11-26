package grpcserver

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// RequestIDMetadataKey is the gRPC metadata key RequestIDInterceptor reads
// incoming request IDs from and attaches outbound IDs to. Lowercase per
// gRPC metadata convention (keys are canonicalized to lower case).
const RequestIDMetadataKey = "x-request-id"

type requestIDKey struct{}

// requestIDMaxLen is the maximum permitted length for an inbound request ID,
// matching the identical limit in middleware.RequestID.
const requestIDMaxLen = 128

// requestIDValid reports whether s is safe to propagate as a request-ID value.
// Only ASCII alphanumerics, hyphens, and underscores are accepted; everything
// else (Unicode, whitespace, control characters, CRLF injection bytes) causes
// the caller to discard the inbound value and generate a fresh ID instead.
// Mirrors middleware.requestIDValid exactly.
func requestIDValid(s string) bool {
	if s == "" || len(s) > requestIDMaxLen {
		return false
	}
	for i := range len(s) {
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

// RequestIDInterceptor attaches a request ID to the context so it shows
// up in structured logs. Honors an incoming x-request-id metadata entry
// when it passes the length (≤128 bytes) and charset ([A-Za-z0-9-_]) guard;
// otherwise generates a fresh 16-byte hex ID.
func RequestIDInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		id := ""
		if md, ok := metadata.FromIncomingContext(ctx); ok {
			if v := md.Get(RequestIDMetadataKey); len(v) > 0 {
				id = v[0]
			}
		}
		if !requestIDValid(id) {
			id = newRequestID()
		}
		_ = grpc.SetHeader(ctx, metadata.Pairs(RequestIDMetadataKey, id))
		return handler(context.WithValue(ctx, requestIDKey{}, id), req)
	}
}

// RequestIDFromContext returns the ID attached by RequestIDInterceptor.
// Empty string if the interceptor did not run.
func RequestIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// LoggingInterceptor logs one structured line per RPC with method, status
// code, duration, and request_id (if present). Runs under a deferred call
// so every RPC — including ones whose handler panics and is recovered by
// an inner interceptor — produces exactly one access log line.
//
// If logger is nil, slog.Default() is used, matching the nil-fallback
// convention established by eventbus.
func LoggingInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	if logger == nil {
		logger = slog.Default()
	}
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		start := time.Now()
		defer func() {
			code := status.Code(err)
			attrs := []any{
				"method", info.FullMethod,
				"status", code.String(),
				"duration_ms", time.Since(start).Milliseconds(),
			}
			attrs = appendCorrelation(ctx, attrs)
			// Server-fault codes (codes.Internal etc.) surface at ERROR so a
			// non-panic Internal response is distinguishable from a 200-equivalent
			// OK by severity-based log routing (#3457).
			logger.LogAttrs(ctx, levelForCode(code), "grpc", toAttrs(attrs)...)
		}()
		return handler(ctx, req)
	}
}

// RecoveryInterceptor converts a panic in a downstream handler into a
// codes.Internal error and logs the panic value + stack. Without this,
// grpc-go's default behavior is to kill the connection with no log line.
//
// If logger is nil, slog.Default() is used, matching the nil-fallback
// convention established by eventbus.
func RecoveryInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	if logger == nil {
		logger = slog.Default()
	}
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		defer func() {
			if rec := recover(); rec != nil {
				// Stamp the same trace-correlation fields the LoggingInterceptor
				// access line carries so a panic filtered by level=ERROR is
				// trace-correlatable, not just method-correlatable (#3456).
				attrs := []any{
					"panic_type", fmt.Sprintf("%T", rec),
					"stack", string(debug.Stack()),
					"method", info.FullMethod,
				}
				attrs = appendCorrelation(ctx, attrs)
				logger.ErrorContext(ctx, "panic", attrs...)
				err = status.Errorf(codes.Internal, "internal server error")
			}
		}()
		return handler(ctx, req)
	}
}

// DefaultInterceptors returns the standard unary interceptor chain:
// RequestID (outermost, so Logging and the handler see an enriched ctx
// carrying the request id), Logging (so its deferred log reads the request_id
// from the enriched ctx and the final error code including panics converted by
// Recovery), Recovery (innermost, so it catches handler panics and converts to
// Internal before the chain returns). grpc.ChainUnaryInterceptor runs the
// first entry outermost, which is what we want.
//
// If logger is nil, slog.Default() is used in each interceptor that needs it.
func DefaultInterceptors(logger *slog.Logger) []grpc.UnaryServerInterceptor {
	return []grpc.UnaryServerInterceptor{
		RequestIDInterceptor(),
		LoggingInterceptor(logger),
		RecoveryInterceptor(logger),
	}
}

// StreamRecoveryInterceptor returns a [grpc.StreamServerInterceptor] that
// converts a panic in a downstream stream handler into a [codes.Internal]
// error and logs the panic value + stack. Symmetric with [RecoveryInterceptor]
// for the unary chain: without this interceptor, a panic in any hand-wired
// streaming handler would propagate unrecovered — no [codes.Internal] to the
// client and no structured log line (sec-grpc-01 / issue #2452).
//
// If logger is nil, slog.Default() is used, matching the nil-fallback
// convention established by eventbus.
func StreamRecoveryInterceptor(logger *slog.Logger) grpc.StreamServerInterceptor {
	if logger == nil {
		logger = slog.Default()
	}
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
		defer func() {
			if rec := recover(); rec != nil {
				// Same trace-correlation fields as StreamLoggingInterceptor's
				// access line so a stream panic is trace-correlatable at
				// level=ERROR (#3456).
				attrs := []any{
					"panic_type", fmt.Sprintf("%T", rec),
					"stack", string(debug.Stack()),
					"method", info.FullMethod,
				}
				attrs = appendCorrelation(ss.Context(), attrs)
				logger.ErrorContext(ss.Context(), "panic", attrs...)
				err = status.Errorf(codes.Internal, "internal server error")
			}
		}()
		return handler(srv, ss)
	}
}

// StreamRequestIDInterceptor attaches a request ID to a streaming RPC's context,
// mirrors the unary [RequestIDInterceptor] behavior: it honors an incoming
// x-request-id metadata entry when it passes the length and charset guard;
// otherwise a fresh ID is generated. The ID is set on the outbound header via
// [grpc.ServerStream.SetHeader].
//
// If logger is nil, it is safe to pass nil — this interceptor does not log.
func StreamRequestIDInterceptor() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx := ss.Context()
		id := ""
		if md, ok := metadata.FromIncomingContext(ctx); ok {
			if v := md.Get(RequestIDMetadataKey); len(v) > 0 {
				id = v[0]
			}
		}
		if !requestIDValid(id) {
			id = newRequestID()
		}
		_ = ss.SetHeader(metadata.Pairs(RequestIDMetadataKey, id))
		return handler(srv, &streamWithContext{ServerStream: ss, ctx: context.WithValue(ctx, requestIDKey{}, id)})
	}
}

// StreamLoggingInterceptor logs one structured line per streaming RPC with
// method, status code, duration, and request_id (if present in context).
// Mirrors [LoggingInterceptor] for the stream chain.
//
// If logger is nil, slog.Default() is used, matching the nil-fallback
// convention established by eventbus.
func StreamLoggingInterceptor(logger *slog.Logger) grpc.StreamServerInterceptor {
	if logger == nil {
		logger = slog.Default()
	}
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
		ctx := ss.Context()
		start := time.Now()
		defer func() {
			code := status.Code(err)
			attrs := []any{
				"method", info.FullMethod,
				"status", code.String(),
				"duration_ms", time.Since(start).Milliseconds(),
			}
			attrs = appendCorrelation(ctx, attrs)
			logger.LogAttrs(ctx, levelForCode(code), "grpc_stream", toAttrs(attrs)...)
		}()
		return handler(srv, ss)
	}
}

// streamWithContext wraps a [grpc.ServerStream] to override its Context — the
// standard gRPC stream implementation returns the connection-level context,
// which cannot be replaced. [StreamRequestIDInterceptor] uses this wrapper to
// inject the request ID into the context seen by downstream interceptors and
// the stream handler.
type streamWithContext struct {
	grpc.ServerStream
	ctx context.Context
}

// Context returns the overridden context injected by [StreamRequestIDInterceptor].
func (s *streamWithContext) Context() context.Context { return s.ctx }

// DefaultStreamInterceptors returns the standard stream interceptor chain for
// streaming RPCs: StreamRequestID (outermost), StreamLogging (so its deferred
// log reads the request_id from the enriched ctx), StreamRecovery (innermost,
// so panics are converted to codes.Internal before the chain returns). This
// brings the stream chain to parity with the unary [DefaultInterceptors] chain
// for request-ID propagation and access logging (issue #2791).
//
// Hexago generates zero streaming RPCs today, so the blast radius is latent —
// but the defense-in-depth gap is real and worth closing additively.
// The logger parameter is forwarded to each interceptor that needs it.
//
// If logger is nil, slog.Default() is used in each interceptor that needs it.
func DefaultStreamInterceptors(logger *slog.Logger) []grpc.StreamServerInterceptor {
	return []grpc.StreamServerInterceptor{
		StreamRequestIDInterceptor(),
		StreamLoggingInterceptor(logger),
		StreamRecoveryInterceptor(logger),
	}
}

// requestIDFallbackCounter is incremented on each newRequestIDFallback call so
// that two goroutines racing at the same UnixNano produce distinct IDs (the
// upper 8 bytes carry the counter; the lower 8 bytes carry the timestamp).
// The counter is process-global and intentionally never wraps back to produce
// a prior value within a single process lifetime.
var requestIDFallbackCounter atomic.Uint64

// newRequestIDFallback generates a request ID using only the timestamp+counter
// path, bypassing crypto/rand. It is the fallback used by [newRequestID] when
// crypto/rand fails, and is exported at package scope only for testing (to let
// tests drive the fallback path directly and assert both halves are populated).
//
// The 16-byte buffer is split as:
//
//	b[:8]  — big-endian UnixNano (lower 8 bytes of time entropy)
//	b[8:]  — big-endian atomic counter (upper 8 bytes; differentiates same-ns calls)
//
// Before issue #2439 was fixed, only b[:8] was written; b[8:16] stayed zero,
// so two goroutines calling at the same nanosecond produced the same 32-char hex
// ID — contradicting the function's uniqueness guarantee.
func newRequestIDFallback() string {
	var b [16]byte
	ns := uint64(time.Now().UnixNano()) //nolint:gosec // G703: nanosecond timestamp, no secrets
	binary.BigEndian.PutUint64(b[:8], ns)
	// Upper half: per-call counter guarantees uniqueness even when two goroutines
	// race to the same nanosecond (the pre-#2439 zero-upper-half collision case).
	seq := requestIDFallbackCounter.Add(1)
	binary.BigEndian.PutUint64(b[8:], seq)
	return hex.EncodeToString(b[:])
}

func newRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failure is extremely rare (OS entropy exhausted).
		// Delegate to newRequestIDFallback which fills ALL 16 bytes (timestamp
		// in b[:8], atomic counter in b[8:]) — before issue #2439 only b[:8]
		// was filled, leaving b[8:16] zero and allowing concurrent same-nanosecond
		// callers to produce identical IDs.
		return newRequestIDFallback()
	}
	return hex.EncodeToString(b[:])
}

// appendCorrelation appends request_id (when present) and trace_id/span_id
// (when the context carries a valid OTEL span) to a log-attr key/value slice.
// Shared by the logging and recovery interceptors so panic ERROR lines carry
// the same trace-correlation fields as the INFO access lines (#3456).
func appendCorrelation(ctx context.Context, attrs []any) []any {
	if id := RequestIDFromContext(ctx); id != "" {
		attrs = append(attrs, "request_id", id)
	}
	if sc := trace.SpanFromContext(ctx).SpanContext(); sc.IsValid() {
		attrs = append(attrs,
			"trace_id", sc.TraceID().String(),
			"span_id", sc.SpanID().String(),
		)
	}
	return attrs
}

// levelForCode maps a gRPC status code to the slog level its access-log line is
// emitted at. Server-fault codes (the gRPC equivalents of HTTP 5xx: Unknown,
// DeadlineExceeded, Unimplemented, Internal, Unavailable, DataLoss) surface at
// ERROR so severity-based log routing distinguishes an Internal failure from a
// 200-equivalent OK; OK and client-fault codes (4xx equivalents) stay at INFO
// (#3457).
func levelForCode(code codes.Code) slog.Level {
	switch code {
	case codes.Unknown, codes.DeadlineExceeded, codes.Unimplemented,
		codes.Internal, codes.Unavailable, codes.DataLoss:
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func toAttrs(kv []any) []slog.Attr {
	attrs := make([]slog.Attr, 0, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		k, _ := kv[i].(string)
		attrs = append(attrs, slog.Any(k, kv[i+1]))
	}
	return attrs
}
