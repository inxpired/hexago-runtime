package idempotency

// client_namespace_test.go — #5586: a key a CLIENT chooses (an HTTP
// Idempotency-Key header, gRPC idempotency-key metadata) must never land
// on a key an event consumer dedupes by. Before the fix the store had one
// flat namespace: an unauthenticated client that sent
// `Idempotency-Key: user.registered:u1` and got any non-transient answer
// (even a 401) completed the very key ConsumerWrap(EventNamePlusFn) uses
// for that event, so the consumer later skipped it as already processed;
// a request held open kept the key in flight and made every delivery
// retry later until JetStream's MaxDeliver ran out.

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

	"github.com/inxpired/hexago-runtime/eventbus"
	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// consumerRuns delivers fakeEvent{UserID: uid} through a ConsumerWrap on
// store (key "user.registered:<uid>") and reports how often the handler
// ran and what the wrap returned.
func consumerRuns(t *testing.T, store Store, uid string) (int32, error) {
	t.Helper()
	var ran atomic.Int32
	wrapped := ConsumerWrap(store, userKeyFn(), time.Hour, func(context.Context, eventbus.DomainEvent) error {
		ran.Add(1)
		return nil
	})
	err := wrapped(context.Background(), fakeEvent{UserID: uid})
	return ran.Load(), err
}

// postWithKey sends an unauthenticated POST carrying key through h.
func postWithKey(h http.Handler, key string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/webhook", nil)
	req.Header.Set(HTTPHeader, key)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHTTPMiddleware_RawKeyCannotCompleteAConsumerKey(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, 24*time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized) // a rejected request still completes its key
	}))
	postWithKey(mw, "user.registered:u1") // EventNamePlusFn's shape; passes isValidKey

	if ran, err := consumerRuns(t, store, "u1"); err != nil || ran != 1 {
		t.Fatalf("consumer handler ran %d time(s), err %v: a client's Idempotency-Key pre-completed the event's dedup key", ran, err)
	}
}

func TestHTTPMiddleware_HeldRequestCannotDeferAConsumerKey(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	release, started := make(chan struct{}), make(chan struct{})
	mw := HTTPMiddleware(store, 24*time.Hour)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(started)
		<-release
	}))
	done := make(chan struct{})
	go func() { postWithKey(mw, "user.registered:u2"); close(done) }()
	<-started
	defer func() { close(release); <-done }()

	ran, err := consumerRuns(t, store, "u2")
	if errors.Is(err, eventbus.ErrRetryLater) || ran != 1 {
		t.Fatalf("consumer ran %d time(s), err %v: a held HTTP request deferred an unrelated event (each deferral spends a JetStream delivery)", ran, err)
	}
}

// TestHTTPMiddleware_LegacyStoreAlsoPartitioned: a store without
// TwoPhaseStore (mark-before-run on both sides) is partitioned too.
func TestHTTPMiddleware_LegacyStoreAlsoPartitioned(t *testing.T) {
	t.Parallel()
	store := legacyFencedStore{inner: NewMemoryStore()}
	mw := HTTPMiddleware(store, 24*time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	postWithKey(mw, "user.registered:u3")
	if ran, err := consumerRuns(t, store, "u3"); err != nil || ran != 1 {
		t.Fatalf("consumer handler ran %d time(s), err %v on a mark-only store", ran, err)
	}
}

// callerlessUnary calls server with idempotency metadata pairs and no
// intersvc caller on the context.
func callerlessUnary(server grpc.UnaryServerInterceptor, h grpc.UnaryHandler, kv ...string) error {
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(kv...))
	_, err := server(ctx, wrapperspb.String("x"), &grpc.UnaryServerInfo{FullMethod: protoUpperMethod}, h)
	return err
}

func TestUnaryServerInterceptor_CallerlessKeyCannotCompleteAConsumerKey(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	server := UnaryServerInterceptor(store, 24*time.Hour)
	_ = callerlessUnary(server, func(context.Context, any) (any, error) {
		return nil, status.Error(codes.PermissionDenied, "no")
	}, GRPCMetadataKey, "user.registered:u4")

	if ran, err := consumerRuns(t, store, "u4"); err != nil || ran != 1 {
		t.Fatalf("consumer handler ran %d time(s), err %v: gRPC idempotency-key metadata pre-completed the event's dedup key", ran, err)
	}
}

// TestUnaryServerInterceptor_ScopeTokenCannotForgeANamedConsumerKey: with
// no caller, key+"\x00"+scope spelled any ConsumerWrapNamed key
// (name+"\x00"+key) from client metadata alone.
func TestUnaryServerInterceptor_ScopeTokenCannotForgeANamedConsumerKey(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	server := UnaryServerInterceptor(store, 24*time.Hour)
	_ = callerlessUnary(server, func(context.Context, any) (any, error) {
		return nil, status.Error(codes.InvalidArgument, "no")
	}, GRPCMetadataKey, "welcome-email", GRPCUserScopeMetadataKey, "user.registered:u5")

	var ran atomic.Int32
	wrapped := ConsumerWrapNamed("welcome-email", store, userKeyFn(), time.Hour, func(context.Context, eventbus.DomainEvent) error {
		ran.Add(1)
		return nil
	})
	if err := wrapped(context.Background(), fakeEvent{UserID: "u5"}); err != nil || ran.Load() != 1 {
		t.Fatalf("named consumer ran %d time(s), err %v: client metadata forged its dedup key", ran.Load(), err)
	}
}

func TestStreamServerInterceptor_CallerlessKeyCannotCompleteAConsumerKey(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	interceptor := StreamServerInterceptor(store, 24*time.Hour)
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(GRPCMetadataKey, "user.registered:u6"))
	_ = interceptor(nil, &fakeServerStream{ctx: ctx}, streamInfo, func(any, grpc.ServerStream) error { return nil })

	if ran, err := consumerRuns(t, store, "u6"); err != nil || ran != 1 {
		t.Fatalf("consumer handler ran %d time(s), err %v: a gRPC stream's key pre-completed the event's dedup key", ran, err)
	}
}

// --- Legacy records still dedupe across the upgrade ---------------------

// TestHTTPMiddleware_LegacyRecordsStillDedupe: under the old, untagged key
// of a user-scoped request, whatever a pre-#5586 build left still answers
// the duplicate and the handler does not run: a bound client replay record
// is replayed to its user, an unbound one gets the 409, and so do a
// payload-less record (every pre-#5430 build recorded client keys with a
// Mark) and an in-flight lease (a pre-upgrade replica mid-request). An
// UNAUTHENTICATED legacy key is not probed at all (#5588).
// TestBeginClientKey_PrincipalNamedLikeARegisteredConsumerIsNotProbed pins
// the one principal class that is not probed either.
func TestHTTPMiddleware_LegacyRecordsStillDedupe(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	var calls atomic.Int32
	h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))

	fp := httpFingerprint(httptest.NewRequest(http.MethodPost, "/orders", nil))
	bound := replayRecord{V: replayRecordVersion, K: replayKindHTTP, P: httpPrincipal("alice"), FP: fp, S: http.StatusCreated, B: []byte(`{"id":"o-1"}`)}
	seedCompleted(t, store, "alice\x00legacy-bound", bound.encode())
	rec := doIdemAs(h, "alice", http.MethodPost, "/orders", "legacy-bound")
	if rec.Code != http.StatusCreated || rec.Header().Get(HTTPReplayedHeader) != "true" || rec.Body.String() != `{"id":"o-1"}` {
		t.Errorf("legacy bound record: status %d replayed %q body %q; want its replay", rec.Code, rec.Header().Get(HTTPReplayedHeader), rec.Body.String())
	}
	unbound := replayRecord{V: replayRecordVersion, K: replayKindHTTP, FP: fp, S: http.StatusCreated, B: []byte(`{"id":"o-2"}`)}
	seedCompleted(t, store, "alice\x00legacy-unbound", unbound.encode())
	if rec := doIdemAs(h, "alice", http.MethodPost, "/orders", "legacy-unbound"); rec.Code != http.StatusConflict {
		t.Errorf("legacy unbound client record: status %d, want 409", rec.Code)
	}
	if _, err := store.Begin(context.Background(), "alice\x00legacy-flight", time.Minute); err != nil {
		t.Fatal(err)
		return
	}
	if rec := doIdemAs(h, "alice", http.MethodPost, "/orders", "legacy-flight"); rec.Code != http.StatusConflict {
		t.Errorf("legacy in-flight key: status %d, want 409", rec.Code)
	}
	seedCompleted(t, store, "alice\x00legacy-mark", nil)
	if rec := doIdemAs(h, "alice", http.MethodPost, "/orders", "legacy-mark"); rec.Code != http.StatusConflict {
		t.Errorf("legacy payload-less record: status %d, want 409", rec.Code)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("handler ran %d time(s) for keys recorded before the partition", got)
		return
	}

	// An anonymous legacy record is not probed (#5588).
	seedCompleted(t, store, "legacy-done", nil)
	if rec := postWithKey(h, "legacy-done"); rec.Code != http.StatusCreated || calls.Load() != 1 {
		t.Errorf("anonymous legacy key: status %d calls %d; want it to run once", rec.Code, calls.Load())
	}
	// A user key with nothing recorded under either shape runs, and the
	// legacy probe leaves nothing behind under the old key.
	if rec := doIdemAs(h, "alice", http.MethodPost, "/orders", "fresh"); rec.Code != http.StatusCreated || calls.Load() != 2 {
		t.Fatalf("fresh key: status %d, calls %d", rec.Code, calls.Load())
		return
	}
	if res, err := store.Begin(context.Background(), "alice\x00fresh", time.Minute); err != nil || res.State != StateAcquired {
		t.Fatalf("old-shape key after a fresh request = %+v, %v; the probe must not leave a lease or record behind", res, err)
	}
}

// TestUnaryServerInterceptor_LegacyRecordsStillDedupe is the gRPC twin: a
// caller-scoped legacy record still answers the duplicate (a bound gRPC
// record is replayed to its token; an HTTP record, a payload-less record,
// an in-flight lease, and any record on a stream get AlreadyExists); a
// caller-less key is not probed (#5588).
func TestUnaryServerInterceptor_LegacyRecordsStillDedupe(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	server := UnaryServerInterceptor(store, time.Hour)
	var calls atomic.Int32
	h := func(context.Context, any) (any, error) { calls.Add(1); return wrapperspb.String("fresh"), nil }
	asSvcA := func(kv ...string) context.Context {
		return metadata.NewIncomingContext(intersvcauth.WithCallerContext(context.Background(), "svc-a"), metadata.Pairs(kv...))
	}
	info := &grpc.UnaryServerInfo{FullMethod: protoUpperMethod}

	reply, err := proto.Marshal(wrapperspb.String("recorded"))
	if err != nil {
		t.Fatal(err)
		return
	}
	seedCompleted(t, store, "svc-a\x00legacy-grpc\x00tok", replayRecord{V: replayRecordVersion, K: replayKindGRPC, P: grpcPrincipal("svc-a", "tok"), FP: grpcFingerprint(protoUpperMethod), T: "google.protobuf.StringValue", R: reply}.encode())
	resp, err := server(asSvcA(GRPCMetadataKey, "legacy-grpc", GRPCUserScopeMetadataKey, "tok"), wrapperspb.String("x"), info, h)
	if err != nil || !proto.Equal(resp.(proto.Message), wrapperspb.String("recorded")) {
		t.Errorf("legacy bound gRPC record = %v, %v; want its replay", resp, err)
	}
	seedCompleted(t, store, "svc-a\x00legacy-http", replayRecord{V: replayRecordVersion, K: replayKindHTTP, FP: "x", S: http.StatusCreated}.encode())
	if _, err := server(asSvcA(GRPCMetadataKey, "legacy-http"), wrapperspb.String("x"), info, h); status.Code(err) != codes.AlreadyExists {
		t.Errorf("legacy HTTP client record over gRPC = %v, want AlreadyExists", err)
	}
	stream := StreamServerInterceptor(store, time.Hour)
	if err := stream(nil, &fakeServerStream{ctx: asSvcA(GRPCMetadataKey, "legacy-grpc", GRPCUserScopeMetadataKey, "tok")}, streamInfo, func(any, grpc.ServerStream) error { calls.Add(1); return nil }); status.Code(err) != codes.AlreadyExists {
		t.Errorf("legacy client record on a stream = %v, want AlreadyExists", err)
	}
	seedCompleted(t, store, "svc-a\x00legacy-mark", nil)
	if _, err := server(asSvcA(GRPCMetadataKey, "legacy-mark"), wrapperspb.String("x"), info, h); status.Code(err) != codes.AlreadyExists {
		t.Errorf("legacy payload-less caller-scoped key = %v, want AlreadyExists", err)
	}
	if _, err := store.Begin(context.Background(), "svc-a\x00legacy-grpc-flight", time.Minute); err != nil {
		t.Fatal(err)
		return
	}
	if _, err := server(asSvcA(GRPCMetadataKey, "legacy-grpc-flight"), wrapperspb.String("x"), info, h); status.Code(err) != codes.AlreadyExists {
		t.Errorf("legacy in-flight caller-scoped key = %v, want AlreadyExists", err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("handler ran %d time(s) for keys recorded before the partition", got)
		return
	}
	// Caller-less: no probe (#5588).
	seedCompleted(t, store, "legacy-anon", nil)
	if err := callerlessUnary(server, h, GRPCMetadataKey, "legacy-anon"); err != nil || calls.Load() != 1 {
		t.Errorf("caller-less legacy key = %v calls %d; want it to run once", err, calls.Load())
	}
}

// TestClientStoreKey_NeverEqualsAConsumerKey: the client namespace starts
// with a NUL byte. Neither consumer key builder can produce one — an
// EventNamePlusFn key starts with the event name, a ConsumerWrapNamed key
// with its non-empty, NUL-free name — and a client key cannot carry a NUL
// (isValidKey), so no client key reaches the bare namespace either.
func TestClientStoreKey_NeverEqualsAConsumerKey(t *testing.T) {
	t.Parallel()
	for _, k := range []clientKey{
		{key: "k"},
		{key: "user.registered:u1"},
		{user: "alice", key: "k"},
		{caller: "svc", key: "k", scope: "scope"},
		{key: "welcome-email", scope: "user.registered:u1"},
	} {
		sk := k.storeKey()
		if !strings.HasPrefix(sk, clientKeyNamespace) || sk == k.legacy() {
			t.Errorf("%+v.storeKey() = %q: not in the tagged namespace", k, sk)
		}
	}
	if k := userKeyFn()(context.Background(), fakeEvent{UserID: "u1"}); strings.HasPrefix(k, "\x00") {
		t.Errorf("EventNamePlusFn key %q starts with NUL", k)
	}
	if isValidKey("\x00x") {
		t.Error("isValidKey accepts a NUL: a client key could spell the tagged namespace itself")
	}
}
