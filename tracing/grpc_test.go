package tracing

import (
	"testing"

	"google.golang.org/grpc/stats"
)

// Compile-time: both factories return values that satisfy stats.Handler
// — gRPC's required type for grpc.StatsHandler / grpc.WithStatsHandler.
// If a future otelgrpc API change broke the interface contract these
// vars would fail to compile, so the test binary fails before running.
var (
	_ stats.Handler = GRPCServerHandler()
	_ stats.Handler = GRPCClientHandler()
)

// TestGRPCServerHandler asserts the server-side handler is non-nil
// and satisfies the stats.Handler interface — the contract gRPC
// requires for grpc.StatsHandler to accept it. Keeps the wiring
// shape pinned in case otelgrpc's API moves.
func TestGRPCServerHandler(t *testing.T) {
	resetGlobals(t)

	h := GRPCServerHandler()
	if h == nil {
		t.Fatal("GRPCServerHandler() returned nil")
		return
	}
	// Compile-time interface check via the package-level _ var
	// below; runtime nil-check above guards against an empty stub.
}

// TestGRPCClientHandler — symmetric to TestGRPCServerHandler for
// the outbound client-side handler.
func TestGRPCClientHandler(t *testing.T) {
	resetGlobals(t)

	h := GRPCClientHandler()
	if h == nil {
		t.Fatal("GRPCClientHandler() returned nil")
		return
	}
}

// TestGRPCHandlersDistinct asserts server + client handlers are
// independent instances — would catch a future regression where one
// is mistakenly aliased to the other (would silently swap server-
// vs client-span semantics).
func TestGRPCHandlersDistinct(t *testing.T) {
	resetGlobals(t)

	srv := GRPCServerHandler()
	cli := GRPCClientHandler()

	// Same-pointer comparison via interface equality is intentional —
	// otelgrpc.NewServerHandler() and NewClientHandler() return
	// distinct concrete types, so an accidental alias would surface
	// here. (Two calls to the same constructor also return distinct
	// instances, which we don't care about here.)
	if any(srv) == any(cli) {
		t.Errorf("GRPCServerHandler and GRPCClientHandler returned the same handler — should be distinct")
	}
}
