package redisstore_test

// redisstore_replay_test.go — the #5430 response replay over the Redis
// store: the shared store is what lets a retry that lands on ANOTHER
// replica get the first replica's recorded response, and Complete's
// detached context is what lets the record land after the client hung up.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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
	"github.com/inxpired/hexago-runtime/idempotency"
	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// TestStore_HTTPMiddleware_ReplaysAcrossReplicas: replica 1 serves the
// first request and the client cancels as soon as the 201 is written;
// the retry lands on replica 2 (same Redis) and gets the replay.
func TestStore_HTTPMiddleware_ReplaysAcrossReplicas(t *testing.T) {
	s, mr, _ := newTestStore(t)
	calls := 0
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"o-1"}`))
	})
	replica1 := idempotency.HTTPMiddleware(s, time.Hour)(handler)
	replica2 := idempotency.HTTPMiddleware(s, time.Hour)(handler)

	// Both requests are authenticated as alice (the auth middleware runs
	// outside HTTPMiddleware), so the record is bound to her (#5559).
	ctx, cancel := context.WithCancel(authn.WithUserID(context.Background(), "alice"))
	req := httptest.NewRequest(http.MethodPost, "/orders", nil).WithContext(ctx)
	req.Header.Set(idempotency.HTTPHeader, "k-redis")
	replica1.ServeHTTP(cancelOnWrite{ResponseWriter: httptest.NewRecorder(), cancel: cancel}, req)

	// Client keys live in the client namespace ("\x00client\x00", #5586),
	// each part tagged and length-framed (#5561): u<len>:<user> k<len>:<key>.
	if v, _ := mr.Get("idem:\x00client\x00u5:alicek7:k-redis"); !strings.HasPrefix(v, `C:{"v":1,"k":"http","p":"`) {
		t.Fatalf("stored value = %q; want a completed, principal-bound HTTP replay record", v)
	}
	retry := httptest.NewRequest(http.MethodPost, "/orders", nil)
	retry = retry.WithContext(authn.WithUserID(retry.Context(), "alice"))
	retry.Header.Set(idempotency.HTTPHeader, "k-redis")
	rec := httptest.NewRecorder()
	replica2.ServeHTTP(rec, retry)
	if rec.Code != http.StatusCreated || rec.Body.String() != `{"id":"o-1"}` || rec.Header().Get(idempotency.HTTPReplayedHeader) != "true" {
		t.Fatalf("retry on replica 2 = %d %q replayed=%q; want the replayed 201", rec.Code, rec.Body.String(), rec.Header().Get(idempotency.HTTPReplayedHeader))
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("replayed Content-Type = %q", got)
	}
	if calls != 1 {
		t.Errorf("handler calls = %d, want 1", calls)
	}
}

// cancelOnWrite cancels the request context once the body is written.
type cancelOnWrite struct {
	http.ResponseWriter
	cancel context.CancelFunc
}

func (c cancelOnWrite) Write(b []byte) (int, error) {
	n, err := c.ResponseWriter.Write(b)
	c.cancel()
	return n, err
}

// TestStore_HTTPMiddleware_LegacyValueAnswers409: a key a pre-#5116
// replica recorded with Mark ("1") under the pre-#5586 user-scoped shape
// reads as completed without a payload, so the new middleware answers 409
// and the handler does not run (upgrade and rolling-deploy interop,
// #5588). The probe leaves the old record as it was.
func TestStore_HTTPMiddleware_LegacyValueAnswers409(t *testing.T) {
	s, mr, _ := newTestStore(t)
	if first, err := s.Mark(context.Background(), "alice\x00k-old", time.Hour); err != nil || !first {
		t.Fatalf("seed Mark = %v, %v", first, err)
		return
	}
	calls := 0
	h := idempotency.HTTPMiddleware(s, time.Hour)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
	req := httptest.NewRequest(http.MethodPost, "/orders", nil)
	req.Header.Set(idempotency.HTTPHeader, "k-old")
	req = req.WithContext(authn.WithUserID(req.Context(), "alice"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || calls != 0 {
		t.Fatalf("legacy recording = %d (calls=%d); want 409 and no run", rec.Code, calls)
		return
	}
	if v, err := mr.Get("idem:alice\x00k-old"); err != nil || v != "1" {
		t.Errorf("legacy Mark after the request = %q, %v; the probe must leave it untouched", v, err)
	}
}

// TestStore_UnaryServerInterceptor_ReplaysReply: the gRPC replay over
// Redis returns the recorded protobuf reply to the principal-bound
// (end-user scope token carrying) retry.
func TestStore_UnaryServerInterceptor_ReplaysReply(t *testing.T) {
	s, _, _ := newTestStore(t)
	interceptor := idempotency.UnaryServerInterceptor(s, time.Hour)
	info := &grpc.UnaryServerInfo{FullMethod: "/svc.Orders/Create"}
	calls := 0
	h := func(context.Context, any) (any, error) { calls++; return wrapperspb.String("o-1"), nil }
	ctx := fanOutCtx("scope-token-of-alice")
	first, err := interceptor(ctx, wrapperspb.String("in"), info, h)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := interceptor(ctx, wrapperspb.String("in"), info, h)
	if err != nil || !proto.Equal(replay.(proto.Message), first.(proto.Message)) {
		t.Fatalf("retry = %v, %v; want the replayed %v", replay, err, first)
	}
	if calls != 1 {
		t.Errorf("handler calls = %d, want 1", calls)
	}
	other := &grpc.UnaryServerInfo{FullMethod: "/svc.Orders/Delete"}
	if _, err := interceptor(ctx, wrapperspb.String("in"), other, h); status.Code(err) != codes.AlreadyExists {
		t.Errorf("same key on another method = %v, want AlreadyExists", err)
	}
}

// TestStore_HTTPMiddleware_UnboundDuplicateNotReplayedAcrossReplicas
// (#5559): two anonymous callers present one key to two replicas. The
// key is not scoped to a user, so the second caller must get the 409 —
// never the first caller's response — and Redis must not hold that
// response at all.
func TestStore_HTTPMiddleware_UnboundDuplicateNotReplayedAcrossReplicas(t *testing.T) {
	s, mr, _ := newTestStore(t)
	calls := 0
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("secret-of-first-caller"))
	})
	replica1 := idempotency.HTTPMiddleware(s, time.Hour)(handler)
	replica2 := idempotency.HTTPMiddleware(s, time.Hour)(handler)
	post := func(h http.Handler) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/orders", nil)
		req.Header.Set(idempotency.HTTPHeader, "k-anon")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if first := post(replica1); first.Code != http.StatusCreated {
		t.Fatalf("first call = %d, want 201", first.Code)
	}
	// The body would be stored base64-encoded inside the JSON record.
	v, err := mr.Get("idem:\x00client\x00k6:k-anon") // the client namespace (#5586), framed (#5561)
	if err != nil || !strings.HasPrefix(v, "C:") {
		t.Fatalf("stored value = %q, %v; want a completed recording", v, err)
	}
	if strings.Contains(v, base64.StdEncoding.EncodeToString([]byte("secret-of-first-caller"))) {
		t.Errorf("Redis holds the unbound response: %q", v)
	}
	dup := post(replica2)
	if dup.Code != http.StatusConflict || strings.Contains(dup.Body.String(), "secret-of-first-caller") || dup.Header().Get(idempotency.HTTPReplayedHeader) != "" {
		t.Fatalf("second anonymous caller = %d %q replayed=%q; want the plain 409", dup.Code, dup.Body.String(), dup.Header().Get(idempotency.HTTPReplayedHeader))
	}
	if calls != 1 {
		t.Errorf("handler calls = %d, want 1", calls)
	}
}

// TestStore_HTTPMiddleware_LegacyUnboundRecordNotReplayed: a record the
// first #5430 build wrote (version 1, no principal binding) under a
// user-scoped key answers 409, never its stored body.
func TestStore_HTTPMiddleware_LegacyUnboundRecordNotReplayed(t *testing.T) {
	s, mr, _ := newTestStore(t)
	// The fingerprint of POST /orders with an empty query, as be0a530d
	// computed it (hex of the first 16 bytes of SHA-256).
	sum := sha256.Sum256([]byte("POST /orders?"))
	fp := hex.EncodeToString(sum[:16])
	if err := mr.Set("idem:alice\x00k-old", `C:{"v":1,"k":"http","fp":"`+fp+`","s":201,"b":"c2VjcmV0LW9mLWFsaWNl"}`); err != nil {
		t.Fatal(err)
	}
	calls := 0
	h := idempotency.HTTPMiddleware(s, time.Hour)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
	req := httptest.NewRequest(http.MethodPost, "/orders", nil)
	req.Header.Set(idempotency.HTTPHeader, "k-old")
	req = req.WithContext(authn.WithUserID(req.Context(), "alice"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), "secret-of-alice") || calls != 0 {
		t.Fatalf("legacy record = %d %q (calls=%d); want the plain 409 and no run", rec.Code, rec.Body.String(), calls)
	}
}

// fanOutCtx is the server-side context of a call forwarded by the
// authenticated peer "svc-a" with idempotency key "k-grpc" and, when
// scope is non-empty, an end-user scope token.
func fanOutCtx(scope string) context.Context {
	md := metadata.Pairs(idempotency.GRPCMetadataKey, "k-grpc")
	if scope != "" {
		md.Set(idempotency.GRPCUserScopeMetadataKey, scope)
	}
	return metadata.NewIncomingContext(intersvcauth.WithCallerContext(context.Background(), "svc-a"), md)
}

// TestStore_UnaryServerInterceptor_UnboundFanOutNotReplayed (#5559): two
// end users behind peer svc-a, same raw key, no end-user scope token. The
// second must get AlreadyExists, never the first one's reply.
func TestStore_UnaryServerInterceptor_UnboundFanOutNotReplayed(t *testing.T) {
	s, _, _ := newTestStore(t)
	interceptor := idempotency.UnaryServerInterceptor(s, time.Hour)
	info := &grpc.UnaryServerInfo{FullMethod: "/svc.Orders/Create"}
	calls := 0
	h := func(_ context.Context, req any) (any, error) {
		calls++
		return wrapperspb.String("reply-for-" + req.(*wrapperspb.StringValue).GetValue()), nil
	}
	if _, err := interceptor(fanOutCtx(""), wrapperspb.String("alice"), info, h); err != nil {
		t.Fatal(err)
	}
	resp, err := interceptor(fanOutCtx(""), wrapperspb.String("bob"), info, h)
	if status.Code(err) != codes.AlreadyExists || resp != nil {
		t.Fatalf("bob behind the same peer = %v, %v; want AlreadyExists and no reply", resp, err)
	}
	if calls != 1 {
		t.Errorf("handler calls = %d, want 1", calls)
	}
}

// TestStore_UnaryServerInterceptor_BoundFanOutReplaysSamePrincipal: with an
// end-user scope token each end user's retry is replayed its own reply.
func TestStore_UnaryServerInterceptor_BoundFanOutReplaysSamePrincipal(t *testing.T) {
	s, _, _ := newTestStore(t)
	interceptor := idempotency.UnaryServerInterceptor(s, time.Hour)
	info := &grpc.UnaryServerInfo{FullMethod: "/svc.Orders/Create"}
	calls := 0
	h := func(_ context.Context, req any) (any, error) {
		calls++
		return wrapperspb.String("reply-for-" + req.(*wrapperspb.StringValue).GetValue()), nil
	}
	for _, uid := range []string{"alice", "bob"} {
		ctx := fanOutCtx("scope-token-of-" + uid)
		if _, err := interceptor(ctx, wrapperspb.String(uid), info, h); err != nil {
			t.Fatalf("%s first = %v", uid, err)
		}
		replay, err := interceptor(ctx, wrapperspb.String("ignored"), info, h)
		if err != nil || !proto.Equal(replay.(proto.Message), wrapperspb.String("reply-for-"+uid)) {
			t.Errorf("%s retry = %v, %v; want the replayed reply-for-%s", uid, replay, err, uid)
		}
	}
	if calls != 2 {
		t.Errorf("handler calls = %d, want one per end user", calls)
	}
}
