package idempotency

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/inxpired/hexago-runtime/authn"
	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// ---------------------------------------------------------------------------
// gRPC idempotency scoping is per-calling-service, not per-end-user,
// behind a fan-out hop.
//
// The server interceptors scoped the store key only by the CALLING SERVICE
// (intersvcauth.CallerFromContext), which is constant across every end-user
// that service fans out. Two distinct end-users X and Y whose requests carry
// the same raw Idempotency-Key behind a shared peer A therefore collided at
// B: whichever Marked first won and B returned AlreadyExists for the other,
// silently dropping a legitimate distinct request. The fix threads an OPT-IN,
// non-reversible end-user scope token (HMAC of uid+rawKey) across the hop so
// the server scope becomes (caller-service, end-user-derivation, key).
// ---------------------------------------------------------------------------

// idemUserScopeHMACKey is a fixed per-deployment keying secret for the tests.
// Length is irrelevant to HMAC correctness; only >0 activates the feature.
var idemUserScopeHMACKey = []byte("test-per-deployment-hmac-secret-0123456789")

// runClientThenServerUnary simulates a full A→B unary hop: it runs the client
// interceptor for (uid, key) under hmacKey to build the outbound metadata,
// converts that outgoing metadata into the server's INBOUND context tagged
// with caller, and invokes the server interceptor (which closes over its own
// store). It returns the server interceptor's error (nil = handler ran;
// codes.AlreadyExists = deduped). An empty hmacKey omits the WithUserScopeKey
// option (simulating an un-upgraded client); an empty uid omits the
// authenticated end-user.
func runClientThenServerUnary(t *testing.T, hmacKey []byte, caller, uid, key string, server grpc.UnaryServerInterceptor, handler grpc.UnaryHandler) error {
	t.Helper()
	cctx := ContextWithIdempotencyKey(context.Background(), key)
	if uid != "" {
		cctx = authn.WithUserID(cctx, uid)
	}
	var clientOpts []ClientOption
	if len(hmacKey) > 0 {
		clientOpts = append(clientOpts, WithUserScopeKey(hmacKey))
	}
	ci := &captureInvoker{}
	client := GRPCUnaryClientInterceptor(clientOpts...)
	if err := client(cctx, idemFullMethod, nil, nil, nil, ci.invoke); err != nil {
		t.Fatalf("client interceptor: %v", err)
	}
	// Transport boundary: the client's OUTGOING metadata is what the server
	// reads as INCOMING metadata. Tag it with the verified caller identity the
	// intersvcauth server interceptor would have stamped.
	sctx := metadata.NewIncomingContext(
		intersvcauth.WithCallerContext(context.Background(), caller),
		ci.capturedMD,
	)
	info := &grpc.UnaryServerInfo{FullMethod: idemFullMethod}
	_, err := server(sctx, "req", info, handler)
	return err
}

// TestGRPCUserScope_CrossEndUserIsolationAndDedup is the primary
// security regression for the user-scope token. Composing the client + server interceptors through one
// shared store, it asserts BOTH required properties at once:
//
//	(a) two DIFFERENT end-users with the SAME raw key behind the SAME caller
//	    service produce DIFFERENT store keys → no collision (both handlers run).
//	(b) the SAME end-user + same key still dedups (idempotency preserved).
//
// RED before the fix: user Y's first request would receive AlreadyExists
// because the store key was "svc-a\x00K" for BOTH users (calls stuck at 1).
func TestGRPCUserScope_CrossEndUserIsolationAndDedup(t *testing.T) {
	store := NewMemoryStore()
	server := UnaryServerInterceptor(store, time.Hour)

	calls := 0
	handler := func(_ context.Context, req any) (any, error) { calls++; return req, nil }

	const caller, key = "svc-a", "shared-raw-key"

	// User X, first request → handler runs.
	if err := runClientThenServerUnary(t, idemUserScopeHMACKey, caller, "userX", key, server, handler); err != nil {
		t.Fatalf("userX first: unexpected error %v", err)
	}
	if calls != 1 {
		t.Fatalf("userX first: calls=%d, want 1", calls)
	}

	// (a) User Y, SAME raw key behind the SAME caller — must NOT collide.
	if err := runClientThenServerUnary(t, idemUserScopeHMACKey, caller, "userY", key, server, handler); err != nil {
		t.Errorf("userY same key behind same caller: got %v; want nil (distinct end-user must not be squatted)", err)
	}
	if calls != 2 {
		t.Errorf("userY: calls=%d, want 2 (handler must run for the distinct end-user)", calls)
	}

	// (b) User X again, same key — idempotency preserved (dedup).
	if err := runClientThenServerUnary(t, idemUserScopeHMACKey, caller, "userX", key, server, handler); status.Code(err) != codes.AlreadyExists {
		t.Errorf("userX retry: got code %s; want AlreadyExists (idempotency must still dedup the same user)", status.Code(err))
	}
	if calls != 2 {
		t.Errorf("userX retry: calls=%d, want 2 (must not re-execute)", calls)
	}
}

// TestGRPCUnaryClientInterceptor_UserScope_NoUIDLeak asserts requirement (c):
// the forwarded metadata carries the derived token but NEVER the raw user-ID.
// This is the privacy contract — parity with the HTTP path, which forwards the
// raw key and deliberately withholds the uid.
func TestGRPCUnaryClientInterceptor_UserScope_NoUIDLeak(t *testing.T) {
	const uid = "user-sub-abc-42"
	const key = "order-123"
	ctx := authn.WithUserID(ContextWithIdempotencyKey(context.Background(), key), uid)

	ci := &captureInvoker{}
	interceptor := GRPCUnaryClientInterceptor(WithUserScopeKey(idemUserScopeHMACKey))
	if err := interceptor(ctx, idemFullMethod, nil, nil, nil, ci.invoke); err != nil {
		t.Fatalf("interceptor: %v", err)
	}

	// Raw key still forwarded (backward-compatible with an un-upgraded server).
	if got := ci.capturedMD.Get(GRPCMetadataKey); len(got) == 0 || got[0] != key {
		t.Errorf("raw idempotency key: got %v, want %q", got, key)
	}
	// The end-user scope token IS present and is neither the uid nor the key.
	scope := ci.capturedMD.Get(GRPCUserScopeMetadataKey)
	if len(scope) == 0 {
		t.Fatalf("end-user scope token absent; want a derived token")
	}
	if scope[0] == uid {
		t.Errorf("scope token equals raw uid %q — uid leaked verbatim", uid)
	}
	if scope[0] == key {
		t.Errorf("scope token equals raw key %q — token not derived", key)
	}
	// Hard privacy assertion: the uid must not appear ANYWHERE in any forwarded
	// metadata value (no leak via any header).
	for k, vals := range ci.capturedMD {
		for _, v := range vals {
			if strings.Contains(v, uid) {
				t.Errorf("raw uid %q leaked in outgoing metadata %q=%q", uid, k, v)
			}
		}
	}
}

// TestGRPCUnaryClientInterceptor_UserScope_DistinctPerUserDeterministic
// asserts the derivation is (a) distinct per end-user and (b) stable for the
// same (uid, key) — the two properties that make the server-side dedup both
// collision-free across users and idempotent within a user.
func TestGRPCUnaryClientInterceptor_UserScope_DistinctPerUserDeterministic(t *testing.T) {
	const key = "same-raw-key"
	tokenFor := func(uid string) string {
		ctx := authn.WithUserID(ContextWithIdempotencyKey(context.Background(), key), uid)
		ci := &captureInvoker{}
		interceptor := GRPCUnaryClientInterceptor(WithUserScopeKey(idemUserScopeHMACKey))
		if err := interceptor(ctx, idemFullMethod, nil, nil, nil, ci.invoke); err != nil {
			t.Fatalf("interceptor(%s): %v", uid, err)
		}
		v := ci.capturedMD.Get(GRPCUserScopeMetadataKey)
		if len(v) == 0 {
			t.Fatalf("token absent for uid %q", uid)
		}
		return v[0]
	}

	x1, x2, y := tokenFor("userX"), tokenFor("userX"), tokenFor("userY")
	if x1 != x2 {
		t.Errorf("same uid+key produced different tokens (%q vs %q); derivation must be deterministic", x1, x2)
	}
	if x1 == y {
		t.Errorf("different uids produced the same token %q; derivation must be per-end-user", x1)
	}
}

// TestGRPCUnaryClientInterceptor_UserScope_BackwardCompatClient asserts
// requirement (d) on the CLIENT side: the token is forwarded ONLY when both a
// keying secret AND an authenticated end-user are present. In every other
// configuration the interceptor behaves exactly as it did before the user-scope option —
// the raw key is forwarded and NO user-scope metadata is added.
func TestGRPCUnaryClientInterceptor_UserScope_BackwardCompatClient(t *testing.T) {
	const uid, key = "user-1", "k-1"

	cases := []struct {
		name    string
		withKey bool
		withUID bool
	}{
		{"no key option, uid present (un-upgraded client)", false, true},
		{"key option, no authenticated uid (unauthenticated path)", true, false},
		{"neither key nor uid", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := ContextWithIdempotencyKey(context.Background(), key)
			if tc.withUID {
				ctx = authn.WithUserID(ctx, uid)
			}
			var opts []ClientOption
			if tc.withKey {
				opts = append(opts, WithUserScopeKey(idemUserScopeHMACKey))
			}
			ci := &captureInvoker{}
			if err := GRPCUnaryClientInterceptor(opts...)(ctx, idemFullMethod, nil, nil, nil, ci.invoke); err != nil {
				t.Fatalf("interceptor: %v", err)
			}
			// Raw key always forwarded.
			if got := ci.capturedMD.Get(GRPCMetadataKey); len(got) == 0 || got[0] != key {
				t.Errorf("raw key: got %v, want %q", got, key)
			}
			// No user-scope token in any of these configurations.
			if got := ci.capturedMD.Get(GRPCUserScopeMetadataKey); len(got) != 0 {
				t.Errorf("user-scope token present (%v); want absent for %q", got, tc.name)
			}
		})
	}
}

// TestUnaryServerInterceptor_UserScope_BackwardCompatNoToken asserts
// requirement (d) on the SERVER side: an inbound request that carries NO
// end-user scope token (an un-upgraded client) still dedups by caller-scoping,
// without erroring. Present-token and absent-token requests for the same
// (caller, key) map to DISTINCT store keys — proving the fold is additive and
// that the absent-token path is exactly today's behavior.
func TestUnaryServerInterceptor_UserScope_BackwardCompatNoToken(t *testing.T) {
	store := NewMemoryStore()
	interceptor := UnaryServerInterceptor(store, time.Hour)

	calls := 0
	handler := func(_ context.Context, req any) (any, error) { calls++; return req, nil }
	info := &grpc.UnaryServerInfo{FullMethod: idemFullMethod}
	const caller, key = "svc-a", "compat-key"

	newCtx := func(withToken bool) context.Context {
		pairs := []string{GRPCMetadataKey, key}
		if withToken {
			pairs = append(pairs, GRPCUserScopeMetadataKey, deriveUserScopeToken(idemUserScopeHMACKey, "userX", key))
		}
		return metadata.NewIncomingContext(
			intersvcauth.WithCallerContext(context.Background(), caller),
			metadata.Pairs(pairs...),
		)
	}

	// No-token request: first runs, retry deduped (caller-only scoping, no error).
	if _, err := interceptor(newCtx(false), "req", info, handler); err != nil {
		t.Fatalf("no-token first: %v", err)
	}
	if _, err := interceptor(newCtx(false), "req", info, handler); status.Code(err) != codes.AlreadyExists {
		t.Errorf("no-token retry: got %s, want AlreadyExists (caller-only fallback must still dedup)", status.Code(err))
	}
	if calls != 1 {
		t.Fatalf("after no-token pair: calls=%d, want 1", calls)
	}

	// A with-token request for the SAME caller+key is a DISTINCT store key —
	// the fold is additive, so the token request runs even though the untokened
	// key is already marked.
	if _, err := interceptor(newCtx(true), "req", info, handler); err != nil {
		t.Errorf("with-token first (same caller+key): got %v; want nil (distinct scope from the untokened key)", err)
	}
	if calls != 2 {
		t.Errorf("after with-token first: calls=%d, want 2", calls)
	}
}

// TestUnaryServerInterceptor_UserScope_MalformedTokenIgnored asserts the
// store-fill / malformed-token guard: an oversized (isValidKey-rejecting)
// user-scope token is NOT folded into the store key — the request degrades to
// caller-only scoping rather than bloating the store with an attacker-supplied
// value. Proven by an oversized-token request deduping against a no-token
// request for the same (caller, key).
func TestUnaryServerInterceptor_UserScope_MalformedTokenIgnored(t *testing.T) {
	store := NewMemoryStore()
	interceptor := UnaryServerInterceptor(store, time.Hour)

	calls := 0
	handler := func(_ context.Context, req any) (any, error) { calls++; return req, nil }
	info := &grpc.UnaryServerInfo{FullMethod: idemFullMethod}
	const caller, key = "svc-a", "guard-key"

	// No-token request marks the caller-scoped key.
	noTok := metadata.NewIncomingContext(
		intersvcauth.WithCallerContext(context.Background(), caller),
		metadata.Pairs(GRPCMetadataKey, key),
	)
	if _, err := interceptor(noTok, "req", info, handler); err != nil {
		t.Fatalf("no-token first: %v", err)
	}

	// Oversized token (>255 bytes → isValidKey false) must be IGNORED, so this
	// request maps to the SAME caller-scoped key and is deduped.
	oversized := strings.Repeat("A", 300)
	badTok := metadata.NewIncomingContext(
		intersvcauth.WithCallerContext(context.Background(), caller),
		metadata.Pairs(GRPCMetadataKey, key, GRPCUserScopeMetadataKey, oversized),
	)
	if _, err := interceptor(badTok, "req", info, handler); status.Code(err) != codes.AlreadyExists {
		t.Errorf("oversized-token request: got %s, want AlreadyExists (malformed token must be ignored, not folded in)", status.Code(err))
	}
	if calls != 1 {
		t.Errorf("calls=%d, want 1 (oversized token must not open a new scope)", calls)
	}
}

// TestStreamServerInterceptor_UserScope_CrossEndUserIsolation is the streaming
// analogue of TestGRPCUserScope_CrossEndUserIsolationAndDedup: two distinct
// end-users behind the same caller service, sending the same raw key with
// per-user scope tokens, open independent streams; the same user's repeat is
// deduped. The token is crafted with deriveUserScopeToken (the stream client
// interceptor is unary; the wire contract is identical).
func TestStreamServerInterceptor_UserScope_CrossEndUserIsolation(t *testing.T) {
	store := NewMemoryStore()
	interceptor := StreamServerInterceptor(store, time.Hour)

	calls := 0
	handler := func(_ any, _ grpc.ServerStream) error { calls++; return nil }
	const caller, key = "svc-a", "stream-shared-key"

	ctxFor := func(uid string) context.Context {
		return metadata.NewIncomingContext(
			intersvcauth.WithCallerContext(context.Background(), caller),
			metadata.Pairs(GRPCMetadataKey, key, GRPCUserScopeMetadataKey, deriveUserScopeToken(idemUserScopeHMACKey, uid, key)),
		)
	}

	// User X opens a stream.
	if err := interceptor(nil, &fakeServerStream{ctx: ctxFor("userX")}, streamInfo, handler); err != nil {
		t.Fatalf("userX first stream: %v", err)
	}
	// User Y, same raw key behind the same caller — must NOT be blocked.
	if err := interceptor(nil, &fakeServerStream{ctx: ctxFor("userY")}, streamInfo, handler); err != nil {
		t.Errorf("userY stream same key behind same caller: got %v; want nil (distinct end-user)", err)
	}
	if calls != 2 {
		t.Errorf("calls=%d, want 2 (both distinct end-users must open a stream)", calls)
	}
	// User X repeats — deduped.
	if err := interceptor(nil, &fakeServerStream{ctx: ctxFor("userX")}, streamInfo, handler); status.Code(err) != codes.AlreadyExists {
		t.Errorf("userX stream retry: got %s, want AlreadyExists (idempotency preserved)", status.Code(err))
	}
	if calls != 2 {
		t.Errorf("after userX retry: calls=%d, want 2 (must not re-open)", calls)
	}
}

// TestDeriveUserScopeToken_Properties pins the derivation primitive directly:
// deterministic, distinct per uid AND per key, non-empty, and never contains
// the raw uid (base64url of an HMAC never embeds the plaintext input).
func TestDeriveUserScopeToken_Properties(t *testing.T) {
	const uid, key = "user-xyz", "key-1"

	base := deriveUserScopeToken(idemUserScopeHMACKey, uid, key)
	if base == "" {
		t.Fatal("token is empty")
	}
	if base != deriveUserScopeToken(idemUserScopeHMACKey, uid, key) {
		t.Error("derivation is not deterministic")
	}
	if base == deriveUserScopeToken(idemUserScopeHMACKey, "other-user", key) {
		t.Error("different uid produced the same token")
	}
	if base == deriveUserScopeToken(idemUserScopeHMACKey, uid, "key-2") {
		t.Error("different key produced the same token")
	}
	if base == deriveUserScopeToken([]byte("a-different-deployment-secret-value!!"), uid, key) {
		t.Error("different HMAC key produced the same token")
	}
	if strings.Contains(base, uid) {
		t.Errorf("token %q contains the raw uid %q", base, uid)
	}

	// Length-framing guard against concatenation ambiguity: (uid="ab",key="c")
	// and (uid="a",key="bc") must NOT collide despite the identical byte
	// concatenation "abc".
	if deriveUserScopeToken(idemUserScopeHMACKey, "ab", "c") == deriveUserScopeToken(idemUserScopeHMACKey, "a", "bc") {
		t.Error("concatenation-ambiguous (uid,key) pairs collided; uid must be length-framed")
	}
}
