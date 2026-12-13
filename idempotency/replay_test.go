package idempotency

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/authn"
	"github.com/inxpired/hexago-runtime/intersvcauth"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// replay_test.go — WithReplayPrincipal is the
// explicit opt-in that names the principal of a request with no end-user
// principal (an internal route a service calls on its own behalf), so a
// lost-response retry there is replayed instead of answered 409 /
// AlreadyExists. The default stays "no binding, no replay", and a replay
// still never crosses principals: the store key is unchanged, so a second
// declared principal presenting the same key meets the first one's record
// and gets the duplicate answer, never its response.

// callerPrincipal is the documented extractor: the verified intersvcauth
// caller, for a route its callers use on their own behalf.
func callerPrincipal(ctx context.Context) (string, error) {
	return intersvcauth.CallerFromContext(ctx), nil
}

// asCaller returns a handler that stamps caller as the verified
// intersvcauth caller before next runs: intersvcauth.HTTPMiddleware
// wrapped OUTSIDE idempotency.HTTPMiddleware.
func asCaller(caller string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(intersvcauth.WithCallerContext(r.Context(), caller)))
	})
}

// secretForCaller answers 201 with a body naming the verified caller,
// counting its runs per caller.
func secretForCaller(calls map[string]int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := intersvcauth.CallerFromContext(r.Context())
		calls[c]++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"settled":"secret-of-` + c + `"}`))
	})
}

// TestHTTPMiddleware_DeclaredPrincipalReplaysToItself: with the
// opt-in, the verified caller's lost-response retry on an unauthenticated
// (service-to-service) route is replayed and the handler runs once. The
// same route without the option keeps the 409.
func TestHTTPMiddleware_DeclaredPrincipalReplaysToItself(t *testing.T) {
	calls := map[string]int{}
	mw := HTTPMiddleware(NewMemoryStore(), time.Hour, WithReplayPrincipal(callerPrincipal))
	h := asCaller("svc-a", mw(secretForCaller(calls)))
	if first := doIdem(h, http.MethodPost, "/internal/settle", "k-1"); first.Code != http.StatusCreated {
		t.Fatalf("first = %d %q", first.Code, first.Body.String())
	}
	assertReplayed(t, doIdem(h, http.MethodPost, "/internal/settle", "k-1"), http.StatusCreated, `{"settled":"secret-of-svc-a"}`)
	if calls["svc-a"] != 1 {
		t.Errorf("handler calls = %v; want svc-a:1", calls)
	}

	// Default: no option, no binding, no replay.
	off := asCaller("svc-a", HTTPMiddleware(NewMemoryStore(), time.Hour)(secretForCaller(map[string]int{})))
	_ = doIdem(off, http.MethodPost, "/internal/settle", "k-1")
	assertNoLeak(t, doIdem(off, http.MethodPost, "/internal/settle", "k-1"), "secret-of-svc-a")
}

// TestHTTPMiddleware_DeclaredPrincipalNeverCrossesPrincipals is the
// cross-principal negative: the HTTP store key of an unauthenticated
// request is the raw key, so svc-b presenting svc-a's key meets svc-a's
// record. It must get the plain 409 with none of svc-a's response, its
// handler must not run, and svc-a's retry is still replayed.
func TestHTTPMiddleware_DeclaredPrincipalNeverCrossesPrincipals(t *testing.T) {
	calls := map[string]int{}
	mw := HTTPMiddleware(NewMemoryStore(), time.Hour, WithReplayPrincipal(callerPrincipal))
	inner := mw(secretForCaller(calls))
	_ = doIdem(asCaller("svc-a", inner), http.MethodPost, "/internal/settle", "shared")
	assertNoLeak(t, doIdem(asCaller("svc-b", inner), http.MethodPost, "/internal/settle", "shared"), "secret-of-svc-a")
	// No caller at all: the extractor returns "", so the request is unbound.
	assertNoLeak(t, doIdem(inner, http.MethodPost, "/internal/settle", "shared"), "secret-of-svc-a")
	if calls["svc-a"] != 1 || calls["svc-b"] != 0 || calls[""] != 0 {
		t.Errorf("handler calls = %v; want svc-a:1 svc-b:0 none:0", calls)
	}
	assertReplayed(t, doIdem(asCaller("svc-a", inner), http.MethodPost, "/internal/settle", "shared"), http.StatusCreated, `{"settled":"secret-of-svc-a"}`)
	// The fingerprint guard still holds for a declared binding: svc-a
	// reusing its key for another request is refused, not replayed.
	assertConflict(t, doIdem(asCaller("svc-a", inner), http.MethodPut, "/internal/settle", "shared"), "idempotency key already used for a different request")
}

// TestHTTPMiddleware_DeclaredPrincipalEmptyOrErrorIsUnbound: an
// extractor that returns "" or an error declares no principal. The
// request is still served once, its response is not stored, and a
// same-key retry gets the 409 (fail closed).
func TestHTTPMiddleware_DeclaredPrincipalEmptyOrErrorIsUnbound(t *testing.T) {
	for name, fn := range map[string]func(context.Context) (string, error){
		"empty": func(context.Context) (string, error) { return "", nil },
		"error": func(context.Context) (string, error) { return "svc-a", errors.New("principal lookup failed") },
	} {
		t.Run(name, func(t *testing.T) {
			calls := map[string]int{}
			store := NewMemoryStore()
			h := asCaller("svc-a", HTTPMiddleware(store, time.Hour, WithReplayPrincipal(fn))(secretForCaller(calls)))
			if first := doIdem(h, http.MethodPost, "/internal/settle", "k-1"); first.Code != http.StatusCreated {
				t.Fatalf("first = %d; want the request served (201)", first.Code)
			}
			assertNoLeak(t, doIdem(h, http.MethodPost, "/internal/settle", "k-1"), "secret-of-svc-a")
			if calls["svc-a"] != 1 {
				t.Errorf("handler calls = %v; want svc-a:1", calls)
			}
			res, err := store.Begin(context.Background(), clientKey{key: "k-1"}.storeKey(), time.Hour)
			if err != nil || res.State != StateCompleted {
				t.Fatalf("Begin after the request = %+v, %v; want the completed record", res, err)
			}
			assertRecordsNoResponse(t, res.Result)
		})
	}
}

// TestHTTPMiddleware_DeclaredPrincipalPanicFailsClosed: a panicking
// extractor is not recovered. The panic reaches the outer recovery
// middleware before the store is touched: no lease, no record, and the
// handler never runs.
func TestHTTPMiddleware_DeclaredPrincipalPanicFailsClosed(t *testing.T) {
	store := NewMemoryStore()
	ran := false
	h := HTTPMiddleware(store, time.Hour, WithReplayPrincipal(func(context.Context) (string, error) {
		panic("extractor bug")
	}))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { ran = true }))
	func() {
		defer func() {
			if rec := recover(); rec != "extractor bug" {
				t.Errorf("recovered %v; want the extractor's panic to propagate", rec)
			}
		}()
		doIdem(h, http.MethodPost, "/internal/settle", "k-1")
	}()
	if ran {
		t.Error("handler ran after the extractor panicked")
	}
	if n := store.Len(); n != 0 {
		t.Errorf("store holds %d keys after the panic; want 0 (nothing leased or recorded)", n)
	}
}

// TestHTTPMiddleware_DeclaredPrincipalOnlyForUnboundRequests: the
// extractor is consulted only for a request with no end-user principal
// and only over a TwoPhaseStore. An authenticated user's request keeps
// its user binding (and user-scoped key); a legacy store never replays.
func TestHTTPMiddleware_DeclaredPrincipalOnlyForUnboundRequests(t *testing.T) {
	var consulted atomic.Int32
	opt := WithReplayPrincipal(func(ctx context.Context) (string, error) {
		consulted.Add(1)
		return "svc-a", nil
	})
	calls := map[string]int{}
	h := HTTPMiddleware(NewMemoryStore(), time.Hour, opt)(secretOrderHandler(calls))
	_ = doIdemAs(h, "alice", http.MethodPost, "/orders", "k-u")
	assertReplayed(t, doIdemAs(h, "alice", http.MethodPost, "/orders", "k-u"), http.StatusCreated, `{"order":"secret-of-alice"}`)
	if n := consulted.Load(); n != 0 {
		t.Errorf("extractor consulted %d times for authenticated requests; want 0", n)
	}

	legacy := HTTPMiddleware(newLegacyMarkStore(), time.Hour, opt)(secretOrderHandler(calls))
	_ = doIdem(legacy, http.MethodPost, "/orders", "k-l")
	assertConflict(t, doIdem(legacy, http.MethodPost, "/orders", "k-l"), "duplicate idempotency key")
	if n := consulted.Load(); n != 0 {
		t.Errorf("extractor consulted %d times over a legacy store; want 0", n)
	}
}

// TestHTTPMiddleware_DeclaredBindingIsDistinctFromUserBinding checks
// the bindings with seeded records under the IDENTICAL store key the live
// request uses: a declared principal that spells a user ID never matches
// that user's record, and the other way round.
func TestHTTPMiddleware_DeclaredBindingIsDistinctFromUserBinding(t *testing.T) {
	fp := httpFingerprint(httptest.NewRequest(http.MethodPost, "/orders", nil))
	record := func(principal string) []byte {
		return replayRecord{V: replayRecordVersion, K: replayKindHTTP, P: principal, FP: fp, S: http.StatusCreated, B: []byte("secret-of-alice")}.encode()
	}
	declareAlice := WithReplayPrincipal(func(context.Context) (string, error) { return "alice", nil })
	never := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("handler ran over a completed key") })

	// Declared "alice" meets a record bound to the USER alice.
	store := NewMemoryStore()
	seedCompleted(t, store, clientKey{key: "k"}.storeKey(), record(httpPrincipal("alice")))
	assertNoLeak(t, doIdem(HTTPMiddleware(store, time.Hour, declareAlice)(never), http.MethodPost, "/orders", "k"), "secret-of-alice")

	// The user alice meets a record bound to the DECLARED principal alice.
	store = NewMemoryStore()
	seedCompleted(t, store, clientKey{user: "alice", key: "k"}.storeKey(), record(httpDeclaredPrincipal("alice")))
	assertNoLeak(t, doIdemAs(HTTPMiddleware(store, time.Hour, declareAlice)(never), "alice", http.MethodPost, "/orders", "k"), "secret-of-alice")

	if httpDeclaredPrincipal("alice") == httpPrincipal("alice") {
		t.Error("a declared principal and the user of the same name share a binding")
	}
}

// ctxPrincipalKey carries the principal a test extractor declares.
type ctxPrincipalKey struct{}

// ctxPrincipal is a test extractor that declares the principal stamped
// under ctxPrincipalKey (standing in for any verified identity).
func ctxPrincipal(ctx context.Context) (string, error) {
	p, _ := ctx.Value(ctxPrincipalKey{}).(string)
	return p, nil
}

// declaredCall runs one unary call through server with raw key key from
// the calling service caller (when non-empty), with principal stamped for
// ctxPrincipal (when non-empty). The request names who asked.
func declaredCall(server grpc.UnaryServerInterceptor, caller, principal, key, asker string, h grpc.UnaryHandler) (any, error) {
	ctx := context.Background()
	if caller != "" {
		ctx = intersvcauth.WithCallerContext(ctx, caller)
	}
	if principal != "" {
		ctx = context.WithValue(ctx, ctxPrincipalKey{}, principal)
	}
	ctx = metadata.NewIncomingContext(ctx, metadata.Pairs(GRPCMetadataKey, key))
	return server(ctx, wrapperspb.String(asker), &grpc.UnaryServerInfo{FullMethod: protoUpperMethod}, h)
}

// TestUnaryServerInterceptor_DeclaredPrincipalReplaysToItself: a
// caller that calls on its own behalf, declared with the opt-in, gets its
// lost-reply retry replayed with no scope token. The default keeps
// AlreadyExists.
func TestUnaryServerInterceptor_DeclaredPrincipalReplaysToItself(t *testing.T) {
	calls := map[string]int{}
	server := UnaryServerInterceptor(NewMemoryStore(), time.Hour, WithReplayPrincipal(callerPrincipal))
	first, err := declaredCall(server, "svc-a", "", "k-1", "svc-a", replyEcho(calls))
	if err != nil {
		t.Fatalf("first = %v", err)
	}
	replay, err := declaredCall(server, "svc-a", "", "k-1", "svc-a", replyEcho(calls))
	if err != nil || !proto.Equal(replay.(proto.Message), first.(proto.Message)) {
		t.Errorf("retry = %v, %v; want the replayed %v", replay, err, first)
	}
	if calls["svc-a"] != 1 {
		t.Errorf("handler calls = %v; want svc-a:1", calls)
	}

	off := UnaryServerInterceptor(NewMemoryStore(), time.Hour)
	_, _ = declaredCall(off, "svc-a", "", "k-1", "svc-a", replyEcho(map[string]int{}))
	resp, err := declaredCall(off, "svc-a", "", "k-1", "svc-a", replyEcho(map[string]int{}))
	assertGRPCNoLeak(t, resp, err)
}

// TestUnaryServerInterceptor_DeclaredPrincipalNeverCrossesPrincipals
// is the gRPC cross-principal negative. The calling service is part of
// the store key, so two declared principals share an entry when they come
// through one caller (or none): the second gets AlreadyExists, never the
// first one's reply.
func TestUnaryServerInterceptor_DeclaredPrincipalNeverCrossesPrincipals(t *testing.T) {
	for _, caller := range []string{"", "svc-a"} {
		t.Run("caller="+caller, func(t *testing.T) {
			calls := map[string]int{}
			server := UnaryServerInterceptor(NewMemoryStore(), time.Hour, WithReplayPrincipal(ctxPrincipal))
			if _, err := declaredCall(server, caller, "p-A", "shared", "p-A", replyEcho(calls)); err != nil {
				t.Fatalf("p-A first = %v", err)
			}
			resp, err := declaredCall(server, caller, "p-B", "shared", "p-B", replyEcho(calls))
			assertGRPCNoLeak(t, resp, err)
			resp, err = declaredCall(server, caller, "", "shared", "none", replyEcho(calls))
			assertGRPCNoLeak(t, resp, err)
			if calls["p-A"] != 1 || calls["p-B"] != 0 || calls["none"] != 0 {
				t.Errorf("handler calls = %v; want p-A:1 p-B:0 none:0", calls)
			}
			replay, err := declaredCall(server, caller, "p-A", "shared", "p-A", replyEcho(calls))
			if err != nil || !proto.Equal(replay.(proto.Message), wrapperspb.String("reply-for-p-A")) {
				t.Errorf("p-A retry = %v, %v; want its replayed reply", replay, err)
			}
		})
	}
}

// TestUnaryServerInterceptor_DeclaredPrincipalEmptyOrErrorIsUnbound:
// "" or an error declares no principal: the call is served once, its
// reply is not stored, and a same-key retry gets AlreadyExists.
func TestUnaryServerInterceptor_DeclaredPrincipalEmptyOrErrorIsUnbound(t *testing.T) {
	for name, fn := range map[string]func(context.Context) (string, error){
		"empty": func(context.Context) (string, error) { return "", nil },
		"error": func(context.Context) (string, error) { return "svc-a", errors.New("principal lookup failed") },
	} {
		t.Run(name, func(t *testing.T) {
			calls := map[string]int{}
			store := NewMemoryStore()
			server := UnaryServerInterceptor(store, time.Hour, WithReplayPrincipal(fn))
			if _, err := declaredCall(server, "svc-a", "", "k-1", "svc-a", replyEcho(calls)); err != nil {
				t.Fatalf("first = %v; want the call served", err)
			}
			resp, err := declaredCall(server, "svc-a", "", "k-1", "svc-a", replyEcho(calls))
			assertGRPCNoLeak(t, resp, err)
			if calls["svc-a"] != 1 {
				t.Errorf("handler calls = %v; want svc-a:1", calls)
			}
			res, err := store.Begin(context.Background(), clientKey{caller: "svc-a", key: "k-1"}.storeKey(), time.Hour)
			if err != nil || res.State != StateCompleted {
				t.Fatalf("Begin after the call = %+v, %v; want the completed record", res, err)
			}
			assertRecordsNoResponse(t, res.Result)
		})
	}
}

// TestUnaryServerInterceptor_DeclaredPrincipalPanicFailsClosed: a
// panicking extractor is not recovered; it reaches the outer
// RecoveryInterceptor before the store is touched, and the handler never
// runs.
func TestUnaryServerInterceptor_DeclaredPrincipalPanicFailsClosed(t *testing.T) {
	store := NewMemoryStore()
	server := UnaryServerInterceptor(store, time.Hour, WithReplayPrincipal(func(context.Context) (string, error) {
		panic("extractor bug")
	}))
	ran := false
	func() {
		defer func() {
			if rec := recover(); rec != "extractor bug" {
				t.Errorf("recovered %v; want the extractor's panic to propagate", rec)
			}
		}()
		_, _ = declaredCall(server, "svc-a", "", "k-1", "svc-a", func(context.Context, any) (any, error) {
			ran = true
			return wrapperspb.String("x"), nil
		})
	}()
	if ran {
		t.Error("handler ran after the extractor panicked")
	}
	if n := store.Len(); n != 0 {
		t.Errorf("store holds %d keys after the panic; want 0 (nothing leased or recorded)", n)
	}
}

// TestUnaryServerInterceptor_DeclaredPrincipalOnlyForUnboundCalls:
// a call already bound by a scope token, or carrying a server-authenticated
// user (bound to it with WithGRPCUserReplayBinding, unbound without), keeps
// that binding; the extractor is not consulted for it.
func TestUnaryServerInterceptor_DeclaredPrincipalOnlyForUnboundCalls(t *testing.T) {
	for name, extra := range map[string][]ServerOption{"default": nil, "user-binding": {WithGRPCUserReplayBinding()}} {
		t.Run(name, func(t *testing.T) {
			var consulted atomic.Int32
			opts := append([]ServerOption{WithReplayPrincipal(func(context.Context) (string, error) {
				consulted.Add(1)
				return "svc-a", nil
			})}, extra...)
			server := UnaryServerInterceptor(NewMemoryStore(), time.Hour, opts...)
			calls := map[string]int{}
			if _, err := serverUserCall(server, "svc-a", "", "tok", "k-t", "tok", replyEcho(calls)); err != nil {
				t.Fatal(err)
			}
			if _, err := serverUserCall(server, "svc-a", "alice", "", "k-u", "alice", replyEcho(calls)); err != nil {
				t.Fatal(err)
			}
			if n := consulted.Load(); n != 0 {
				t.Errorf("extractor consulted %d times for bound calls; want 0", n)
			}
		})
	}
}

// TestUnaryServerInterceptor_DeclaredBindingIsDistinct checks the
// gRPC bindings with seeded records under the IDENTICAL store key the live
// declared call uses: a declared principal that spells a user ID or a
// scope token never matches a record bound to that user or token.
func TestUnaryServerInterceptor_DeclaredBindingIsDistinct(t *testing.T) {
	reply, err := proto.Marshal(wrapperspb.String("secret-of-alice"))
	if err != nil {
		t.Fatal(err)
	}
	for name, bound := range map[string]string{
		"user":  grpcUserPrincipal("svc-a", "", "alice"),
		"token": grpcPrincipal("svc-a", "alice"),
	} {
		t.Run(name, func(t *testing.T) {
			store := NewMemoryStore()
			rec := replayRecord{V: replayRecordVersion, K: replayKindGRPC, P: bound, FP: grpcFingerprint(protoUpperMethod), T: "google.protobuf.StringValue", R: reply}
			seedCompleted(t, store, clientKey{caller: "svc-a", key: "k"}.storeKey(), rec.encode())
			server := UnaryServerInterceptor(store, time.Hour, WithReplayPrincipal(ctxPrincipal))
			ran := false
			resp, err := declaredCall(server, "svc-a", "alice", "k", "alice", func(context.Context, any) (any, error) {
				ran = true
				return wrapperspb.String("fresh"), nil
			})
			assertGRPCNoLeak(t, resp, err)
			if ran {
				t.Error("handler ran over a completed key")
			}
		})
	}
	if grpcDeclaredPrincipal("svc-a", "alice") == grpcUserPrincipal("svc-a", "", "alice") || grpcDeclaredPrincipal("svc-a", "alice") == grpcPrincipal("svc-a", "alice") {
		t.Error("a declared principal shares a binding with a user or a scope token")
	}
}

// TestUnaryServerInterceptor_DeclaredPrincipalPerMethodOverTheWire
// runs the documented per-method opt-in through a real gRPC server: the
// extractor names the caller only for one method (grpc.Method), so that
// method's retry is replayed, and the binding is the calling service a
// verifier stamped before the idempotency interceptor.
func TestUnaryServerInterceptor_DeclaredPrincipalPerMethodOverTheWire(t *testing.T) {
	const callerMD = "x-test-caller"
	perMethod := WithReplayPrincipal(func(ctx context.Context) (string, error) {
		if m, ok := grpc.Method(ctx); !ok || m != protoUpperMethod {
			return "", nil
		}
		return intersvcauth.CallerFromContext(ctx), nil
	})
	idem := UnaryServerInterceptor(NewMemoryStore(), time.Hour, perMethod)
	verifyThenIdem := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		if c := md.Get(callerMD); len(c) == 1 {
			ctx = intersvcauth.WithCallerContext(ctx, c[0])
		}
		return idem(ctx, req, info, h)
	}
	srv := &protoUpperServer{}
	conn := dialProtoUpper(t, srv, verifyThenIdem)
	call := func(caller string) (*wrapperspb.StringValue, metadata.MD, error) {
		ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(GRPCMetadataKey, "k-wire", callerMD, caller))
		var header metadata.MD
		reply := new(wrapperspb.StringValue)
		err := conn.Invoke(ctx, protoUpperMethod, wrapperspb.String("settle-"+caller), reply, grpc.Header(&header))
		return reply, header, err
	}
	if first, _, err := call("svc-a"); err != nil || first.GetValue() != "SETTLE-SVC-A" {
		t.Fatalf("first = %v, %v", first, err)
	}
	replay, header, err := call("svc-a")
	if err != nil || replay.GetValue() != "SETTLE-SVC-A" {
		t.Fatalf("retry = %v, %v; want the replayed SETTLE-SVC-A", replay, err)
	}
	if got := header.Get(GRPCReplayedMetadataKey); len(got) != 1 || got[0] != "true" {
		t.Errorf("replay header %s = %v, want [true]", GRPCReplayedMetadataKey, got)
	}
	if n := srv.calls.Load(); n != 1 {
		t.Errorf("handler calls = %d, want 1", n)
	}
}

// TestWithReplayPrincipal_NilPanics: a nil extractor is a wiring
// bug, reported when the option is built.
func TestWithReplayPrincipal_NilPanics(t *testing.T) {
	defer func() {
		if rec := recover(); rec == nil || !strings.Contains(rec.(string), "WithReplayPrincipal") {
			t.Errorf("recovered %v; want a WithReplayPrincipal panic", rec)
		}
	}()
	WithReplayPrincipal(nil)
}

// TestUnaryServerInterceptor_DeclaredPrincipalUserOnContextIsNotDeclared
// pins that a server-authenticated user is never given the declared
// binding, even when the extractor would name that user: bob (a user)
// never replays a record the declared principal wrote, whether the server
// binds users (WithGRPCUserReplayBinding) or leaves them unbound.
func TestUnaryServerInterceptor_DeclaredPrincipalUserOnContextIsNotDeclared(t *testing.T) {
	for name, extra := range map[string][]ServerOption{"default": nil, "user-binding": {WithGRPCUserReplayBinding()}} {
		t.Run(name, func(t *testing.T) {
			calls := map[string]int{}
			opts := append([]ServerOption{WithReplayPrincipal(func(context.Context) (string, error) { return "bob", nil })}, extra...)
			server := UnaryServerInterceptor(NewMemoryStore(), time.Hour, opts...)
			// The declared principal "bob" (no user on the context) records first.
			if _, err := declaredCall(server, "svc-a", "", "k", "declared-bob", replyEcho(calls)); err != nil {
				t.Fatal(err)
			}
			// The USER bob, same caller and key, meets that record.
			ctx := authn.WithUserID(intersvcauth.WithCallerContext(context.Background(), "svc-a"), "bob")
			ctx = metadata.NewIncomingContext(ctx, metadata.Pairs(GRPCMetadataKey, "k"))
			resp, err := server(ctx, wrapperspb.String("user-bob"), &grpc.UnaryServerInfo{FullMethod: protoUpperMethod}, replyEcho(calls))
			if st := status.Convert(err); st.Code() != codes.AlreadyExists || resp != nil {
				t.Errorf("user bob = %v, %v; want AlreadyExists and no reply", resp, err)
			}
		})
	}
}

// replay_test.go — #5614 (H1 follow-ups):
//
//   - budget headroom: principals that already hold live records cannot
//     together use the last perPrincipal share of the total, so a principal
//     with no live record still gets its first response recorded;
//   - WithReplayPrincipalErrorHook reports a failing replay-principal
//     extractor, once per failure, without changing what the request gets.

// --- budget headroom ------------------------------------------------------

// fillGreedy round-robins small charges over principals until a full round
// charges nothing, as N busy principals saturating the budget would.
func fillGreedy(b *replayBudget, principals []string, size int) {
	for {
		progressed := false
		for _, p := range principals {
			if b.reserve(p, size, time.Hour) != nil {
				progressed = true
			}
		}
		if !progressed {
			return
		}
	}
}

// TestReplayBudget_NewPrincipalIsNotStarvedByNExistingOnes is the
// N+1 case: total/perPrincipal = 4 principals that each keep charging
// until refused cannot use the whole total; the 5th principal's first
// charge, up to a full share, still fits.
func TestReplayBudget_NewPrincipalIsNotStarvedByNExistingOnes(t *testing.T) {
	t.Parallel()
	const total, share = 4000, 1000
	b := newReplayBudget(total, share, time.Now)
	fillGreedy(b, []string{"p0", "p1", "p2", "p3"}, 244) // 500 bytes with overhead

	if b.used > total-share {
		t.Fatalf("4 established principals hold %d of %d; want at most %d (one share kept free)", b.used, total, total-share)
	}
	// A new principal's first charge: a full share fits.
	c := b.reserve("late", share-replayChargeOverhead, time.Hour)
	if c == nil {
		t.Fatalf("the 5th principal's first charge was refused with %d of %d used", b.used, total)
		return
	}
	if b.used > total {
		t.Fatalf("used %d exceeds the total %d", b.used, total)
	}
	// It is still only one share: its second charge past perPrincipal and
	// anything past the total is refused.
	if b.reserve("late", 1, time.Hour) != nil {
		t.Error("the new principal exceeded its own share")
	}
	for _, p := range []string{"p0", "p1", "p2", "p3"} {
		if b.usage[p] != nil && b.usage[p].bytes > share {
			t.Errorf("%s holds %d, above its share %d", p, b.usage[p].bytes, share)
		}
	}
}

// TestReplayBudget_HeadroomRefillsOnExpiryAndIsPerShare: once the
// held-back share is used, the next newcomer waits for expiry like any
// other principal (the total stays a hard bound), and released bytes make
// the headroom available again.
func TestReplayBudget_HeadroomRefillsOnExpiryAndIsPerShare(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	b := newReplayBudget(2000, 1000, func() time.Time { return now })
	if b.reserve("a", 744, time.Minute) == nil { // 1000
		t.Fatal("a refused on an empty budget")
		return
	}
	// a is established: it may not take the held-back share.
	if b.reserve("a", 1, time.Minute) != nil {
		t.Error("a exceeded its share")
	}
	if b.reserve("b", 744, time.Minute) == nil { // newcomer uses the headroom
		t.Fatal("b (new principal) refused although a full share is free")
		return
	}
	if b.reserve("c", 1, time.Minute) != nil {
		t.Fatal("total exceeded")
	}
	now = now.Add(2 * time.Minute)
	if b.reserve("c", 744, time.Minute) == nil {
		t.Error("c refused after every record expired")
	}
}

// TestReplayBudget_NoHeadroomWhenTotalBelowTwoShares: a budget that
// cannot hold two shares keeps the earlier rule, so a lone principal
// can still use the whole of a total == perPrincipal budget.
func TestReplayBudget_NoHeadroomWhenTotalBelowTwoShares(t *testing.T) {
	t.Parallel()
	b := newReplayBudget(1000, 1000, time.Now)
	for i := range 4 {
		if b.reserve("solo", 244, time.Hour) == nil { // 500
			if i < 2 {
				t.Fatalf("charge %d of a lone principal refused with %d of 1000 used", i, b.used)
			}
		}
	}
	if b.used != 1000 {
		t.Errorf("lone principal holds %d, want the full 1000", b.used)
	}
	b = newReplayBudget(1500, 1000, time.Now)
	first, second := b.reserve("a", 244, time.Hour), b.reserve("a", 244, time.Hour)
	if first == nil || second == nil || b.used != 1000 {
		t.Errorf("total 1500 / share 1000: a lone principal should reach its full share, got %d", b.used)
	}
}

// TestReplayBudget_LimitForIsOverflowSafeAtTheInt64Edges: limitFor
// must not compute 2*perPrincipal, which wraps negative for
// perPrincipal >= 2^62, skips the no-headroom branch and leaves an
// established principal a limit of total - perPrincipal (0 for an
// "unbounded" MaxInt64 pair), so every second record was refused.
func TestReplayBudget_LimitForIsOverflowSafeAtTheInt64Edges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		total, per, wantLimit int64
	}{
		{math.MaxInt64, math.MaxInt64, math.MaxInt64},       // no room for two shares
		{1 << 62, 1 << 62, 1 << 62},                         // no room for two shares
		{math.MaxInt64, 1 << 62, math.MaxInt64},             // 2*per = 2^63 > total: no headroom
		{math.MaxInt64, 1 << 61, math.MaxInt64 - (1 << 61)}, // room for two shares: hold one back
		{1 << 62, 1 << 61, 1 << 61},                         // exactly two shares: hold one back
	} {
		t.Run(fmt.Sprintf("total=%d/per=%d", tc.total, tc.per), func(t *testing.T) {
			b := newReplayBudget(tc.total, tc.per, time.Now)
			if got := b.limitFor(0); got != tc.total {
				t.Errorf("limitFor(0) = %d; want the total %d for a new principal", got, tc.total)
			}
			if got := b.limitFor(1); got != tc.wantLimit {
				t.Errorf("limitFor(1) = %d; want %d", got, tc.wantLimit)
			}
			if b.reserve("alice", 100, time.Hour) == nil {
				t.Fatal("first charge refused")
				return
			}
			if b.reserve("alice", 100, time.Hour) == nil {
				t.Errorf("second charge refused with %d used (limitFor=%d)", b.used, b.limitFor(1))
			}
		})
	}
}

// TestHTTPMiddleware_UnboundedReplayBudgetKeepsReplaying is the
// end-to-end form: WithReplayBudget(MaxInt64, MaxInt64), meant as "no
// practical cap", must record every response, so alice's retry of her
// second request is replayed instead of answered 409.
func TestHTTPMiddleware_UnboundedReplayBudgetKeepsReplaying(t *testing.T) {
	frozenReplayBudget(t)
	h := HTTPMiddleware(NewMemoryStore(), time.Hour, WithReplayBudget(math.MaxInt64, math.MaxInt64))(http.HandlerFunc(kibBodyHandler))
	for _, k := range []string{"k1", "k2"} {
		if rec := doIdemAs(h, "alice", http.MethodPost, "/orders", k); rec.Code != http.StatusCreated {
			t.Fatalf("alice %s = %d", k, rec.Code)
		}
	}
	for _, k := range []string{"k1", "k2"} {
		if rec := doIdemAs(h, "alice", http.MethodPost, "/orders", k); rec.Code != http.StatusCreated || rec.Header().Get(HTTPReplayedHeader) != "true" {
			t.Errorf("alice retry %s = %d replayed=%q; want the replay", k, rec.Code, rec.Header().Get(HTTPReplayedHeader))
		}
	}
}

// TestHTTPMiddleware_NewUserRecordedWhenOthersFillTheBudget is the
// end-to-end N+1 negative: two users keep recording until the budget
// refuses; a third user's response is still recorded, replayed to that user
// only, and no user receives another's response.
func TestHTTPMiddleware_NewUserRecordedWhenOthersFillTheBudget(t *testing.T) {
	frozenReplayBudget(t)
	h := HTTPMiddleware(NewMemoryStore(), time.Hour, WithReplayBudget(8<<10, 4<<10))(http.HandlerFunc(kibBodyHandler))
	for _, k := range []string{"1", "2", "3"} {
		for _, u := range []string{"alice", "bob"} {
			if rec := doIdemAs(h, u, http.MethodPost, "/orders", u+"-"+k); rec.Code != http.StatusCreated {
				t.Fatalf("%s %s = %d", u, k, rec.Code)
			}
		}
	}
	if rec := doIdemAs(h, "carol", http.MethodPost, "/orders", "carol-1"); rec.Code != http.StatusCreated {
		t.Fatalf("carol = %d", rec.Code)
	}
	if rec := doIdemAs(h, "carol", http.MethodPost, "/orders", "carol-1"); rec.Header().Get(HTTPReplayedHeader) != "true" || rec.Code != http.StatusCreated {
		t.Errorf("carol's retry = %d replayed=%q; want her response replayed although alice and bob filled the budget", rec.Code, rec.Header().Get(HTTPReplayedHeader))
	}
	// Cross-principal negatives: alice and bob presenting carol's key run
	// their own request (their keys are user-scoped) and never receive hers.
	for _, u := range []string{"alice", "bob"} {
		rec := doIdemAs(h, u, http.MethodPost, "/orders", "carol-1")
		if rec.Header().Get(HTTPReplayedHeader) == "true" && rec.Body.String()[:6] == "carol:" {
			t.Errorf("%s received carol's recorded response", u)
		}
	}
	// And carol never receives alice's.
	if rec := doIdemAs(h, "carol", http.MethodPost, "/orders", "alice-1"); rec.Header().Get(HTTPReplayedHeader) == "true" {
		t.Errorf("carol was replayed a response for alice's key: %q", rec.Body.String())
	}
}

// --- extractor error hook --------------------------------------------------

type hookCall struct {
	err error
}

// recordingHook returns a hook and the calls it saw.
func recordingHook() (func(context.Context, error), *[]hookCall, *atomic.Int32) {
	var calls []hookCall
	var n atomic.Int32
	return func(_ context.Context, err error) {
		n.Add(1)
		calls = append(calls, hookCall{err: err})
	}, &calls, &n
}

var errBrokenExtractor = errors.New("principal lookup failed")

func TestHTTPMiddleware_ReplayPrincipalErrorHookCalledOncePerFailure(t *testing.T) {
	t.Parallel()
	hook, calls, n := recordingHook()
	failing := func(context.Context) (string, error) { return "svc-a", errBrokenExtractor }
	store := NewMemoryStore()
	h := asCaller("svc-a", HTTPMiddleware(store, time.Hour, WithReplayPrincipal(failing), WithReplayPrincipalErrorHook(hook))(secretForCaller(map[string]int{})))

	first := doIdem(h, http.MethodPost, "/internal/settle", "k-1")
	if first.Code != http.StatusCreated {
		t.Fatalf("first = %d; the failure must not change what the request gets", first.Code)
	}
	if n.Load() != 1 || !errors.Is((*calls)[0].err, errBrokenExtractor) {
		t.Fatalf("hook calls = %d (%v); want exactly one carrying the extractor's error", n.Load(), *calls)
	}
	// The retry is a request of its own: one more failure, one more call,
	// and still the fail-closed 409 with no leaked response.
	assertNoLeak(t, doIdem(h, http.MethodPost, "/internal/settle", "k-1"), "secret-of-svc-a")
	if n.Load() != 2 {
		t.Errorf("hook calls after the retry = %d, want 2", n.Load())
	}
}

func TestHTTPMiddleware_ReplayPrincipalErrorHookQuietWhenNoFailure(t *testing.T) {
	t.Parallel()
	hook, _, n := recordingHook()
	empty := func(context.Context) (string, error) { return "", nil }
	h := asCaller("svc-a", HTTPMiddleware(NewMemoryStore(), time.Hour, WithReplayPrincipal(empty), WithReplayPrincipalErrorHook(hook))(secretForCaller(map[string]int{})))
	_ = doIdem(h, http.MethodPost, "/internal/settle", "k-1")
	ok := HTTPMiddleware(NewMemoryStore(), time.Hour, WithReplayPrincipal(callerPrincipal), WithReplayPrincipalErrorHook(hook))(secretForCaller(map[string]int{}))
	_ = doIdem(asCaller("svc-a", ok), http.MethodPost, "/internal/settle", "k-2")
	// A request that has a user never consults the extractor.
	failing := func(context.Context) (string, error) { return "", errBrokenExtractor }
	withUser := HTTPMiddleware(NewMemoryStore(), time.Hour, WithReplayPrincipal(failing), WithReplayPrincipalErrorHook(hook))(http.HandlerFunc(kibBodyHandler))
	_ = doIdemAs(withUser, "alice", http.MethodPost, "/orders", "k-3")
	if n.Load() != 0 {
		t.Errorf("hook called %d time(s) with no extractor failure", n.Load())
	}
	// Without the extractor option the hook has nothing to report, and a
	// nil hook is the same as none.
	_ = doIdem(HTTPMiddleware(NewMemoryStore(), time.Hour, WithReplayPrincipalErrorHook(hook))(secretForCaller(map[string]int{})), http.MethodPost, "/x", "k-4")
	nilHook := HTTPMiddleware(NewMemoryStore(), time.Hour, WithReplayPrincipal(failing), WithReplayPrincipalErrorHook(nil))(secretForCaller(map[string]int{}))
	if rec := doIdem(nilHook, http.MethodPost, "/x", "k-5"); rec.Code != http.StatusCreated {
		t.Errorf("nil hook: %d", rec.Code)
	}
	if n.Load() != 0 {
		t.Errorf("hook called %d time(s) unexpectedly", n.Load())
	}
}

func TestUnaryServerInterceptor_ReplayPrincipalErrorHookCalledOncePerFailure(t *testing.T) {
	t.Parallel()
	hook, calls, n := recordingHook()
	failing := func(context.Context) (string, error) { return "svc-a", errBrokenExtractor }
	server := UnaryServerInterceptor(NewMemoryStore(), time.Hour, WithReplayPrincipal(failing), WithReplayPrincipalErrorHook(hook))
	var ran atomic.Int32
	h := func(context.Context, any) (any, error) { ran.Add(1); return wrapperspb.String("secret"), nil }

	if err := callerlessUnary(server, h, GRPCMetadataKey, "k-1"); err != nil {
		t.Fatalf("first = %v; the failure must not change what the call gets", err)
	}
	if n.Load() != 1 || !errors.Is((*calls)[0].err, errBrokenExtractor) {
		t.Fatalf("hook calls = %d (%v); want exactly one carrying the extractor's error", n.Load(), *calls)
	}
	if err := callerlessUnary(server, h, GRPCMetadataKey, "k-1"); status.Code(err) != codes.AlreadyExists || ran.Load() != 1 {
		t.Errorf("retry = %v (ran %d); want the fail-closed AlreadyExists and no re-run", err, ran.Load())
	}
	if n.Load() != 2 {
		t.Errorf("hook calls after the retry = %d, want 2", n.Load())
	}
}

func TestUnaryServerInterceptor_ReplayPrincipalErrorHookSkippedForBoundCalls(t *testing.T) {
	t.Parallel()
	hook, _, n := recordingHook()
	failing := func(context.Context) (string, error) { return "", errBrokenExtractor }
	server := UnaryServerInterceptor(NewMemoryStore(), time.Hour, WithReplayPrincipal(failing), WithReplayPrincipalErrorHook(hook))
	h := func(context.Context, any) (any, error) { return wrapperspb.String("ok"), nil }
	for i := range 2 {
		ctx := metadata.NewIncomingContext(authn.WithUserID(context.Background(), "u1"), metadata.Pairs(GRPCMetadataKey, fmt.Sprintf("k-%d", i)))
		if _, err := server(ctx, wrapperspb.String("x"), &grpc.UnaryServerInfo{FullMethod: protoUpperMethod}, h); err != nil {
			t.Fatal(err)
		}
	}
	if n.Load() != 0 {
		t.Errorf("hook called %d time(s) for calls bound to an authenticated user", n.Load())
	}
}

// replay_test.go — a completed request's
// response is replayed ONLY to the principal the record is bound to. A
// store key that is not scoped to an end user (an unauthenticated HTTP
// request, an auth check inside the wrapped handler, a gRPC call behind a
// fan-out peer that forwards no end-user scope token) is shared by every
// principal presenting the same raw key, so a completed duplicate there
// gets the earlier answer — 409 / codes.AlreadyExists — and never the
// first caller's response body.

// testUser is the end user the replay tests authenticate as, so that
// their store keys are principal-bound and a completed duplicate can be
// replayed.
const testUser = "u-test"

// asTestUser returns req authenticated as testUser.
func asTestUser(req *http.Request) *http.Request {
	return req.WithContext(authn.WithUserID(req.Context(), testUser))
}

// authOutside stamps testUser onto every request before next runs: the
// application's auth middleware wrapped OUTSIDE HTTPMiddleware, around the
// whole mux.
func authOutside(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, asTestUser(r))
	})
}

// doIdemAs is doIdem for a request authenticated as uid: the identity is
// stamped on the request context before HTTPMiddleware runs, exactly as
// an auth middleware wrapped OUTSIDE it does.
func doIdemAs(h http.Handler, uid, method, target, key string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	req.Header.Set(HTTPHeader, key)
	req = req.WithContext(authn.WithUserID(req.Context(), uid))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// doBound is doIdemAs for testUser.
func doBound(h http.Handler, method, target, key string) *httptest.ResponseRecorder {
	return doIdemAs(h, testUser, method, target, key)
}

// testUserHeader names the request header authInside reads its user from.
const testUserHeader = "X-Test-User"

// authInside stamps the user named by testUserHeader onto the request
// context, standing in for an auth check wired INSIDE HTTPMiddleware
// (around the handler only): the middleware itself never sees the user.
func authInside(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if uid := r.Header.Get(testUserHeader); uid != "" {
			r = r.WithContext(authn.WithUserID(r.Context(), uid))
		}
		next.ServeHTTP(w, r)
	})
}

// secretOrderHandler answers 201 with a body naming the request's user,
// counting its runs per user.
func secretOrderHandler(calls map[string]int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uid, _ := authn.UserIDFromContext(r.Context())
		calls[uid]++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"order":"secret-of-` + uid + `"}`))
	})
}

// assertNoLeak fails unless rec is the plain 409 duplicate answer that
// carries no part of the other principal's recorded response.
func assertNoLeak(t *testing.T, rec *httptest.ResponseRecorder, secret string) {
	t.Helper()
	assertConflict(t, rec, "duplicate idempotency key")
	if strings.Contains(rec.Body.String(), secret) {
		t.Errorf("409 body %q leaked the first principal's response %q", rec.Body.String(), secret)
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Errorf("409 carried a recorded header Location=%q", got)
	}
}

// TestHTTPMiddleware_UnauthenticatedCompletedDuplicateIsNotReplayed: two
// anonymous callers presenting the same key to the same endpoint share
// one store entry. The second must get the 409, never the first caller's
// response.
func TestHTTPMiddleware_UnauthenticatedCompletedDuplicateIsNotReplayed(t *testing.T) {
	calls := 0
	h := HTTPMiddleware(NewMemoryStore(), time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Location", "/orders/first")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("secret-of-first-caller"))
	}))
	if first := doIdem(h, http.MethodPost, "/orders", "k-anon"); first.Code != http.StatusCreated {
		t.Fatalf("first anonymous call = %d, want 201", first.Code)
	}
	assertNoLeak(t, doIdem(h, http.MethodPost, "/orders", "k-anon"), "secret-of-first-caller")
	if calls != 1 {
		t.Errorf("handler calls = %d, want 1 (the duplicate must not re-run)", calls)
	}
}

// TestHTTPMiddleware_AuthInsideMiddlewareCannotBindReplay: when the auth
// check runs inside the wrapped handler, HTTPMiddleware never sees the
// user, so the key is unscoped and two users share it. Bob presenting
// Alice's key must get the 409, not Alice's order.
func TestHTTPMiddleware_AuthInsideMiddlewareCannotBindReplay(t *testing.T) {
	calls := map[string]int{}
	h := HTTPMiddleware(NewMemoryStore(), time.Hour)(authInside(secretOrderHandler(calls)))
	as := func(uid string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/orders", nil)
		req.Header.Set(HTTPHeader, "shared-key")
		req.Header.Set(testUserHeader, uid)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if alice := as("alice"); alice.Code != http.StatusCreated || !strings.Contains(alice.Body.String(), "secret-of-alice") {
		t.Fatalf("alice first = %d %q, want her own 201", alice.Code, alice.Body.String())
	}
	assertNoLeak(t, as("bob"), "secret-of-alice")
	if calls["alice"] != 1 || calls["bob"] != 0 {
		t.Errorf("handler calls = %v, want alice:1 bob:0", calls)
	}
}

// TestHTTPMiddleware_BoundPrincipalReplaysOnlyToItself: with the user
// stamped outside the middleware, the same user's retry is replayed, and
// another user with the same raw key runs (and later replays) its own.
func TestHTTPMiddleware_BoundPrincipalReplaysOnlyToItself(t *testing.T) {
	calls := map[string]int{}
	h := HTTPMiddleware(NewMemoryStore(), time.Hour)(secretOrderHandler(calls))
	_ = doIdemAs(h, "alice", http.MethodPost, "/orders", "shared-key")
	assertReplayed(t, doIdemAs(h, "alice", http.MethodPost, "/orders", "shared-key"), http.StatusCreated, `{"order":"secret-of-alice"}`)
	bob := doIdemAs(h, "bob", http.MethodPost, "/orders", "shared-key")
	if bob.Code != http.StatusCreated || bob.Body.String() != `{"order":"secret-of-bob"}` || bob.Header().Get(HTTPReplayedHeader) != "" {
		t.Fatalf("bob = %d %q replayed=%q; want his own fresh 201", bob.Code, bob.Body.String(), bob.Header().Get(HTTPReplayedHeader))
	}
	assertReplayed(t, doIdemAs(h, "bob", http.MethodPost, "/orders", "shared-key"), http.StatusCreated, `{"order":"secret-of-bob"}`)
	if calls["alice"] != 1 || calls["bob"] != 1 {
		t.Errorf("handler calls = %v, want one per user", calls)
	}
}

// TestHTTPMiddleware_UnboundCompletionRecordsNoResponse: a request whose
// key is not principal-bound still completes the key (the handler never
// runs twice) but the store holds none of its response.
func TestHTTPMiddleware_UnboundCompletionRecordsNoResponse(t *testing.T) {
	store := NewMemoryStore()
	h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("secret-of-first-caller"))
	}))
	_ = doIdem(h, http.MethodPost, "/orders", "k-anon")
	res, err := store.Begin(context.Background(), clientKey{key: "k-anon"}.storeKey(), time.Hour)
	if err != nil || res.State != StateCompleted {
		t.Fatalf("Begin after the request = %+v, %v; want the completed record", res, err)
	}
	assertRecordsNoResponse(t, res.Result)
}

// assertRecordsNoResponse fails when a completion payload holds any part
// of a response: a body, headers, a gRPC reply or status message.
func assertRecordsNoResponse(t *testing.T, result []byte) {
	t.Helper()
	rec, ok := decodeReplayRecord(result)
	if !ok {
		return // nothing decodable: no response to leak
	}
	if len(rec.B) > 0 || len(rec.H) > 0 || len(rec.R) > 0 || rec.T != "" || rec.M != "" {
		t.Errorf("unbound completion stored a response: %+v", rec)
	}
}

// legacyHTTPRecordV1 is a completion payload exactly as be0a530d (the
// first replay commit) wrote it: version 1, no principal binding.
func legacyHTTPRecordV1(fp string) []byte {
	return []byte(`{"v":1,"k":"http","fp":"` + fp + `","s":201,"h":{"Content-Type":["application/json"]},"b":"eyJvcmRlciI6InNlY3JldC1vZi1hbGljZSJ9"}`)
}

// TestHTTPMiddleware_LegacyUnboundRecordIsNotReplayed: a record written
// before principal binding carries no binding, so even the request whose
// scoped key it sits under gets the 409, never the stored body.
func TestHTTPMiddleware_LegacyUnboundRecordIsNotReplayed(t *testing.T) {
	store := NewMemoryStore()
	req := httptest.NewRequest(http.MethodPost, "/orders", nil)
	seedCompleted(t, store, "alice\x00k-old", legacyHTTPRecordV1(httpFingerprint(req)))
	calls := 0
	h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
	assertNoLeak(t, doIdemAs(h, "alice", http.MethodPost, "/orders", "k-old"), "secret-of-alice")
	if calls != 0 {
		t.Errorf("handler ran %d times over a completed key; want 0", calls)
	}
}

// seedCompleted records key as completed with payload.
func seedCompleted(t *testing.T, s TwoPhaseStore, key string, payload []byte) {
	t.Helper()
	res, err := s.Begin(context.Background(), key, time.Hour)
	if err != nil || res.State != StateAcquired {
		t.Fatalf("seed Begin(%q) = %+v, %v", key, res, err)
	}
	if err := s.Complete(context.Background(), key, res.Token, payload, time.Hour); err != nil {
		t.Fatalf("seed Complete(%q): %v", key, err)
	}
}

// replyEcho is a unary handler that replies with "reply-for-<uid>" for the
// end user the CLIENT side authenticated, carried here in the request.
func replyEcho(calls map[string]int) grpc.UnaryHandler {
	return func(_ context.Context, req any) (any, error) {
		uid := req.(*wrapperspb.StringValue).GetValue()
		calls[uid]++
		return wrapperspb.String("reply-for-" + uid), nil
	}
}

// fanOutKey is the raw idempotency key every fanOutCall carries.
const fanOutKey = "pay-1"

// fanOutCall runs one A→B hop for end user uid with raw key fanOutKey:
// the client interceptor (with WithUserScopeKey when hmacKey is
// non-empty) builds the metadata, and the server interceptor sees it as
// incoming metadata from the authenticated calling service "svc-a".
func fanOutCall(t *testing.T, server grpc.UnaryServerInterceptor, hmacKey []byte, uid string, h grpc.UnaryHandler) (any, error) {
	t.Helper()
	cctx := authn.WithUserID(ContextWithIdempotencyKey(context.Background(), fanOutKey), uid)
	var opts []ClientOption
	if len(hmacKey) > 0 {
		opts = append(opts, WithUserScopeKey(hmacKey))
	}
	ci := &captureInvoker{}
	if err := GRPCUnaryClientInterceptor(opts...)(cctx, protoUpperMethod, nil, nil, nil, ci.invoke); err != nil {
		t.Fatalf("client interceptor: %v", err)
	}
	sctx := metadata.NewIncomingContext(intersvcauth.WithCallerContext(context.Background(), "svc-a"), ci.capturedMD)
	return server(sctx, wrapperspb.String(uid), &grpc.UnaryServerInfo{FullMethod: protoUpperMethod}, h)
}

// TestUnaryServerInterceptor_FanOutWithoutUserScopeIsNotReplayed is the
// scenario: peer svc-a forwards two end users' calls with the same
// raw key and no end-user scope token. The server's key is scoped to
// svc-a only, so Bob's call meets Alice's completed record. He must get
// AlreadyExists, never Alice's reply.
func TestUnaryServerInterceptor_FanOutWithoutUserScopeIsNotReplayed(t *testing.T) {
	calls := map[string]int{}
	server := UnaryServerInterceptor(NewMemoryStore(), time.Hour)
	if resp, err := fanOutCall(t, server, nil, "alice", replyEcho(calls)); err != nil || !proto.Equal(resp.(proto.Message), wrapperspb.String("reply-for-alice")) {
		t.Fatalf("alice first = %v, %v", resp, err)
	}
	resp, err := fanOutCall(t, server, nil, "bob", replyEcho(calls))
	if st := status.Convert(err); st.Code() != codes.AlreadyExists || st.Message() != "duplicate idempotency key" {
		t.Errorf("bob behind the same peer = %v; want AlreadyExists \"duplicate idempotency key\"", err)
	}
	if resp != nil {
		t.Errorf("bob received a reply %v; want none (it would be alice's)", resp)
	}
	// Alice's own retry is not bound either: AlreadyExists, as before replay existed.
	if _, err := fanOutCall(t, server, nil, "alice", replyEcho(calls)); status.Code(err) != codes.AlreadyExists {
		t.Errorf("alice retry without a scope token = %v; want AlreadyExists", err)
	}
	if calls["alice"] != 1 || calls["bob"] != 0 {
		t.Errorf("handler calls = %v, want alice:1 bob:0", calls)
	}
}

// TestUnaryServerInterceptor_FanOutWithUserScopeReplaysSamePrincipal: with
// WithUserScopeKey the scope is (svc-a, end user, key), so Alice's retry
// is replayed while Bob, same raw key, runs and replays his own.
func TestUnaryServerInterceptor_FanOutWithUserScopeReplaysSamePrincipal(t *testing.T) {
	calls := map[string]int{}
	server := UnaryServerInterceptor(NewMemoryStore(), time.Hour)
	for _, uid := range []string{"alice", "bob"} {
		first, err := fanOutCall(t, server, idemUserScopeHMACKey, uid, replyEcho(calls))
		if err != nil {
			t.Fatalf("%s first = %v", uid, err)
		}
		replay, err := fanOutCall(t, server, idemUserScopeHMACKey, uid, replyEcho(calls))
		if err != nil || !proto.Equal(replay.(proto.Message), first.(proto.Message)) {
			t.Errorf("%s retry = %v, %v; want the replayed %v", uid, replay, err, first)
		}
		if want := wrapperspb.String("reply-for-" + uid); !proto.Equal(first.(proto.Message), want) {
			t.Errorf("%s got %v, want %v", uid, first, want)
		}
	}
	if calls["alice"] != 1 || calls["bob"] != 1 {
		t.Errorf("handler calls = %v, want one per end user", calls)
	}
}

// TestUnaryServerInterceptor_UnboundCompletionRecordsNoReply: a call with
// no end-user scope token completes the key without storing its reply.
func TestUnaryServerInterceptor_UnboundCompletionRecordsNoReply(t *testing.T) {
	store := NewMemoryStore()
	server := UnaryServerInterceptor(store, time.Hour)
	if _, err := fanOutCall(t, server, nil, "alice", replyEcho(map[string]int{})); err != nil {
		t.Fatal(err)
	}
	res, err := store.Begin(context.Background(), clientKey{caller: "svc-a", key: fanOutKey}.storeKey(), time.Hour)
	if err != nil || res.State != StateCompleted {
		t.Fatalf("Begin after the call = %+v, %v; want the completed record", res, err)
	}
	assertRecordsNoResponse(t, res.Result)
}

// TestUnaryServerInterceptor_LegacyUnboundRecordIsNotReplayed: a gRPC
// record written before principal binding (no binding) under a scoped key
// answers AlreadyExists, never its stored reply.
func TestUnaryServerInterceptor_LegacyUnboundRecordIsNotReplayed(t *testing.T) {
	store := NewMemoryStore()
	token := deriveUserScopeToken(idemUserScopeHMACKey, "alice", fanOutKey)
	reply, err := proto.Marshal(wrapperspb.String("reply-for-alice"))
	if err != nil {
		t.Fatal(err)
	}
	legacy := replayRecord{V: 1, K: replayKindGRPC, FP: grpcFingerprint(protoUpperMethod), T: "google.protobuf.StringValue", R: reply}.encode()
	seedCompleted(t, store, "svc-a\x00"+fanOutKey+"\x00"+token, legacy)
	calls := map[string]int{}
	resp, err := fanOutCall(t, UnaryServerInterceptor(store, time.Hour), idemUserScopeHMACKey, "alice", replyEcho(calls))
	if status.Code(err) != codes.AlreadyExists || resp != nil {
		t.Errorf("retry over a legacy record = %v, %v; want AlreadyExists and no reply", resp, err)
	}
	if calls["alice"] != 0 {
		t.Errorf("handler ran %d times over a completed key; want 0", calls["alice"])
	}
}

// TestHTTPMiddleware_RecordBoundToAnotherPrincipalIsNotReplayed: the
// binding is compared, not just checked for presence. A record bound to
// mallory that sits under alice's store key answers alice with the 409.
func TestHTTPMiddleware_RecordBoundToAnotherPrincipalIsNotReplayed(t *testing.T) {
	store := NewMemoryStore()
	fp := httpFingerprint(httptest.NewRequest(http.MethodPost, "/orders", nil))
	seedCompleted(t, store, "alice\x00k-x", replayRecord{V: replayRecordVersion, K: replayKindHTTP, P: httpPrincipal("mallory"), FP: fp, S: http.StatusCreated, B: []byte("secret-of-mallory")}.encode())
	h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("handler ran over a completed key")
	}))
	assertNoLeak(t, doIdemAs(h, "alice", http.MethodPost, "/orders", "k-x"), "secret-of-mallory")
}

// TestUnaryServerInterceptor_RecordBoundToAnotherPrincipalIsNotReplayed:
// the gRPC binding covers the calling service as well as the end-user
// token, so a record bound to (svc-b, token) is not replayed to svc-a.
func TestUnaryServerInterceptor_RecordBoundToAnotherPrincipalIsNotReplayed(t *testing.T) {
	store := NewMemoryStore()
	token := deriveUserScopeToken(idemUserScopeHMACKey, "alice", fanOutKey)
	reply, err := proto.Marshal(wrapperspb.String("reply-for-svc-b"))
	if err != nil {
		t.Fatal(err)
	}
	rec := replayRecord{V: replayRecordVersion, K: replayKindGRPC, P: grpcPrincipal("svc-b", token), FP: grpcFingerprint(protoUpperMethod), T: "google.protobuf.StringValue", R: reply}
	seedCompleted(t, store, "svc-a\x00"+fanOutKey+"\x00"+token, rec.encode())
	calls := map[string]int{}
	resp, err := fanOutCall(t, UnaryServerInterceptor(store, time.Hour), idemUserScopeHMACKey, "alice", replyEcho(calls))
	if status.Code(err) != codes.AlreadyExists || resp != nil || calls["alice"] != 0 {
		t.Errorf("record bound to svc-b = %v, %v (calls=%v); want AlreadyExists, no reply, no run", resp, err, calls)
	}
}

// TestUnaryServerInterceptor_StoreKeyCollisionIsNotReplayed: before the
// framing change the store key joined its parts with NUL, so an unauthenticated call with
// raw key "svc-c" and scope token "k" landed on the same key as an UNBOUND
// call from caller svc-c with raw key "k", and be0a530d replayed the
// first call's reply to the second. The binding and the framed
// store key each stop that: the second call runs its own handler
// and gets its own reply, never alice's.
func TestUnaryServerInterceptor_StoreKeyCollisionIsNotReplayed(t *testing.T) {
	store := NewMemoryStore()
	server := UnaryServerInterceptor(store, time.Hour)
	info := &grpc.UnaryServerInfo{FullMethod: protoUpperMethod}
	calls := map[string]int{}
	bound := metadata.NewIncomingContext(context.Background(), metadata.Pairs(GRPCMetadataKey, "svc-c", GRPCUserScopeMetadataKey, "k"))
	if _, err := server(bound, wrapperspb.String("alice"), info, replyEcho(calls)); err != nil {
		t.Fatal(err)
	}
	unbound := metadata.NewIncomingContext(intersvcauth.WithCallerContext(context.Background(), "svc-c"), metadata.Pairs(GRPCMetadataKey, "k"))
	resp, err := server(unbound, wrapperspb.String("bob"), info, replyEcho(calls))
	if err != nil || resp.(*wrapperspb.StringValue).GetValue() != "reply-for-bob" {
		t.Errorf("formerly colliding unbound call = %v, %v; want its own reply", resp, err)
	}
	if calls["alice"] != 1 || calls["bob"] != 1 {
		t.Errorf("handler calls = %v, want alice:1 bob:1", calls)
	}
}
