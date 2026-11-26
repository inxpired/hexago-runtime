package idempotency

// replay_declared_principal_test.go — #5562: WithReplayPrincipal is the
// explicit opt-in that names the principal of a request with no end-user
// principal (an internal route a service calls on its own behalf), so a
// lost-response retry there is replayed instead of answered 409 /
// AlreadyExists. The default stays "no binding, no replay", and a replay
// still never crosses principals: the store key is unchanged, so a second
// declared principal presenting the same key meets the first one's record
// and gets the duplicate answer, never its response.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/inxpired/hexago-runtime/authn"
	"github.com/inxpired/hexago-runtime/intersvcauth"
)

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

// TestHTTPMiddleware_DeclaredPrincipalReplaysToItself_5562: with the
// opt-in, the verified caller's lost-response retry on an unauthenticated
// (service-to-service) route is replayed and the handler runs once. The
// same route without the option keeps the 409.
func TestHTTPMiddleware_DeclaredPrincipalReplaysToItself_5562(t *testing.T) {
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

// TestHTTPMiddleware_DeclaredPrincipalNeverCrossesPrincipals_5562 is the
// cross-principal negative: the HTTP store key of an unauthenticated
// request is the raw key, so svc-b presenting svc-a's key meets svc-a's
// record. It must get the plain 409 with none of svc-a's response, its
// handler must not run, and svc-a's retry is still replayed.
func TestHTTPMiddleware_DeclaredPrincipalNeverCrossesPrincipals_5562(t *testing.T) {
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

// TestHTTPMiddleware_DeclaredPrincipalEmptyOrErrorIsUnbound_5562: an
// extractor that returns "" or an error declares no principal. The
// request is still served once, its response is not stored, and a
// same-key retry gets the 409 (fail closed).
func TestHTTPMiddleware_DeclaredPrincipalEmptyOrErrorIsUnbound_5562(t *testing.T) {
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

// TestHTTPMiddleware_DeclaredPrincipalPanicFailsClosed_5562: a panicking
// extractor is not recovered. The panic reaches the outer recovery
// middleware before the store is touched: no lease, no record, and the
// handler never runs.
func TestHTTPMiddleware_DeclaredPrincipalPanicFailsClosed_5562(t *testing.T) {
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

// TestHTTPMiddleware_DeclaredPrincipalOnlyForUnboundRequests_5562: the
// extractor is consulted only for a request with no end-user principal
// and only over a TwoPhaseStore. An authenticated user's request keeps
// its user binding (and user-scoped key); a legacy store never replays.
func TestHTTPMiddleware_DeclaredPrincipalOnlyForUnboundRequests_5562(t *testing.T) {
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

// TestHTTPMiddleware_DeclaredBindingIsDistinctFromUserBinding_5562 checks
// the bindings with seeded records under the IDENTICAL store key the live
// request uses: a declared principal that spells a user ID never matches
// that user's record, and the other way round.
func TestHTTPMiddleware_DeclaredBindingIsDistinctFromUserBinding_5562(t *testing.T) {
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

// TestUnaryServerInterceptor_DeclaredPrincipalReplaysToItself_5562: a
// caller that calls on its own behalf, declared with the opt-in, gets its
// lost-reply retry replayed with no scope token. The default keeps
// AlreadyExists.
func TestUnaryServerInterceptor_DeclaredPrincipalReplaysToItself_5562(t *testing.T) {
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

// TestUnaryServerInterceptor_DeclaredPrincipalNeverCrossesPrincipals_5562
// is the gRPC cross-principal negative. The calling service is part of
// the store key, so two declared principals share an entry when they come
// through one caller (or none): the second gets AlreadyExists, never the
// first one's reply.
func TestUnaryServerInterceptor_DeclaredPrincipalNeverCrossesPrincipals_5562(t *testing.T) {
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

// TestUnaryServerInterceptor_DeclaredPrincipalEmptyOrErrorIsUnbound_5562:
// "" or an error declares no principal: the call is served once, its
// reply is not stored, and a same-key retry gets AlreadyExists.
func TestUnaryServerInterceptor_DeclaredPrincipalEmptyOrErrorIsUnbound_5562(t *testing.T) {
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

// TestUnaryServerInterceptor_DeclaredPrincipalPanicFailsClosed_5562: a
// panicking extractor is not recovered; it reaches the outer
// RecoveryInterceptor before the store is touched, and the handler never
// runs.
func TestUnaryServerInterceptor_DeclaredPrincipalPanicFailsClosed_5562(t *testing.T) {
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

// TestUnaryServerInterceptor_DeclaredPrincipalOnlyForUnboundCalls_5562:
// a call already bound by a scope token, or carrying a server-authenticated
// user (bound to it with WithGRPCUserReplayBinding, unbound without), keeps
// that binding; the extractor is not consulted for it.
func TestUnaryServerInterceptor_DeclaredPrincipalOnlyForUnboundCalls_5562(t *testing.T) {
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

// TestUnaryServerInterceptor_DeclaredBindingIsDistinct_5562 checks the
// gRPC bindings with seeded records under the IDENTICAL store key the live
// declared call uses: a declared principal that spells a user ID or a
// scope token never matches a record bound to that user or token.
func TestUnaryServerInterceptor_DeclaredBindingIsDistinct_5562(t *testing.T) {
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

// TestUnaryServerInterceptor_DeclaredPrincipalPerMethodOverTheWire_5562
// runs the documented per-method opt-in through a real gRPC server: the
// extractor names the caller only for one method (grpc.Method), so that
// method's retry is replayed, and the binding is the calling service a
// verifier stamped before the idempotency interceptor.
func TestUnaryServerInterceptor_DeclaredPrincipalPerMethodOverTheWire_5562(t *testing.T) {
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

// TestWithReplayPrincipal_NilPanics_5562: a nil extractor is a wiring
// bug, reported when the option is built.
func TestWithReplayPrincipal_NilPanics_5562(t *testing.T) {
	defer func() {
		if rec := recover(); rec == nil || !strings.Contains(rec.(string), "WithReplayPrincipal") {
			t.Errorf("recovered %v; want a WithReplayPrincipal panic", rec)
		}
	}()
	WithReplayPrincipal(nil)
}

// TestUnaryServerInterceptor_DeclaredPrincipalUserOnContextIsNotDeclared_5562
// pins that a server-authenticated user is never given the declared
// binding, even when the extractor would name that user: bob (a user)
// never replays a record the declared principal wrote, whether the server
// binds users (WithGRPCUserReplayBinding) or leaves them unbound.
func TestUnaryServerInterceptor_DeclaredPrincipalUserOnContextIsNotDeclared_5562(t *testing.T) {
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
