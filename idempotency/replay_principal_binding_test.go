package idempotency

// replay_principal_binding_test.go — #5559: a completed request's
// response is replayed ONLY to the principal the record is bound to. A
// store key that is not scoped to an end user (an unauthenticated HTTP
// request, an auth check inside the wrapped handler, a gRPC call behind a
// fan-out peer that forwards no end-user scope token) is shared by every
// principal presenting the same raw key, so a completed duplicate there
// gets the pre-#5430 answer — 409 / codes.AlreadyExists — and never the
// first caller's response body.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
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

// testUser is the end user the replay tests authenticate as, so that
// their store keys are principal-bound and a completed duplicate can be
// replayed (#5559).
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
// response (#5559).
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
// Alice's key must get the 409, not Alice's order (#5559).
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
// first #5430 commit) wrote it: version 1, no principal binding.
func legacyHTTPRecordV1(fp string) []byte {
	return []byte(`{"v":1,"k":"http","fp":"` + fp + `","s":201,"h":{"Content-Type":["application/json"]},"b":"eyJvcmRlciI6InNlY3JldC1vZi1hbGljZSJ9"}`)
}

// TestHTTPMiddleware_LegacyUnboundRecordIsNotReplayed: a record written
// before #5559 carries no principal binding, so even the request whose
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
// #5559 scenario: peer svc-a forwards two end users' calls with the same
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
	// Alice's own retry is not bound either: AlreadyExists, as before #5430.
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
// record written before #5559 (no principal binding) under a scoped key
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

// TestUnaryServerInterceptor_StoreKeyCollisionIsNotReplayed: before #5561
// the store key joined its parts with NUL, so an unauthenticated call with
// raw key "svc-c" and scope token "k" landed on the same key as an UNBOUND
// call from caller svc-c with raw key "k", and be0a530d replayed the
// first call's reply to the second. The binding (#5559) and the framed
// store key (#5561) each stop that: the second call runs its own handler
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
