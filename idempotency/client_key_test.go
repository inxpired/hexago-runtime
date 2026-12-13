package idempotency

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/intersvcauth"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// client_key_test.go — the client-namespace store key must
// be injective in its parts. The old key joined (user | caller, raw
// key, scope token) with NUL, so different shapes spelled the same key: a
// caller-less gRPC call with raw key "svc-c" and scope token "k" landed on
// the key of caller svc-c's raw key "k", and an HTTP user "svc-c" landed
// on it too. Binding replay to the requesting principal stopped a REPLAY across the collision;
// what remained was squatting — the second call got 409 / AlreadyExists and its handler
// never ran.

// keyShapeStores are the two store contracts the interceptors key: the
// TwoPhaseStore lease path and the mark-before-run path.
func keyShapeStores() map[string]func() Store {
	return map[string]func() Store{
		"two-phase": func() Store { return NewMemoryStore() },
		"mark-only": func() Store { return legacyFencedStore{inner: NewMemoryStore()} },
	}
}

// unaryAs calls server as caller ("" = no intersvc caller) with raw key
// key and, when scope != "", the end-user scope token scope.
func unaryAs(server grpc.UnaryServerInterceptor, caller, key, scope, who string, calls map[string]int) (any, error) {
	ctx := context.Background()
	if caller != "" {
		ctx = intersvcauth.WithCallerContext(ctx, caller)
	}
	kv := []string{GRPCMetadataKey, key}
	if scope != "" {
		kv = append(kv, GRPCUserScopeMetadataKey, scope)
	}
	ctx = metadata.NewIncomingContext(ctx, metadata.Pairs(kv...))
	return server(ctx, wrapperspb.String(who), &grpc.UnaryServerInfo{FullMethod: protoUpperMethod}, replyEcho(calls))
}

func TestUnaryServerInterceptor_KeyShapesDoNotSquatEachOther(t *testing.T) {
	t.Parallel()
	for name, mk := range keyShapeStores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := UnaryServerInterceptor(mk(), time.Hour)
			calls := map[string]int{}
			// Caller-less, raw key "svc-c", scope token "k" ...
			if _, err := unaryAs(server, "", "svc-c", "k", "alice", calls); err != nil {
				t.Fatal(err)
			}
			// ... then caller svc-c, raw key "k", no token: another key.
			resp, err := unaryAs(server, "svc-c", "k", "", "bob", calls)
			if err != nil || resp.(*wrapperspb.StringValue).GetValue() != "reply-for-bob" {
				t.Fatalf("caller svc-c / key k = %v, %v; want its own handler's reply (the key is not the caller-less svc-c/k one)", resp, err)
			}
			// ... and caller svc-c, raw key "svc-c", token "k" differs from
			// both (the caller is part of the key).
			if _, err := unaryAs(server, "svc-c", "svc-c", "k", "carol", calls); err != nil {
				t.Fatalf("caller svc-c / key svc-c / token k = %v; want its handler to run", err)
			}
			if calls["alice"] != 1 || calls["bob"] != 1 || calls["carol"] != 1 {
				t.Fatalf("handler calls = %v; want one run each", calls)
			}
			// Positive control: a true duplicate still dedupes.
			if _, err := unaryAs(server, "svc-c", "k", "", "bob", calls); status.Code(err) != codes.AlreadyExists || calls["bob"] != 1 {
				t.Fatalf("same caller, same key = %v (bob ran %d); want AlreadyExists", err, calls["bob"])
			}
		})
	}
}

func TestStreamServerInterceptor_KeyShapesDoNotSquatEachOther(t *testing.T) {
	t.Parallel()
	for name, mk := range keyShapeStores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stream := StreamServerInterceptor(mk(), time.Hour)
			runs := 0
			h := func(any, grpc.ServerStream) error { runs++; return nil }
			first := metadata.NewIncomingContext(context.Background(), metadata.Pairs(GRPCMetadataKey, "svc-c", GRPCUserScopeMetadataKey, "k"))
			if err := stream(nil, &fakeServerStream{ctx: first}, streamInfo, h); err != nil {
				t.Fatal(err)
			}
			second := metadata.NewIncomingContext(intersvcauth.WithCallerContext(context.Background(), "svc-c"), metadata.Pairs(GRPCMetadataKey, "k"))
			if err := stream(nil, &fakeServerStream{ctx: second}, streamInfo, h); err != nil || runs != 2 {
				t.Fatalf("caller svc-c / key k stream = %v (runs %d); want its handler to run", err, runs)
			}
			if err := stream(nil, &fakeServerStream{ctx: second}, streamInfo, h); status.Code(err) != codes.AlreadyExists || runs != 2 {
				t.Fatalf("same stream key again = %v (runs %d); want AlreadyExists", err, runs)
			}
		})
	}
}

// TestHTTPAndGRPC_UserAndCallerDoNotShareAKey: one store serves both
// transports. An HTTP user ID and an intersvc caller are different kinds
// of principal, so user "svc-c" and caller "svc-c" sending raw key "k"
// are two keys. An unscoped key is still shared across the transports.
func TestHTTPAndGRPC_UserAndCallerDoNotShareAKey(t *testing.T) {
	t.Parallel()
	for name, mk := range keyShapeStores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := mk()
			httpRuns := 0
			h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				httpRuns++
				w.WriteHeader(http.StatusCreated)
			}))
			server := UnaryServerInterceptor(store, time.Hour)
			calls := map[string]int{}

			if rec := doIdemAs(h, "svc-c", http.MethodPost, "/orders", "k"); rec.Code != http.StatusCreated {
				t.Fatalf("HTTP user svc-c / key k: status %d", rec.Code)
			}
			if _, err := unaryAs(server, "svc-c", "k", "", "bob", calls); err != nil || calls["bob"] != 1 {
				t.Fatalf("gRPC caller svc-c / key k = %v (ran %d); an HTTP user's key squatted it", err, calls["bob"])
			}
			// An HTTP user whose ID carries NUL-joined parts cannot reach a
			// gRPC caller+token key either (user IDs are not screened).
			if rec := doIdemAs(h, "svc-d\x00x", http.MethodPost, "/orders", "y"); rec.Code != http.StatusCreated {
				t.Fatalf("HTTP user svc-d\\x00x: status %d", rec.Code)
			}
			if _, err := unaryAs(server, "svc-d", "x", "", "dave", calls); err != nil || calls["dave"] != 1 {
				t.Fatalf("gRPC caller svc-d / key x = %v (ran %d)", err, calls["dave"])
			}

			// Positive control: an unscoped key still dedupes across both.
			if rec := postWithKey(h, "shared"); rec.Code != http.StatusCreated {
				t.Fatalf("unscoped HTTP key: status %d", rec.Code)
			}
			if _, err := unaryAs(server, "", "shared", "", "erin", calls); status.Code(err) != codes.AlreadyExists || calls["erin"] != 0 {
				t.Fatalf("unscoped gRPC key after the same HTTP key = %v (ran %d); want AlreadyExists", err, calls["erin"])
			}
			if httpRuns != 3 {
				t.Fatalf("HTTP handler ran %d time(s), want 3", httpRuns)
			}
		})
	}
}

// TestClientKey_StoreKeyIsInjective: distinct part tuples never share a
// store key, whatever bytes the unscreened parts (user IDs, callers)
// carry, while the legacy shape — kept only for the upgrade
// probe — is the NUL-joined one, collisions included.
func TestClientKey_StoreKeyIsInjective(t *testing.T) {
	t.Parallel()
	keys := []clientKey{
		{key: "k"},
		{key: "svc-c"},
		{caller: "svc-c", key: "k"},
		{key: "svc-c", scope: "k"},
		{caller: "svc-c", key: "k", scope: "t"},
		{caller: "svc-c\x00k", key: "t"},
		{user: "svc-c", key: "k"},
		{user: "svc-c\x00k", key: "t"},
		{user: "a", key: "b"},
		{caller: "a", key: "b"},
		{user: "1", key: "1"},
		{caller: "1:k", key: "1"},
		{user: "u1:k", key: "x"},
	}
	seen := map[string]clientKey{}
	for _, k := range keys {
		sk := k.storeKey()
		if prev, dup := seen[sk]; dup {
			t.Errorf("%+v and %+v share store key %q", prev, k, sk)
		}
		seen[sk] = k
		if sk[0] != 0 {
			t.Errorf("%+v store key %q is outside the NUL-led client namespace", k, sk)
		}
	}
	for _, tc := range []struct {
		k    clientKey
		want string
	}{
		{clientKey{key: "k"}, "k"},
		{clientKey{user: "alice", key: "k"}, "alice\x00k"},
		{clientKey{caller: "svc-a", key: "k"}, "svc-a\x00k"},
		{clientKey{key: "k", scope: "t"}, "k\x00t"},
		{clientKey{caller: "svc-a", key: "k", scope: "t"}, "svc-a\x00k\x00t"},
	} {
		if got := tc.k.legacy(); got != tc.want {
			t.Errorf("%+v.legacy() = %q, want %q", tc.k, got, tc.want)
		}
	}
}
