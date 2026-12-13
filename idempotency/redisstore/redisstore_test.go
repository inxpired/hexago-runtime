package redisstore_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/inxpired/hexago-runtime/authn"
	"github.com/inxpired/hexago-runtime/eventbus"
	"github.com/inxpired/hexago-runtime/idempotency"
	"github.com/inxpired/hexago-runtime/idempotency/redisstore"
	"github.com/inxpired/hexago-runtime/intersvcauth"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// redisstore_test.go — the response replay over the Redis
// store: the shared store is what lets a retry that lands on ANOTHER
// replica get the first replica's recorded response, and Complete's
// detached context is what lets the record land after the client hung up.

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
	// outside HTTPMiddleware), so the record is bound to her.
	ctx, cancel := context.WithCancel(authn.WithUserID(context.Background(), "alice"))
	req := httptest.NewRequest(http.MethodPost, "/orders", nil).WithContext(ctx)
	req.Header.Set(idempotency.HTTPHeader, "k-redis")
	replica1.ServeHTTP(cancelOnWrite{ResponseWriter: httptest.NewRecorder(), cancel: cancel}, req)

	// Client keys live in the client namespace ("\x00client\x00"),
	// each part tagged and length-framed: u<len>:<user> k<len>:<key>.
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

// TestStore_HTTPMiddleware_LegacyValueAnswers409: a key an earlier
// replica recorded with Mark ("1") under the old user-scoped shape
// reads as completed without a payload, so the new middleware answers 409
// and the handler does not run (upgrade and rolling-deploy interop).
// The probe leaves the old record as it was.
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
// two anonymous callers present one key to two replicas. The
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
	v, err := mr.Get("idem:\x00client\x00k6:k-anon") // the client namespace, framed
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
// first build wrote (version 1, no principal binding) under a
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

// TestStore_UnaryServerInterceptor_UnboundFanOutNotReplayed: two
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

// Regression test (redisstore side): the redis-backed
// [idempotency.Releaser.Unmark] is a blind DEL-by-key with no ownership
// check, so a stale/late release call can clobber an ACTIVE recording
// held by a different logical holder. The design property under test:
// a non-owner UnmarkFenced call (one presenting a superseded fencing
// token) must NOT release an active mark held by a different, current
// holder -- mirrors the MemoryStore-side regression in
// idempotency_test.go, exercised here against a real Redis
// protocol (miniredis) to pin the Lua compare-and-delete script.

// TestStore_UnmarkFenced_StaleTokenDoesNotReleaseActiveMark reproduces
// the sequence: holder A marks a key with a short TTL; A's
// recording lapses while A is still in-flight; a legitimate retry --
// holder B -- marks the same key fresh and becomes the current holder;
// A's stale/late release (presenting A's now-superseded token) must be
// a no-op -- B's active mark must survive.
func TestStore_UnmarkFenced_StaleTokenDoesNotReleaseActiveMark(t *testing.T) {
	s, mr, _ := newTestStore(t)
	ctx := context.Background()

	firstA, tokenA, err := s.MarkFenced(ctx, "k1", 100*time.Millisecond)
	if err != nil {
		t.Fatalf("A's MarkFenced: %v", err)
	}
	if !firstA {
		t.Fatal("A's MarkFenced should report firstTime=true")
	}

	// A's recording lapses (TTL elapses) while A is still in-flight.
	mr.FastForward(time.Second)

	firstB, tokenB, err := s.MarkFenced(ctx, "k1", time.Hour)
	if err != nil {
		t.Fatalf("B's MarkFenced: %v", err)
	}
	if !firstB {
		t.Fatal("B's MarkFenced should report firstTime=true (A's recording had expired)")
	}
	if tokenA == tokenB {
		t.Fatal("A and B tokens must differ")
	}

	// A's stale/late release fires, presenting A's ORIGINAL (superseded)
	// token. Design property: this must be a no-op.
	if err := s.UnmarkFenced(ctx, "k1", tokenA); err != nil {
		t.Fatalf("A's stale UnmarkFenced: %v", err)
	}

	// Prove B's mark is STILL active in Redis.
	if !mr.Exists("idem:k1") {
		t.Fatal("A's stale UnmarkFenced deleted the Redis key outright -- B's active mark must survive")
	}
	firstThird, _, err := s.MarkFenced(ctx, "k1", time.Hour)
	if err != nil {
		t.Fatalf("third MarkFenced: %v", err)
	}
	if firstThird {
		t.Error("A's stale UnmarkFenced (superseded token) cleared B's active mark -- " +
			"issue #3989: fencing must reject a non-owner release")
	}

	// Sanity: B's OWN UnmarkFenced call (the correct, current token) DOES
	// release.
	if err := s.UnmarkFenced(ctx, "k1", tokenB); err != nil {
		t.Fatalf("B's UnmarkFenced: %v", err)
	}
	if mr.Exists("idem:k1") {
		t.Error("B's own UnmarkFenced (matching token) should have deleted the Redis key")
	}
}

// TestStore_UnmarkFenced_EmptyTokenNeverMatches asserts UnmarkFenced
// rejects an empty token before ever touching Redis -- it must not
// clobber a key whose value happens to be empty or match by accident.
func TestStore_UnmarkFenced_EmptyTokenNeverMatches(t *testing.T) {
	s, mr, _ := newTestStore(t)
	ctx := context.Background()

	if _, _, err := s.MarkFenced(ctx, "k1", time.Hour); err != nil {
		t.Fatalf("MarkFenced: %v", err)
	}
	if err := s.UnmarkFenced(ctx, "k1", ""); err != nil {
		t.Fatalf("UnmarkFenced with empty token: %v", err)
	}
	if !mr.Exists("idem:k1") {
		t.Error("UnmarkFenced(\"\") deleted the key; empty token must never match")
	}
}

// TestStore_UnmarkFenced_AbsentKeyIsNoOp mirrors the plain Unmark
// contract: releasing a key that was never marked is not an error.
func TestStore_UnmarkFenced_AbsentKeyIsNoOp(t *testing.T) {
	s, _, _ := newTestStore(t)
	if err := s.UnmarkFenced(context.Background(), "nonexistent", "some-token"); err != nil {
		t.Errorf("UnmarkFenced of absent key: got err %v, want nil (no-op)", err)
	}
}

// TestStore_SatisfiesFencer is the runtime sibling to the compile-time
// `var _ idempotency.Fencer = (*Store)(nil)` check in redisstore.go.
func TestStore_SatisfiesFencer(t *testing.T) {
	s, _, _ := newTestStore(t)

	var f idempotency.Fencer = s
	first, token, err := f.MarkFenced(context.Background(), "smoke", time.Hour)
	if err != nil {
		t.Fatalf("smoke MarkFenced via interface: %v", err)
	}
	if !first {
		t.Fatal("smoke MarkFenced via interface: got firstTime=false, want true")
	}
	if err := f.UnmarkFenced(context.Background(), "smoke", token); err != nil {
		t.Fatalf("smoke UnmarkFenced via interface: %v", err)
	}
}

// TestStore_MarkFenced_RespectsKeyPrefix verifies MarkFenced applies the
// configured key prefix, same as plain Mark.
func TestStore_MarkFenced_RespectsKeyPrefix(t *testing.T) {
	s, mr, _ := newTestStore(t, redisstore.WithKeyPrefix("tenant:"))

	if _, _, err := s.MarkFenced(context.Background(), "k1", time.Hour); err != nil {
		t.Fatalf("MarkFenced: %v", err)
	}
	if !mr.Exists("tenant:k1") {
		t.Errorf("expected tenant:k1 in miniredis; keys=%v", mr.Keys())
	}
}

// TestStore_MarkFenced_CtxCancelledReturnsErr mirrors Mark's
// cancellation contract: an already-cancelled ctx returns ctx.Err()
// without contacting Redis.
func TestStore_MarkFenced_CtxCancelledReturnsErr(t *testing.T) {
	s, mr, _ := newTestStore(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	first, token, err := s.MarkFenced(ctx, "k1", time.Hour)
	if err == nil {
		t.Error("MarkFenced with cancelled ctx: got err=nil, want non-nil")
	}
	if first {
		t.Error("MarkFenced with cancelled ctx: got firstTime=true; should not record on error path")
	}
	if token != "" {
		t.Errorf("MarkFenced with cancelled ctx: got token=%q, want empty", token)
	}
	if mr.Exists("idem:k1") {
		t.Error("cancelled-ctx MarkFenced wrote idem:k1 to Redis")
	}
}

// newTestStore wires a fresh miniredis + go-redis client + Store
// for one test. miniredis emulates Redis SET/GET/EXPIRE/NX
// semantics in-process — same pattern as eventbus's
// in-process NATS test server.
func newTestStore(t *testing.T, opts ...redisstore.Option) (*redisstore.Store, *miniredis.Miniredis, *redis.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return redisstore.New(rdb, opts...), mr, rdb
}

// TestStore_FirstCallReturnsTrue is the bedrock contract: a Mark
// on a never-seen key returns firstTime=true and the key now
// exists in Redis with the expected TTL.
func TestStore_FirstCallReturnsTrue(t *testing.T) {
	s, mr, _ := newTestStore(t)

	first, err := s.Mark(context.Background(), "k1", time.Hour)
	if err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if !first {
		t.Errorf("first Mark: got firstTime=false, want true")
	}

	// Default prefix "idem:" + key.
	if !mr.Exists("idem:k1") {
		t.Errorf("expected key idem:k1 in miniredis after first Mark; keys=%v", mr.Keys())
	}

	// TTL should match what we set (within miniredis's tick
	// resolution).
	got := mr.TTL("idem:k1")
	if got <= 0 || got > time.Hour {
		t.Errorf("TTL on idem:k1: got %v, want (0, 1h]", got)
	}
}

// TestStore_DuplicateWithinTTLReturnsFalse asserts the dedup
// contract: the second Mark on the same key within TTL returns
// firstTime=false and the original TTL is preserved (NX semantics
// — Redis must NOT overwrite the existing recording).
func TestStore_DuplicateWithinTTLReturnsFalse(t *testing.T) {
	s, mr, _ := newTestStore(t)

	if _, err := s.Mark(context.Background(), "k1", time.Hour); err != nil {
		t.Fatalf("first Mark: %v", err)
	}
	originalTTL := mr.TTL("idem:k1")

	// Advance simulated time slightly so we can observe TTL
	// preservation (NOT refreshed = the second Mark didn't
	// overwrite).
	mr.FastForward(5 * time.Minute)

	first, err := s.Mark(context.Background(), "k1", time.Hour)
	if err != nil {
		t.Fatalf("second Mark: %v", err)
	}
	if first {
		t.Errorf("second Mark within TTL: got firstTime=true, want false")
	}

	// Second Mark must NOT have refreshed the TTL — NX semantics
	// guarantee the original recording is preserved.
	currentTTL := mr.TTL("idem:k1")
	if currentTTL >= originalTTL {
		t.Errorf("TTL after duplicate Mark: got %v, want < original %v (NX should not refresh)", currentTTL, originalTTL)
	}
}

// TestStore_RefreshAfterExpiryReturnsTrue uses miniredis's
// FastForward to advance time past TTL; the same key then returns
// firstTime=true again. Recovery path for keys that genuinely
// refer to a new operation after the budget window passed.
func TestStore_RefreshAfterExpiryReturnsTrue(t *testing.T) {
	s, mr, _ := newTestStore(t)

	first, err := s.Mark(context.Background(), "k1", 100*time.Millisecond)
	if err != nil {
		t.Fatalf("first Mark: %v", err)
	}
	if !first {
		t.Fatal("first Mark should return firstTime=true")
	}

	// Advance well past TTL — miniredis honors EXPIRE under
	// FastForward.
	mr.FastForward(time.Second)

	first, err = s.Mark(context.Background(), "k1", 100*time.Millisecond)
	if err != nil {
		t.Fatalf("Mark after expiry: %v", err)
	}
	if !first {
		t.Errorf("Mark after TTL expiry: got firstTime=false, want true")
	}
}

// TestStore_DistinctKeysIndependent asserts that Mark on one key
// doesn't dedup another. Each unique key gets its own
// firstTime=true on first call.
func TestStore_DistinctKeysIndependent(t *testing.T) {
	s, _, _ := newTestStore(t)

	for _, k := range []string{"a", "b", "c"} {
		first, err := s.Mark(context.Background(), k, time.Hour)
		if err != nil {
			t.Fatalf("Mark(%q): %v", k, err)
		}
		if !first {
			t.Errorf("Mark(%q): got firstTime=false on first call", k)
		}
	}
}

// TestStore_KeyPrefixHonored sets a custom prefix via
// WithKeyPrefix and verifies the resulting Redis key uses it.
// Multi-tenant deployments rely on this for namespace isolation.
func TestStore_KeyPrefixHonored(t *testing.T) {
	s, mr, _ := newTestStore(t, redisstore.WithKeyPrefix("test:"))

	if _, err := s.Mark(context.Background(), "k1", time.Hour); err != nil {
		t.Fatalf("Mark: %v", err)
	}

	if !mr.Exists("test:k1") {
		t.Errorf("expected key test:k1 in miniredis; keys=%v", mr.Keys())
	}
	if mr.Exists("idem:k1") {
		t.Errorf("default prefix idem:k1 should NOT exist when WithKeyPrefix(\"test:\") used")
	}
}

// TestStore_ZeroTTLPersistsForever asserts ttl=0 means "no expiry":
// the key is set without EX, so subsequent Marks for the same key
// keep returning firstTime=false even after long simulated-time
// advance. Use case: bootstrap markers that should fire exactly
// once for the lifetime of the Redis instance.
func TestStore_ZeroTTLPersistsForever(t *testing.T) {
	s, mr, _ := newTestStore(t)

	first, err := s.Mark(context.Background(), "bootstrap", 0)
	if err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if !first {
		t.Fatal("first Mark should return firstTime=true")
	}

	// miniredis reports TTL of 0 (no expiry) for keys set without
	// EX. Confirm.
	if got := mr.TTL("idem:bootstrap"); got != 0 {
		t.Errorf("TTL on ttl=0 key: got %v, want 0 (no expiry)", got)
	}

	// Advance simulated time absurdly far. The key must still be
	// considered a duplicate.
	mr.FastForward(100 * 365 * 24 * time.Hour)

	first, err = s.Mark(context.Background(), "bootstrap", 0)
	if err != nil {
		t.Fatalf("Mark after long advance: %v", err)
	}
	if first {
		t.Errorf("Mark with ttl=0 should persist forever; got firstTime=true after 100yr")
	}
}

// TestStore_NegativeTTLTreatedAsZero pins the documented behavior
// that ttl<0 maps to "no expiry" (consistent with MemoryStore).
func TestStore_NegativeTTLTreatedAsZero(t *testing.T) {
	s, mr, _ := newTestStore(t)

	if _, err := s.Mark(context.Background(), "neg", -1*time.Second); err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if got := mr.TTL("idem:neg"); got != 0 {
		t.Errorf("TTL on negative-ttl key: got %v, want 0 (no expiry)", got)
	}
}

// TestStore_CtxCancelledReturnsErr asserts the cancellation
// contract: Mark called with an already-cancelled ctx returns
// ctx.Err() WITHOUT touching Redis. Verified by passing a
// stub-cancel-only client wrapper... actually simpler: pre-cancel
// the ctx, observe error, then prove no key was written.
func TestStore_CtxCancelledReturnsErr(t *testing.T) {
	s, mr, _ := newTestStore(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	first, err := s.Mark(ctx, "k1", time.Hour)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Mark with cancelled ctx: got err=%v, want context.Canceled", err)
	}
	if first {
		t.Errorf("Mark with cancelled ctx: got firstTime=true; should not record on error path")
	}

	// Confirm no key was set. The cancellation guard runs BEFORE
	// any Redis call.
	if mr.Exists("idem:k1") {
		t.Errorf("cancelled-ctx Mark wrote idem:k1 to Redis; should have skipped before contacting server")
	}

	// Sanity: a fresh ctx + same key sees firstTime=true.
	first, err = s.Mark(context.Background(), "k1", time.Hour)
	if err != nil {
		t.Fatalf("post-cancel Mark: %v", err)
	}
	if !first {
		t.Errorf("post-cancel Mark: got firstTime=false; cancellation should have skipped recording")
	}
}

// TestStore_RedisErrorSurfaces forces a Redis-side failure by
// closing the underlying client and verifies the error surfaces
// (Mark must not silently swallow it — fail-closed is the documented
// behavior).
func TestStore_RedisErrorSurfaces(t *testing.T) {
	s, _, rdb := newTestStore(t)

	// Close the client so the next call fails. miniredis can also
	// be closed instead, but closing the *redis.Client is more
	// deterministic across go-redis versions.
	if err := rdb.Close(); err != nil {
		t.Fatalf("close client: %v", err)
	}

	first, err := s.Mark(context.Background(), "k1", time.Hour)
	if err == nil {
		t.Errorf("Mark with closed client: got err=nil, want non-nil")
	}
	if first {
		t.Errorf("Mark with closed client: got firstTime=true; error path should not claim success")
	}
}

// TestStore_SatisfiesInterface is the runtime sibling to the
// compile-time `var _ idempotency.Store = (*Store)(nil)` in
// redisstore.go. Pins constructor's return type against the
// interface so a future signature change surfaces here as a smoke
// test that uses the interface method.
func TestStore_SatisfiesInterface(t *testing.T) {
	s, _, _ := newTestStore(t)

	var iface idempotency.Store = s
	first, err := iface.Mark(context.Background(), "smoke", time.Hour)
	if err != nil {
		t.Fatalf("smoke Mark via interface: %v", err)
	}
	if !first {
		t.Errorf("smoke Mark via interface: got firstTime=false, want true")
	}
}

// TestStore_SubSecondTTL_UsesPXNotRoundedEX is the regression test.
// The previous docstring incorrectly claimed that sub-second
// TTLs were rounded up to the nearest whole second via Redis EX. In
// go-redis v9, SetNX selects between EX (whole-second multiples ≥1s) and
// PX (millisecond precision) via its usePrecise heuristic:
// usePrecise(dur) = dur < time.Second || dur%time.Second != 0.
//
// This test verifies the ACTUAL behavior:
//  1. A 500ms TTL produces a ~500ms key — NOT rounded up to 1 second.
//  2. A non-whole-second TTL (e.g. 1500ms) also uses PX.
//  3. A whole-second TTL (e.g. 2s) uses EX and produces a ~2s key.
//
// miniredis records PX (millisecond) TTLs at millisecond resolution, so
// we can observe the sub-second value directly via mr.TTL.
func TestStore_SubSecondTTL_UsesPXNotRoundedEX(t *testing.T) {
	// Sub-second: 500ms → PX 500 → should be < 1s in miniredis.
	t.Run("500ms_stays_sub_second", func(t *testing.T) {
		s, mr, _ := newTestStore(t)
		if _, err := s.Mark(context.Background(), "k1", 500*time.Millisecond); err != nil {
			t.Fatalf("Mark: %v", err)
		}
		got := mr.TTL("idem:k1")
		if got <= 0 {
			t.Errorf("TTL = %v, want > 0 (must be set with some TTL)", got)
		}
		if got >= time.Second {
			t.Errorf("TTL = %v, want < 1s (go-redis v9 uses PX for sub-second, does NOT round up to EX)", got)
		}
	})

	// Non-whole-second: 1500ms → PX 1500 → should be between 1s and 2s.
	t.Run("1500ms_non_whole_second_uses_px", func(t *testing.T) {
		s, mr, _ := newTestStore(t)
		if _, err := s.Mark(context.Background(), "k1", 1500*time.Millisecond); err != nil {
			t.Fatalf("Mark: %v", err)
		}
		got := mr.TTL("idem:k1")
		if got <= time.Second || got > 2*time.Second {
			t.Errorf("TTL = %v, want (1s, 2s] (1500ms uses PX, not rounded to 2s EX)", got)
		}
	})

	// Whole second: 2s → EX 2 → should be ~2s.
	t.Run("2s_whole_second_uses_ex", func(t *testing.T) {
		s, mr, _ := newTestStore(t)
		if _, err := s.Mark(context.Background(), "k1", 2*time.Second); err != nil {
			t.Fatalf("Mark: %v", err)
		}
		got := mr.TTL("idem:k1")
		if got <= 0 || got > 2*time.Second {
			t.Errorf("TTL = %v, want (0s, 2s] (whole-second uses EX)", got)
		}
	})
}

// TestStore_Unmark_ReleasesKey pins the Releaser.Unmark contract:
// after Unmark, a subsequent Mark on the same key returns
// firstTime=true again (key removed from Redis).
func TestStore_Unmark_ReleasesKey(t *testing.T) {
	s, mr, _ := newTestStore(t)

	if _, err := s.Mark(context.Background(), "k1", time.Hour); err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if !mr.Exists("idem:k1") {
		t.Fatal("expected key to exist before Unmark")
	}

	if err := s.Unmark(context.Background(), "k1"); err != nil {
		t.Fatalf("Unmark: %v", err)
	}
	if mr.Exists("idem:k1") {
		t.Errorf("key idem:k1 must not exist after Unmark; keys=%v", mr.Keys())
	}

	// Re-Mark: must return firstTime=true.
	first, err := s.Mark(context.Background(), "k1", time.Hour)
	if err != nil {
		t.Fatalf("Mark after Unmark: %v", err)
	}
	if !first {
		t.Errorf("Mark after Unmark: got firstTime=false, want true")
	}
}

// TestStore_Unmark_AbsentKeyIsNoOp asserts that Unmark on a key
// that was never marked (or already expired) is not an error.
func TestStore_Unmark_AbsentKeyIsNoOp(t *testing.T) {
	s, _, _ := newTestStore(t)
	if err := s.Unmark(context.Background(), "nonexistent"); err != nil {
		t.Errorf("Unmark of absent key: got err %v, want nil (no-op)", err)
	}
}

// TestStore_Unmark_RespectsKeyPrefix verifies that Unmark applies
// the same prefix as Mark, so custom-prefixed stores correctly
// target the right Redis key.
func TestStore_Unmark_RespectsKeyPrefix(t *testing.T) {
	s, mr, _ := newTestStore(t, redisstore.WithKeyPrefix("tenant:"))

	if _, err := s.Mark(context.Background(), "k1", time.Hour); err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if !mr.Exists("tenant:k1") {
		t.Fatal("expected tenant:k1 to exist")
	}

	if err := s.Unmark(context.Background(), "k1"); err != nil {
		t.Fatalf("Unmark: %v", err)
	}
	if mr.Exists("tenant:k1") {
		t.Errorf("tenant:k1 must not exist after Unmark; keys=%v", mr.Keys())
	}
}

// TestStore_Unmark_CancelledCtxStillReleasesKey is the regression test
// for the bug where Unmark returned early on ctx.Err()!=nil, leaving
// the idempotency key marked for the full TTL. The fix scenario is the
// 5xx / deadline case: the handler ctx is already Done when Unmark is
// called from the transient-failure release path, but the key MUST still
// be released so the client's same-key retry within TTL re-executes
// the handler rather than receiving a spurious 409 / AlreadyExists.
//
// After the fix, Unmark uses a detached (background + timeout) ctx for
// the DEL, so the caller's cancelled ctx doesn't prevent the release.
// The method should return nil (not the caller's ctx error).
func TestStore_Unmark_CancelledCtxStillReleasesKey(t *testing.T) {
	s, mr, _ := newTestStore(t)
	if _, err := s.Mark(context.Background(), "k1", time.Hour); err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if !mr.Exists("idem:k1") {
		t.Fatal("key must exist before Unmark")
	}

	// Simulate a cancelled request ctx — the exact scenario that was broken.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := s.Unmark(ctx, "k1")
	// Unmark on a cancelled ctx must NOT fail — the release MUST happen.
	if err != nil {
		t.Errorf("Unmark with cancelled ctx: got err=%v, want nil (release must succeed)", err)
	}
	// The key must be gone — this is the whole point of the fix.
	if mr.Exists("idem:k1") {
		t.Errorf("key idem:k1 still exists after Unmark with cancelled ctx; release failed")
	}

	// Confirm re-Mark now returns firstTime=true (key is free for retry).
	first, err := s.Mark(context.Background(), "k1", time.Hour)
	if err != nil {
		t.Fatalf("re-Mark after cancelled-ctx Unmark: %v", err)
	}
	if !first {
		t.Errorf("re-Mark after cancelled-ctx Unmark: got firstTime=false, want true (key should be free)")
	}
}

// TestStore_SatisfiesReleaser is the runtime sibling to the
// compile-time var _ idempotency.Releaser = (*Store)(nil) check.
// Pins constructor's return type against the Releaser interface.
func TestStore_SatisfiesReleaser(t *testing.T) {
	s, _, _ := newTestStore(t)

	var rel idempotency.Releaser = s
	if _, err := s.Mark(context.Background(), "smoke", time.Hour); err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if err := rel.Unmark(context.Background(), "smoke"); err != nil {
		t.Fatalf("Unmark via Releaser interface: %v", err)
	}
}

// TestNew_NilClientPanics is the regression test.
// New(nil) previously stored a nil client without any guard; Mark and
// Unmark then panicked at the nil-interface method call site with an
// opaque runtime error. After the fix, New panics immediately with a
// descriptive message so operators learn about the misconfiguration at
// construction time — the point where they have a useful stack trace —
// rather than from a buried nil-deref inside middleware or an eventbus
// consumer.
func TestNew_NilClientPanics(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Error("New(nil) did not panic; want a panic with a descriptive message")
			return
		}
		msg, ok := r.(string)
		if !ok {
			t.Errorf("New(nil) panic value is not a string: %T %v", r, r)
			return
		}
		const want = "redisstore.New: client must not be nil"
		if msg != want {
			t.Errorf("New(nil) panic message = %q, want %q", msg, want)
		}
	}()
	redisstore.New(nil)
}

// redisstore_test.go — the Redis half of the TwoPhaseStore
// contract, against miniredis: the L:/C: encoding, the atomic
// Lua compare-and-set/delete, and rolling-deploy interop with legacy
// Mark / MarkFenced values.

func TestStore_TwoPhase_LeaseInFlightCompleteCompleted(t *testing.T) {
	s, mr, _ := newTestStore(t)
	ctx := context.Background()

	res, err := s.Begin(ctx, "k", time.Minute)
	if err != nil || res.State != idempotency.StateAcquired || res.Token == "" {
		t.Fatalf("Begin = %+v, %v; want acquired with a token", res, err)
	}
	raw, _ := mr.Get("idem:k")
	if raw != "L:"+res.Token {
		t.Fatalf("stored value = %q, want the L:<token> lease encoding", raw)
	}
	if ttl := mr.TTL("idem:k"); ttl <= 0 || ttl > time.Minute {
		t.Fatalf("lease TTL = %s, want (0, 1m]", ttl)
	}

	dup, err := s.Begin(ctx, "k", time.Minute)
	if err != nil || dup.State != idempotency.StateInFlight || dup.RetryAfter <= 0 {
		t.Fatalf("Begin during lease = %+v, %v; want in-flight with RetryAfter > 0", dup, err)
	}

	if err := s.Complete(ctx, "k", res.Token, []byte("resp"), time.Hour); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if raw, _ := mr.Get("idem:k"); raw != "C:resp" {
		t.Fatalf("stored value after Complete = %q, want C:resp", raw)
	}
	if ttl := mr.TTL("idem:k"); ttl <= time.Minute || ttl > time.Hour {
		t.Fatalf("completed TTL = %s, want the dedup ttl (1h)", ttl)
	}
	done, err := s.Begin(ctx, "k", time.Minute)
	if err != nil || done.State != idempotency.StateCompleted || string(done.Result) != "resp" {
		t.Fatalf("Begin after Complete = %+v, %v; want completed with the payload", done, err)
	}
}

func TestStore_TwoPhase_StaleHolderLosesAfterReacquire(t *testing.T) {
	s, mr, _ := newTestStore(t)
	ctx := context.Background()

	first, _ := s.Begin(ctx, "k", time.Second)
	mr.FastForward(2 * time.Second) // lease expired, holder presumed dead
	second, err := s.Begin(ctx, "k", time.Second)
	if err != nil || second.State != idempotency.StateAcquired {
		t.Fatalf("Begin after expiry = %+v, %v; want acquired", second, err)
	}
	if err := s.Abort(ctx, "k", first.Token); err != nil {
		t.Fatalf("stale Abort: %v", err)
	}
	if raw, _ := mr.Get("idem:k"); raw != "L:"+second.Token {
		t.Fatalf("a stale Abort removed the new holder's lease (value %q)", raw)
	}
	if err := s.Complete(ctx, "k", first.Token, nil, time.Hour); !errors.Is(err, idempotency.ErrLeaseLost) {
		t.Fatalf("stale Complete = %v, want ErrLeaseLost", err)
	}
	if err := s.Abort(ctx, "k", second.Token); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	if mr.Exists("idem:k") {
		t.Fatal("the holder's Abort left the lease behind")
	}
}

func TestStore_TwoPhase_CompleteAbsentKeyAndEmptyAbort(t *testing.T) {
	s, mr, _ := newTestStore(t)
	ctx := context.Background()

	res, _ := s.Begin(ctx, "k", time.Second)
	mr.FastForward(2 * time.Second)
	if err := s.Complete(ctx, "k", res.Token, nil, 0); err != nil {
		t.Fatalf("Complete of an expired, un-reacquired lease = %v; want success", err)
	}
	if raw, _ := mr.Get("idem:k"); raw != "C:" {
		t.Fatalf("value = %q, want C: (completed, no payload)", raw)
	}
	if ttl := mr.TTL("idem:k"); ttl != 0 {
		t.Fatalf("ttl=0 Complete set an expiry %s", ttl)
	}
	if got, _ := s.Begin(ctx, "k", time.Second); got.State != idempotency.StateCompleted || got.Result != nil {
		t.Fatalf("Begin = %+v, want completed with nil Result", got)
	}
	if err := s.Abort(ctx, "k", ""); err != nil {
		t.Fatalf("empty-token Abort: %v", err)
	}
	if !mr.Exists("idem:k") {
		t.Fatal("an empty-token Abort deleted the key")
	}
}

func TestStore_TwoPhase_LegacyValuesReadAsCompletedAndLegacyMarkSeesNewValues(t *testing.T) {
	s, mr, _ := newTestStore(t)
	ctx := context.Background()

	// An old replica's plain Mark ("1") and fenced mark (raw 32-hex token).
	if _, err := s.Mark(ctx, "plain", time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.MarkFenced(ctx, "fenced", time.Hour); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"plain", "fenced"} {
		res, err := s.Begin(ctx, key, time.Minute)
		if err != nil || res.State != idempotency.StateCompleted || res.Result != nil {
			t.Fatalf("Begin over legacy %q = %+v, %v; want completed with nil Result", key, res, err)
		}
	}

	// An old replica's Mark against a new lease / completed value.
	lease, _ := s.Begin(ctx, "new", time.Minute)
	if first, err := s.Mark(ctx, "new", time.Hour); err != nil || first {
		t.Fatalf("legacy Mark over an L: value = %v, %v; want firstTime=false", first, err)
	}
	if err := s.Complete(ctx, "new", lease.Token, nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	if first, err := s.Mark(ctx, "new", time.Hour); err != nil || first {
		t.Fatalf("legacy Mark over a C: value = %v, %v; want firstTime=false", first, err)
	}
	if v, _ := mr.Get("idem:new"); !strings.HasPrefix(v, "C:") {
		t.Fatalf("legacy Mark overwrote the completed value: %q", v)
	}
}

func TestStore_TwoPhase_SubMillisecondLeaseStillExpires(t *testing.T) {
	s, mr, _ := newTestStore(t)
	if _, err := s.Begin(context.Background(), "k", 100*time.Microsecond); err != nil {
		t.Fatal(err)
	}
	if ttl := mr.TTL("idem:k"); ttl <= 0 {
		t.Fatalf("a positive sub-millisecond lease was stored without expiry (ttl %s)", ttl)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Begin(ctx, "other", time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("Begin on a cancelled ctx = %v, want context.Canceled", err)
	}
}

type twoPhaseEvent struct{}

func (twoPhaseEvent) EventName() string     { return "user.registered" }
func (twoPhaseEvent) OccurredAt() time.Time { return time.Time{} }

// TestStore_TwoPhase_ConsumerWrapDefersThenRuns drives ConsumerWrap over
// the Redis store: the shared store is what makes another replica's
// in-flight lease visible, so a redelivery during it is deferred (not
// acked as done) and runs once the lease is gone.
func TestStore_TwoPhase_ConsumerWrapDefersThenRuns(t *testing.T) {
	s, mr, _ := newTestStore(t)
	const key = "user.registered:u1"
	if _, err := s.Begin(context.Background(), key, time.Second); err != nil {
		t.Fatal(err)
	}
	calls := 0
	wrapped := idempotency.ConsumerWrap(s,
		func(context.Context, eventbus.DomainEvent) string { return key },
		time.Hour,
		func(context.Context, eventbus.DomainEvent) error { calls++; return nil },
		idempotency.WithInFlightLease(time.Second),
	)
	if err := wrapped(context.Background(), twoPhaseEvent{}); !errors.Is(err, eventbus.ErrRetryLater) {
		t.Fatalf("delivery during another replica's lease = %v; want eventbus.ErrRetryLater", err)
	}
	mr.FastForward(2 * time.Second)
	if err := wrapped(context.Background(), twoPhaseEvent{}); err != nil {
		t.Fatalf("delivery after the lease expired = %v", err)
	}
	if err := wrapped(context.Background(), twoPhaseEvent{}); err != nil {
		t.Fatalf("delivery after completion = %v", err)
	}
	if calls != 1 {
		t.Fatalf("handler ran %d times, want 1", calls)
	}
	if v, _ := mr.Get("idem:" + key); !strings.HasPrefix(v, "C:") {
		t.Fatalf("stored value %q, want a completed C: record", v)
	}
}
