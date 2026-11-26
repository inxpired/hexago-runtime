package tracing

import (
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc/stats"
)

// GRPCServerHandler returns an OTEL gRPC server-side stats handler.
// Plug it into [grpc.NewServer] via [grpc.StatsHandler]:
//
//	srv := grpc.NewServer(grpc.StatsHandler(tracing.GRPCServerHandler()))
//
// The handler extracts incoming W3C Trace Context from the gRPC
// metadata, starts a server-side span around each unary / streaming
// RPC, records method + status code as span attributes, ends the
// span when the RPC completes (including the error path).
//
// stats.Handler is the modern recommended integration shape (replaces
// the older interceptor-based otelgrpc.UnaryServerInterceptor /
// StreamServerInterceptor; both still exist in the otelgrpc API but
// are deprecated). Using stats.Handler covers unary + streaming with
// one wiring.
//
// Same noop-when-uninit semantics as [Handler] / [Transport]: before
// [Init], the global tracer is OTEL's noop tracer and spans are
// no-ops with small per-RPC wrapping overhead.
func GRPCServerHandler() stats.Handler {
	return otelgrpc.NewServerHandler()
}

// GRPCClientHandler returns an OTEL gRPC client-side stats handler.
// Plug it into [grpc.NewClient] / [grpc.Dial] via
// [grpc.WithStatsHandler]:
//
//	conn, err := grpc.NewClient(target,
//	    grpc.WithStatsHandler(tracing.GRPCClientHandler()),
//	    grpc.WithTransportCredentials(insecure.NewCredentials()),
//	)
//
// The handler starts a client-side span around each outbound RPC,
// injects the active trace context into the gRPC metadata (via the
// global propagator installed by [Init]), records status + duration
// on the span. Pairs with [GRPCServerHandler] on the receiving end
// for end-to-end trace tree continuity.
func GRPCClientHandler() stats.Handler {
	return otelgrpc.NewClientHandler()
}
