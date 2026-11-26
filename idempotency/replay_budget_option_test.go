package idempotency

// replay_budget_option_test.go — #5590: WithReplayBudget(total,
// perPrincipal) tunes the replay budget (#5430 follow-up) for the
// middleware or interceptor it is passed to. Without it the transports
// keep drawing on the process-wide default (64 MiB, 4 MiB per principal).
// One option value is one budget: passing the same value to several
// transports shares it, so a process can bound everything it records.

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/inxpired/hexago-runtime/authn"
	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// kibBodyHandler answers 201 with a 1 KiB body naming the user.
func kibBodyHandler(w http.ResponseWriter, r *http.Request) {
	uid, _ := authn.UserIDFromContext(r.Context())
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write([]byte(uid + ":" + strings.Repeat("x", 1023-len(uid))))
}

// TestHTTPMiddleware_WithReplayBudgetBoundsItsRecords_5590: a tuned
// budget replaces the default for that middleware. Room for one 1 KiB
// record per principal: alice's first response replays, her second is
// completed without its record (409 on retry, never a re-run), bob still
// has his own share, and the process-wide default is not drawn on.
func TestHTTPMiddleware_WithReplayBudgetBoundsItsRecords_5590(t *testing.T) {
	def := frozenReplayBudget(t)
	h := HTTPMiddleware(NewMemoryStore(), time.Hour, WithReplayBudget(64<<10, 2<<10))(http.HandlerFunc(kibBodyHandler))
	for _, k := range []string{"a-1", "a-2"} {
		if rec := doIdemAs(h, "alice", http.MethodPost, "/orders", k); rec.Code != http.StatusCreated {
			t.Fatalf("alice %s = %d", k, rec.Code)
		}
	}
	if rec := doIdemAs(h, "alice", http.MethodPost, "/orders", "a-1"); rec.Header().Get(HTTPReplayedHeader) != "true" {
		t.Errorf("alice a-1 retry = %d %q; want a replay (fits her share)", rec.Code, rec.Body.String())
	}
	assertConflict(t, doIdemAs(h, "alice", http.MethodPost, "/orders", "a-2"), "duplicate idempotency key")
	_ = doIdemAs(h, "bob", http.MethodPost, "/orders", "b-1")
	if rec := doIdemAs(h, "bob", http.MethodPost, "/orders", "b-1"); rec.Header().Get(HTTPReplayedHeader) != "true" {
		t.Errorf("bob b-1 retry = %d; want a replay (his own share)", rec.Code)
	}
	// The binding is unchanged by the option: bob with alice's raw key has
	// his own user-scoped key, runs his own request and never gets hers.
	if rec := doIdemAs(h, "bob", http.MethodPost, "/orders", "a-1"); rec.Header().Get(HTTPReplayedHeader) != "" || !strings.HasPrefix(rec.Body.String(), "bob:") {
		t.Errorf("bob with alice's key = %d replayed=%q body=%.8q; want his own fresh response", rec.Code, rec.Header().Get(HTTPReplayedHeader), rec.Body.String())
	}
	if n := budgetUsed(def); n != 0 {
		t.Errorf("the process-wide budget was charged %d bytes; want 0 (the option replaces it)", n)
	}
}

// TestHTTPMiddleware_WithReplayBudgetCanRaiseTheShare_5590: a share above
// the 4 MiB default lets one principal keep more than four maximum-size
// records replayable.
func TestHTTPMiddleware_WithReplayBudgetCanRaiseTheShare_5590(t *testing.T) {
	frozenReplayBudget(t)
	body := bytes.Repeat([]byte("x"), MaxReplayBodyBytes)
	h := HTTPMiddleware(NewMemoryStore(), time.Hour, WithReplayBudget(64<<20, 16<<20))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(body)
	}))
	const n = 6
	for i := range n {
		_ = doIdemAs(h, "alice", http.MethodPost, "/orders", fmt.Sprintf("k-%d", i))
	}
	for i := range n {
		if rec := doIdemAs(h, "alice", http.MethodPost, "/orders", fmt.Sprintf("k-%d", i)); rec.Header().Get(HTTPReplayedHeader) != "true" {
			t.Errorf("k-%d retry = %d; want a replay within the raised 16 MiB share", i, rec.Code)
		}
	}
}

// TestUnaryServerInterceptor_WithReplayBudgetBoundsItsRecords_5590 is the
// gRPC mirror: one record fits the calling service's tuned share, the next
// is completed without its record (AlreadyExists, not a re-run).
func TestUnaryServerInterceptor_WithReplayBudgetBoundsItsRecords_5590(t *testing.T) {
	def := frozenReplayBudget(t)
	server := UnaryServerInterceptor(NewMemoryStore(), time.Hour, WithReplayBudget(64<<10, 2<<10))
	reply := wrapperspb.Bytes(make([]byte, 1024))
	calls := 0
	h := grpc.UnaryHandler(func(context.Context, any) (any, error) { calls++; return reply, nil })
	call := func(k string) (any, error) {
		md := metadata.Pairs(GRPCMetadataKey, k, GRPCUserScopeMetadataKey, "scope-"+k)
		ctx := metadata.NewIncomingContext(intersvcauth.WithCallerContext(context.Background(), "svc-a"), md)
		return server(ctx, wrapperspb.String("x"), &grpc.UnaryServerInfo{FullMethod: protoUpperMethod}, h)
	}
	for _, k := range []string{"k-1", "k-2"} {
		if _, err := call(k); err != nil {
			t.Fatalf("%s = %v", k, err)
		}
	}
	if resp, err := call("k-1"); err != nil || !proto.Equal(resp.(proto.Message), reply) {
		t.Errorf("k-1 retry = %v; want the replayed reply", err)
	}
	resp, err := call("k-2")
	assertGRPCNoLeak(t, resp, err)
	if calls != 2 {
		t.Errorf("handler calls = %d, want 2 (an over-budget completion still completes the key)", calls)
	}
	if n := budgetUsed(def); n != 0 {
		t.Errorf("the process-wide budget was charged %d bytes; want 0", n)
	}
}

// TestWithReplayBudget_OneOptionValueIsOneBudget_5590: passing the same
// option value to an HTTP middleware and a gRPC interceptor shares one
// budget (a total sized for one record: the second transport's record
// does not fit); two WithReplayBudget calls are two budgets.
func TestWithReplayBudget_OneOptionValueIsOneBudget_5590(t *testing.T) {
	frozenReplayBudget(t)
	run := func(httpOpt, grpcOpt ServerOption) (grpcReplayed bool) {
		h := HTTPMiddleware(NewMemoryStore(), time.Hour, httpOpt)(http.HandlerFunc(kibBodyHandler))
		_ = doIdemAs(h, "alice", http.MethodPost, "/orders", "k")
		if rec := doIdemAs(h, "alice", http.MethodPost, "/orders", "k"); rec.Header().Get(HTTPReplayedHeader) != "true" {
			t.Fatalf("HTTP retry = %d; want a replay (first record fits)", rec.Code)
		}
		server := UnaryServerInterceptor(NewMemoryStore(), time.Hour, grpcOpt)
		h2 := grpc.UnaryHandler(func(context.Context, any) (any, error) { return wrapperspb.Bytes(make([]byte, 1024)), nil })
		call := func() (any, error) {
			md := metadata.Pairs(GRPCMetadataKey, "k", GRPCUserScopeMetadataKey, "tok")
			return server(metadata.NewIncomingContext(context.Background(), md), wrapperspb.String("x"), &grpc.UnaryServerInfo{FullMethod: protoUpperMethod}, h2)
		}
		_, _ = call()
		_, err := call()
		return err == nil
	}
	shared := WithReplayBudget(2<<10, 2<<10)
	if run(shared, shared) {
		t.Error("gRPC record fit a shared budget the HTTP record already filled; want one budget per option value")
	}
	if !run(WithReplayBudget(2<<10, 2<<10), WithReplayBudget(2<<10, 2<<10)) {
		t.Error("two WithReplayBudget calls shared a budget; want independent budgets")
	}
}

// TestWithReplayBudget_InvalidValuesPanic_5590: a budget that could never
// hold a record, or a share above the total, is a wiring bug reported when
// the option is built.
func TestWithReplayBudget_InvalidValuesPanic_5590(t *testing.T) {
	for _, tc := range []struct{ total, per int64 }{{0, 1}, {1, 0}, {-1, 1}, {1, -1}, {1 << 20, 2 << 20}} {
		t.Run(fmt.Sprintf("%d/%d", tc.total, tc.per), func(t *testing.T) {
			defer func() {
				rec := recover()
				if s, _ := rec.(string); !strings.Contains(s, "WithReplayBudget") {
					t.Errorf("recovered %v; want a WithReplayBudget panic", rec)
				}
			}()
			WithReplayBudget(tc.total, tc.per)
		})
	}
}
