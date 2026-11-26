package grpcserver

import (
	"context"
	"slices"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// composeChain builds a single handler that runs the interceptors in gRPC's
// chain ordering: interceptors[0] is outermost, interceptors[len-1] innermost.
// This mirrors grpc.ChainUnaryInterceptor behavior.
func composeChain(chain []grpc.UnaryServerInterceptor, leaf grpc.UnaryHandler) grpc.UnaryHandler {
	h := leaf
	for _, v := range slices.Backward(chain) {
		next := h
		ic := v
		h = func(ctx context.Context, req any) (any, error) {
			return ic(ctx, req, &grpc.UnaryServerInfo{FullMethod: "/svc/M"}, next)
		}
	}
	return h
}

// TestDefaultInterceptors_ChainAccessLogIncludesRequestID is the regression
// test for issue #1982: when DefaultInterceptors is composed as grpc would
// compose it (index 0 = outermost), the access log line must carry
// request_id from an inbound x-request-id metadata header.
//
// The root cause: if Logging (index 0) is outermost and RequestID (index 1)
// is inner, Logging's deferred func closes over the pre-enrichment ctx and
// RequestIDFromContext(ctx) returns "". Reordering to [RequestID, Logging,
// Recovery] ensures Logging's ctx is already enriched by RequestID.
func TestDefaultInterceptors_ChainAccessLogIncludesRequestID(t *testing.T) {
	logger, buf := testLogger()
	chain := DefaultInterceptors(logger)

	handler := composeChain(chain, func(ctx context.Context, req any) (any, error) {
		return "ok", nil
	})

	// Inject an inbound x-request-id as a real gRPC client would.
	incomingMD := metadata.Pairs(RequestIDMetadataKey, "trace-abc-123")
	ctx := metadata.NewIncomingContext(context.Background(), incomingMD)

	if _, err := handler(ctx, nil); err != nil {
		t.Fatalf("handler err: %v", err)
	}

	// There should be exactly one log line (the gRPC access log from Logging).
	m := readJSONLine(t, buf)
	if m["msg"] != "grpc" {
		t.Fatalf("log msg = %v, want grpc", m["msg"])
	}
	// The access log MUST include the request_id from the inbound header.
	if m["request_id"] != "trace-abc-123" {
		t.Errorf("request_id = %v; want trace-abc-123 — access log must carry request_id from enriched ctx (issue #1982)", m["request_id"])
	}
}
