package idempotency

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/authn"
	"github.com/inxpired/hexago-runtime/intersvcauth"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/encoding"
	// register default proto codec
	_ "google.golang.org/grpc/encoding/proto"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// grpc_test.go — the server-user binding is
// OPT-IN (WithGRPCUserReplayBinding). A hand-wired gRPC server may stamp
// a coarse identity through authn.WithUserID (a gateway's service
// account), and a binding to that value would replay one end user's reply
// to another. Without the option the binding is main's: (calling service,
// scope token), and a call with neither is unbound.

// TestUnaryServerInterceptor_CoarseServerUserIsNotABindingByDefault
// is the review's reproduction: a server whose auth interceptor stamps a
// gateway's service account ("gateway-sa") for every end user behind the
// gateway, and no scope token on the hop. End user Y reusing X's raw key
// must get AlreadyExists, never X's reply (the fail-closed answer main
// gave), and Y's handler must not run.
func TestUnaryServerInterceptor_CoarseServerUserIsNotABindingByDefault(t *testing.T) {
	calls := map[string]int{}
	server := UnaryServerInterceptor(NewMemoryStore(), time.Hour)
	first, err := serverUserCall(server, "gw", "gateway-sa", "", "k", "end-user-X", replyEcho(calls))
	if err != nil || !proto.Equal(first.(proto.Message), wrapperspb.String("reply-for-end-user-X")) {
		t.Fatalf("X first = %v, %v", first, err)
	}
	resp, err := serverUserCall(server, "gw", "gateway-sa", "", "k", "end-user-Y", replyEcho(calls))
	assertGRPCNoLeak(t, resp, err)
	if calls["end-user-X"] != 1 || calls["end-user-Y"] != 0 {
		t.Errorf("handler calls = %v; want end-user-X:1 end-user-Y:0", calls)
	}
	// X's own retry is not replayed either: without the opt-in a stamped
	// user is not a binding, and the call carries no scope token.
	resp, err = serverUserCall(server, "gw", "gateway-sa", "", "k", "end-user-X", replyEcho(calls))
	assertGRPCNoLeak(t, resp, err)
}

// TestUnaryServerInterceptor_ServerUserRecordsNothingByDefault: an
// unbound call stores no reply, whatever user the server stamped.
func TestUnaryServerInterceptor_ServerUserRecordsNothingByDefault(t *testing.T) {
	store := NewMemoryStore()
	server := UnaryServerInterceptor(store, time.Hour)
	if _, err := serverUserCall(server, "gw", "gateway-sa", "", "k", "end-user-X", replyEcho(map[string]int{})); err != nil {
		t.Fatal(err)
	}
	res, err := store.Begin(context.Background(), clientKey{caller: "gw", key: "k"}.storeKey(), time.Hour)
	if err != nil || res.State != StateCompleted {
		t.Fatalf("Begin after the call = %+v, %v; want the completed record", res, err)
	}
	assertRecordsNoResponse(t, res.Result)
}

// TestUnaryServerInterceptor_PreUpgradeScopeRecordReplaysByDefault:
// a record bound to (calling service, scope token), as main writes it,
// still replays to the same token when the server also stamps a user and
// has not opted in: the binding is byte-identical to main's.
func TestUnaryServerInterceptor_PreUpgradeScopeRecordReplaysByDefault(t *testing.T) {
	const tok = "tok-T"
	store := NewMemoryStore()
	reply, err := proto.Marshal(wrapperspb.String("recorded"))
	if err != nil {
		t.Fatal(err)
	}
	seedCompleted(t, store, clientKey{caller: "svc-a", key: "k", scope: tok}.storeKey(),
		replayRecord{V: replayRecordVersion, K: replayKindGRPC, P: grpcPrincipal("svc-a", tok), FP: grpcFingerprint(protoUpperMethod), T: "google.protobuf.StringValue", R: reply}.encode())
	ran := false
	resp, err := serverUserCall(UnaryServerInterceptor(store, time.Hour), "svc-a", "alice", tok, "k", "alice", func(context.Context, any) (any, error) {
		ran = true
		return wrapperspb.String("fresh"), nil
	})
	if err != nil || !proto.Equal(resp.(proto.Message), wrapperspb.String("recorded")) {
		t.Fatalf("retry = %v, %v; want the pre-upgrade record replayed", resp, err)
	}
	if ran {
		t.Error("handler ran over a completed key")
	}
}

// serverUserOptIn is a server built with the opt-in.
func serverUserOptIn(store Store) grpc.UnaryServerInterceptor {
	return UnaryServerInterceptor(store, time.Hour, WithGRPCUserReplayBinding())
}

// TestUnaryServerInterceptor_OptInPerUserStampReplaysToThatUserOnly:
// with the opt-in and a per-end-user stamp, each user's own retry is
// replayed and nobody else's call ever gets it: not another user with the
// same key, not an unbound call. The same user behind another calling
// service has another store key and runs fresh.
func TestUnaryServerInterceptor_OptInPerUserStampReplaysToThatUserOnly(t *testing.T) {
	calls := map[string]int{}
	server := serverUserOptIn(NewMemoryStore())
	if _, err := serverUserCall(server, "gw", "alice", "", "k", "alice", replyEcho(calls)); err != nil {
		t.Fatalf("alice first = %v", err)
	}
	for _, other := range []struct{ uid, asker string }{{"bob", "bob"}, {"", "anon"}} {
		resp, err := serverUserCall(server, "gw", other.uid, "", "k", other.asker, replyEcho(calls))
		assertGRPCNoLeak(t, resp, err)
	}
	if resp, err := serverUserCall(server, "gw-2", "alice", "", "k", "alice@gw-2", replyEcho(calls)); err != nil || !proto.Equal(resp.(proto.Message), wrapperspb.String("reply-for-alice@gw-2")) {
		t.Errorf("alice via gw-2 = %v, %v; want a fresh reply", resp, err)
	}
	replay, err := serverUserCall(server, "gw", "alice", "", "k", "alice", replyEcho(calls))
	if err != nil || !proto.Equal(replay.(proto.Message), wrapperspb.String("reply-for-alice")) {
		t.Errorf("alice retry = %v, %v; want her replayed reply", replay, err)
	}
	if calls["alice"] != 1 || calls["bob"] != 0 || calls["anon"] != 0 || calls["alice@gw-2"] != 1 {
		t.Errorf("handler calls = %v; want alice:1 bob:0 anon:0 alice@gw-2:1", calls)
	}
}

// TestUnaryServerInterceptor_OptInUserWithForeignScopeTokenNeverReplays
// keeps the hardening for opted-in servers: mallory, stamped by the
// server, presenting alice's scope token (so the same store key) never
// gets alice's reply.
func TestUnaryServerInterceptor_OptInUserWithForeignScopeTokenNeverReplays(t *testing.T) {
	calls := map[string]int{}
	server := serverUserOptIn(NewMemoryStore())
	if _, err := serverUserCall(server, "svc-a", "alice", "tok-alice", "k", "alice", replyEcho(calls)); err != nil {
		t.Fatalf("alice first = %v", err)
	}
	resp, err := serverUserCall(server, "svc-a", "mallory", "tok-alice", "k", "mallory", replyEcho(calls))
	assertGRPCNoLeak(t, resp, err)
	if calls["mallory"] != 0 {
		t.Errorf("mallory's handler ran %d time(s) over a completed key", calls["mallory"])
	}
}

// TestUnaryServerInterceptor_OptInPreUpgradeScopeRecordFailsClosed
// pins the documented cost of opting in: a record written before (bound
// to the calling service and the token alone) is not replayed to a call
// that also carries a stamped user. It fails closed: AlreadyExists, the
// handler does not run, no reply.
func TestUnaryServerInterceptor_OptInPreUpgradeScopeRecordFailsClosed(t *testing.T) {
	const tok = "tok-T"
	store := NewMemoryStore()
	reply, err := proto.Marshal(wrapperspb.String("recorded"))
	if err != nil {
		t.Fatal(err)
	}
	seedCompleted(t, store, clientKey{caller: "svc-a", key: "k", scope: tok}.storeKey(),
		replayRecord{V: replayRecordVersion, K: replayKindGRPC, P: grpcPrincipal("svc-a", tok), FP: grpcFingerprint(protoUpperMethod), T: "google.protobuf.StringValue", R: reply}.encode())
	ran := false
	resp, err := serverUserCall(serverUserOptIn(store), "svc-a", "alice", tok, "k", "alice", func(context.Context, any) (any, error) {
		ran = true
		return wrapperspb.String("fresh"), nil
	})
	assertGRPCNoLeak(t, resp, err)
	if ran {
		t.Error("handler ran over a completed key")
	}
}

// TestUnaryServerInterceptor_StampedUserIsNeverDeclared: a call with
// a stamped user is not a call without an end user, whether or not the
// server binds to the user, so a WithReplayPrincipal extractor is never
// asked to name it. Without the opt-in that call stays unbound, so a
// declared "the caller is the principal" can never re-open the principal-binding guarantee for the
// end users behind a gateway.
func TestUnaryServerInterceptor_StampedUserIsNeverDeclared(t *testing.T) {
	declare := WithReplayPrincipal(func(context.Context) (string, error) {
		t.Error("extractor consulted for a call with a stamped user")
		return "gw", nil
	})
	calls := map[string]int{}
	server := UnaryServerInterceptor(NewMemoryStore(), time.Hour, declare)
	if _, err := serverUserCall(server, "gw", "gateway-sa", "", "k", "end-user-X", replyEcho(calls)); err != nil {
		t.Fatal(err)
	}
	resp, err := serverUserCall(server, "gw", "gateway-sa", "", "k", "end-user-Y", replyEcho(calls))
	assertGRPCNoLeak(t, resp, err)
	if calls["end-user-Y"] != 0 {
		t.Errorf("Y's handler ran %d time(s)", calls["end-user-Y"])
	}
}

// TestWithGRPCUserReplayBinding_DoesNotChangeHTTP: the option is a
// gRPC option. HTTPMiddleware binds the authenticated user with or
// without it: alice's retry is replayed, and bob, whose key is scoped to
// him, runs fresh and never sees alice's response, in both
// configurations.
func TestWithGRPCUserReplayBinding_DoesNotChangeHTTP(t *testing.T) {
	for name, opts := range map[string][]ServerOption{"default": nil, "opted-in": {WithGRPCUserReplayBinding()}} {
		t.Run(name, func(t *testing.T) {
			calls := map[string]int{}
			h := HTTPMiddleware(NewMemoryStore(), time.Hour, opts...)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				uid, _ := authn.UserIDFromContext(r.Context())
				calls[uid]++
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"for":"` + uid + `"}`))
			}))
			doIdemAs(h, "alice", http.MethodPost, "/orders", "k")
			if rec := doIdemAs(h, "alice", http.MethodPost, "/orders", "k"); rec.Header().Get(HTTPReplayedHeader) != "true" || rec.Body.String() != `{"for":"alice"}` {
				t.Errorf("alice retry: replayed %q body %q; want her replay", rec.Header().Get(HTTPReplayedHeader), rec.Body.String())
			}
			if rec := doIdemAs(h, "bob", http.MethodPost, "/orders", "k"); rec.Header().Get(HTTPReplayedHeader) != "" || rec.Body.String() != `{"for":"bob"}` {
				t.Errorf("bob: replayed %q body %q; want his own fresh response", rec.Header().Get(HTTPReplayedHeader), rec.Body.String())
			}
			if calls["alice"] != 1 || calls["bob"] != 1 {
				t.Errorf("handler calls = %v; want alice:1 bob:1", calls)
			}
		})
	}
}

// grpcRawCodecName is the name we register grpcRawCodec under. Unique
// to avoid colliding with the global proto codec the gRPC import installs.
const grpcRawCodecName = "idempotency-test-raw"

// grpcRawCodec ferries Go strings as raw bytes for the test gRPC service.
type grpcRawCodec struct{}

func (grpcRawCodec) Marshal(v any) ([]byte, error) {
	switch x := v.(type) {
	case *string:
		return []byte(*x), nil
	case string:
		return []byte(x), nil
	}
	return nil, errors.New("grpcRawCodec: unsupported type")
}

func (grpcRawCodec) Unmarshal(data []byte, v any) error {
	switch x := v.(type) {
	case *string:
		*x = string(data)
		return nil
	}
	return errors.New("grpcRawCodec: unsupported type")
}

func (grpcRawCodec) Name() string { return grpcRawCodecName }

func init() {
	encoding.RegisterCodec(grpcRawCodec{})
}

// idemGRPCTestServer is an inline gRPC service for interceptor testing.
const (
	idemServiceName = "idempotency.test.EchoService"
	idemMethodName  = "Echo"
	idemFullMethod  = "/" + idemServiceName + "/" + idemMethodName
)

type idemEchoServer struct {
	callCount int
}

func (s *idemEchoServer) unaryHandler(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	in := new(string)
	if err := dec(in); err != nil {
		return nil, err
	}
	h := func(ctx context.Context, req any) (any, error) {
		s.callCount++
		return req, nil
	}
	if interceptor == nil {
		return h(ctx, in)
	}
	return interceptor(ctx, in, &grpc.UnaryServerInfo{FullMethod: idemFullMethod}, h)
}

func idemServiceDesc(s *idemEchoServer) grpc.ServiceDesc {
	return grpc.ServiceDesc{
		ServiceName: idemServiceName,
		HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: idemMethodName, Handler: s.unaryHandler},
		},
		Streams:  []grpc.StreamDesc{},
		Metadata: "idempotency_grpc_test.go",
	}
}

// newIdemTestServer builds a bufconn gRPC server with the supplied
// UnaryServerInterceptor and returns the listener for dialing.
func newIdemTestServer(t *testing.T, srv *idemEchoServer, interceptor grpc.UnaryServerInterceptor) *bufconn.Listener {
	t.Helper()
	const bufSize = 1 << 20
	lis := bufconn.Listen(bufSize)
	opts := []grpc.ServerOption{}
	if interceptor != nil {
		opts = append(opts, grpc.UnaryInterceptor(interceptor))
	}
	s := grpc.NewServer(opts...)
	desc := idemServiceDesc(srv)
	s.RegisterService(&desc, srv)
	t.Cleanup(func() { s.Stop() })
	go func() { _ = s.Serve(lis) }()
	return lis
}

// dialIdemServer dials the bufconn listener using insecure creds.
func dialIdemServer(t *testing.T, lis *bufconn.Listener) *grpc.ClientConn {
	t.Helper()
	conn, err := grpc.NewClient("passthrough:///bufconn",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.ForceCodec(grpcRawCodec{})),
	)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// invokeEcho calls the test Echo method with optional outgoing metadata.
func invokeEcho(ctx context.Context, conn *grpc.ClientConn) error {
	msg := "hello"
	reply := new(string)
	return conn.Invoke(ctx, idemFullMethod, &msg, reply)
}

// TestUnaryServerInterceptor_NoKeyPassesThrough verifies that an RPC
// without the idempotency-key metadata header is passed through to the
// handler unchanged.
func TestUnaryServerInterceptor_NoKeyPassesThrough(t *testing.T) {
	store := NewMemoryStore()
	srv := &idemEchoServer{}
	lis := newIdemTestServer(t, srv, UnaryServerInterceptor(store, time.Hour))
	conn := dialIdemServer(t, lis)

	if err := invokeEcho(context.Background(), conn); err != nil {
		t.Fatalf("first call: %v", err)
	}
	if srv.callCount != 1 {
		t.Errorf("handler called %d times; want 1", srv.callCount)
	}
}

// TestUnaryServerInterceptor_FirstCallSucceeds verifies that an RPC
// with a fresh idempotency key is forwarded to the handler.
func TestUnaryServerInterceptor_FirstCallSucceeds(t *testing.T) {
	store := NewMemoryStore()
	srv := &idemEchoServer{}
	lis := newIdemTestServer(t, srv, UnaryServerInterceptor(store, time.Hour))
	conn := dialIdemServer(t, lis)

	ctx := metadata.AppendToOutgoingContext(context.Background(), GRPCMetadataKey, "key-1")
	if err := invokeEcho(ctx, conn); err != nil {
		t.Fatalf("first call: %v", err)
	}
	if srv.callCount != 1 {
		t.Errorf("handler called %d times after first call; want 1", srv.callCount)
	}
}

// TestUnaryServerInterceptor_DuplicateKeyReturnsAlreadyExists verifies
// that a second RPC with the same key within the TTL window returns
// codes.AlreadyExists and the handler is NOT invoked a second time.
func TestUnaryServerInterceptor_DuplicateKeyReturnsAlreadyExists(t *testing.T) {
	store := NewMemoryStore()
	srv := &idemEchoServer{}
	lis := newIdemTestServer(t, srv, UnaryServerInterceptor(store, time.Hour))
	conn := dialIdemServer(t, lis)

	ctx := metadata.AppendToOutgoingContext(context.Background(), GRPCMetadataKey, "key-dup")
	if err := invokeEcho(ctx, conn); err != nil {
		t.Fatalf("first call: %v", err)
	}
	// Second call with same key — must return AlreadyExists.
	err := invokeEcho(ctx, conn)
	if err == nil {
		t.Fatal("second duplicate call should have returned an error")
	}
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("expected gRPC status error; got %v", err)
	}
	if st.Code() != codes.AlreadyExists {
		t.Errorf("duplicate key: got code %s; want AlreadyExists", st.Code())
	}
	if srv.callCount != 1 {
		t.Errorf("handler invoked %d times; want 1 (duplicate must NOT re-invoke handler)", srv.callCount)
	}
}

// TestUnaryServerInterceptor_ExpiredKeyIsFirstTimeAgain verifies that
// after the TTL elapses the same key is treated as a fresh first call.
func TestUnaryServerInterceptor_ExpiredKeyIsFirstTimeAgain(t *testing.T) {
	now := time.Now()
	clock := func() time.Time { return now }
	store := MemoryStoreWithClock(clock)
	srv := &idemEchoServer{}
	ttl := 10 * time.Millisecond
	lis := newIdemTestServer(t, srv, UnaryServerInterceptor(store, ttl))
	conn := dialIdemServer(t, lis)

	ctx := metadata.AppendToOutgoingContext(context.Background(), GRPCMetadataKey, "key-expire")
	if err := invokeEcho(ctx, conn); err != nil {
		t.Fatalf("first call: %v", err)
	}
	// Advance clock past TTL.
	now = now.Add(ttl + time.Millisecond)
	// Second call after TTL expiry — must be treated as first-time.
	if err := invokeEcho(ctx, conn); err != nil {
		t.Fatalf("post-expiry call: %v", err)
	}
	if srv.callCount != 2 {
		t.Errorf("handler invoked %d times; want 2 (key expired between calls)", srv.callCount)
	}
}

// TestUnaryServerInterceptor_StoreErrorReturnsInternal verifies that
// a Store.Mark error produces a codes.Internal gRPC status.
func TestUnaryServerInterceptor_StoreErrorReturnsInternal(t *testing.T) {
	store := &failingStore{}
	srv := &idemEchoServer{}
	lis := newIdemTestServer(t, srv, UnaryServerInterceptor(store, time.Hour))
	conn := dialIdemServer(t, lis)

	ctx := metadata.AppendToOutgoingContext(context.Background(), GRPCMetadataKey, "any-key")
	err := invokeEcho(ctx, conn)
	if err == nil {
		t.Fatal("store error should have propagated as gRPC error")
	}
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("expected gRPC status error; got %v", err)
	}
	if st.Code() != codes.Internal {
		t.Errorf("store error: got code %s; want Internal", st.Code())
	}
	if srv.callCount != 0 {
		t.Errorf("handler should not be invoked on store error; got callCount=%d", srv.callCount)
	}
}

// TestGRPCMetadataKey pins the wire constant so a rename is a compile
// error in this test (the constant is the canonical cross-reference
// between this package and callers that set the metadata header).
func TestGRPCMetadataKey(t *testing.T) {
	if GRPCMetadataKey != "idempotency-key" {
		t.Errorf("GRPCMetadataKey = %q; want %q", GRPCMetadataKey, "idempotency-key")
	}
}

// failingStore is a minimal Store implementation whose Mark always
// returns an error — used to verify the Internal status code path.
type failingStore struct{}

func (f *failingStore) Mark(_ context.Context, _ string, _ time.Duration) (bool, error) {
	return false, errors.New("store failure")
}

// Compile-time check: failingStore satisfies the Store interface.
var _ Store = (*failingStore)(nil)

// TestUnaryServerInterceptor_MultipleDistinctKeys verifies that
// different keys are deduped independently.
func TestUnaryServerInterceptor_MultipleDistinctKeys(t *testing.T) {
	store := NewMemoryStore()
	srv := &idemEchoServer{}
	lis := newIdemTestServer(t, srv, UnaryServerInterceptor(store, time.Hour))
	conn := dialIdemServer(t, lis)

	for i, key := range []string{"alpha", "beta", "gamma"} {
		ctx := metadata.AppendToOutgoingContext(context.Background(), GRPCMetadataKey, key)
		if err := invokeEcho(ctx, conn); err != nil {
			t.Fatalf("call %d (key=%s): %v", i+1, key, err)
		}
	}
	if srv.callCount != 3 {
		t.Errorf("handler invoked %d times; want 3 (each key is distinct)", srv.callCount)
	}
}

// TestUnaryServerInterceptor_ZeroTTLMeansNoExpiry verifies that ttl=0
// keeps the key marked indefinitely (no natural expiry).
func TestUnaryServerInterceptor_ZeroTTLMeansNoExpiry(t *testing.T) {
	now := time.Now()
	clock := func() time.Time { return now }
	store := MemoryStoreWithClock(clock)
	srv := &idemEchoServer{}
	lis := newIdemTestServer(t, srv, UnaryServerInterceptor(store, 0)) // zero TTL
	conn := dialIdemServer(t, lis)

	ctx := metadata.AppendToOutgoingContext(context.Background(), GRPCMetadataKey, "key-zero-ttl")
	if err := invokeEcho(ctx, conn); err != nil {
		t.Fatalf("first call: %v", err)
	}
	// Advance clock far into the future.
	now = now.Add(365 * 24 * time.Hour)
	// Second call — should still see AlreadyExists (no expiry).
	err := invokeEcho(ctx, conn)
	if err == nil {
		t.Fatal("zero-TTL second call should return AlreadyExists")
	}
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("expected gRPC status error; got %v", err)
	}
	if st.Code() != codes.AlreadyExists {
		t.Errorf("zero-ttl duplicate: got code %s; want AlreadyExists", st.Code())
	}
}

// TestUnaryServerInterceptor_TransientCodeReleasesKey is the regression
// test for the gRPC side. A handler that returns a transient
// status code (Internal / Unavailable / DeadlineExceeded /
// ResourceExhausted / Aborted — analogous to HTTP 5xx) MUST release the
// key so a same-key retry within the TTL re-executes the handler. Before
// the fix the interceptor returned the handler result without inspecting
// the status, leaving the key marked and burning it for the full TTL
// (asymmetric with the HTTP + consumer paths). Aborted was added later
// (gRPC's tx-conflict / serialization-failure code: the
// operation did NOT complete and IS retriable). The interceptor is
// driven directly here (no bufconn) so the handler error code is
// controllable.
func TestUnaryServerInterceptor_TransientCodeReleasesKey(t *testing.T) {
	transient := []codes.Code{
		codes.Internal,
		codes.Unavailable,
		codes.DeadlineExceeded,
		codes.ResourceExhausted,
		codes.Aborted,
	}
	for _, code := range transient {
		t.Run(code.String(), func(t *testing.T) {
			store := NewMemoryStore()
			interceptor := UnaryServerInterceptor(store, time.Hour)

			calls := 0
			handler := func(_ context.Context, req any) (any, error) {
				calls++
				if calls == 1 {
					return nil, status.Error(code, "transient")
				}
				return req, nil // retry succeeds
			}
			ctx := metadata.NewIncomingContext(context.Background(),
				metadata.Pairs(GRPCMetadataKey, "transient-key"))
			info := &grpc.UnaryServerInfo{FullMethod: idemFullMethod}

			// First call: handler returns the transient code.
			_, err := interceptor(ctx, "req", info, handler)
			if status.Code(err) != code {
				t.Fatalf("first call: got code %s, want %s", status.Code(err), code)
			}
			// Key MUST be released — store empty.
			if got := store.Len(); got != 0 {
				t.Errorf("store.Len after %s: got %d, want 0 (key must be released)", code, got)
			}
			// Same-key retry must reach the handler again (not AlreadyExists).
			if _, err := interceptor(ctx, "req", info, handler); status.Code(err) == codes.AlreadyExists {
				t.Errorf("retry after %s: got AlreadyExists (key burned); transient code must release", code)
			}
			if calls != 2 {
				t.Errorf("handler calls: got %d, want 2 (transient + retry)", calls)
			}
		})
	}
}

// TestUnaryServerInterceptor_NonTransientCodeKeepsKey confirms the
// asymmetry: a non-transient handler error (e.g. InvalidArgument,
// analogous to HTTP 4xx) leaves the key RECORDED — retrying the same bad
// request is pointless, so the key is cached like a 2xx/4xx HTTP result.
// Over a TwoPhaseStore the same-key retry of a principal-bound call gets
// the recorded status replayed; over a legacy store it
// gets AlreadyExists. Either way the handler is not re-invoked.
func TestUnaryServerInterceptor_NonTransientCodeKeepsKey(t *testing.T) {
	t.Run("two-phase MemoryStore", func(t *testing.T) {
		testNonTransientCodeKeepsKey(t, NewMemoryStore(), codes.InvalidArgument)
	})
	t.Run("legacy store", func(t *testing.T) {
		testNonTransientCodeKeepsKey(t, newLegacyMarkStore(), codes.AlreadyExists)
	})
}

func testNonTransientCodeKeepsKey(t *testing.T, store lenStore, wantRetry codes.Code) {
	t.Helper()
	interceptor := UnaryServerInterceptor(store, time.Hour)

	calls := 0
	handler := func(_ context.Context, _ any) (any, error) {
		calls++
		return nil, status.Error(codes.InvalidArgument, "bad input")
	}
	// The end-user scope token makes the key principal-bound, so the
	// two-phase retry is replayed.
	ctx := metadata.NewIncomingContext(context.Background(), boundMD("bad-input-key"))
	info := &grpc.UnaryServerInfo{FullMethod: idemFullMethod}

	if _, err := interceptor(ctx, "req", info, handler); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("got code %s, want InvalidArgument", status.Code(err))
	}
	// Non-transient: key stays marked.
	if got := store.Len(); got != 1 {
		t.Errorf("store.Len after InvalidArgument: got %d, want 1 (non-transient error caches the key)", got)
	}
	// Same-key retry: the replayed InvalidArgument (two-phase) or
	// AlreadyExists (legacy) — the handler is NOT re-invoked.
	if _, err := interceptor(ctx, "req", info, handler); status.Code(err) != wantRetry {
		t.Errorf("retry after InvalidArgument: got %s, want %s (key must stay cached)", status.Code(err), wantRetry)
	}
	if calls != 1 {
		t.Errorf("handler calls = %d, want 1 (the retry must not re-run the handler)", calls)
	}
}

// TestUnaryServerInterceptor_AbortedReleasesKey is the focused regression
// test: a gRPC handler wrapping a DB transaction that returns
// codes.Aborted on a serialization conflict (gRPC's documented
// transaction-conflict code — "the operation was aborted", it did NOT commit)
// MUST release the idempotency key. Before the fix isTransientCode omitted
// codes.Aborted, so the key stayed MARKED for the full TTL and the same-key
// retry received codes.AlreadyExists WITHOUT re-executing the handler — the
// operation was permanently unretriable with the same key despite no committed
// side effect (key-burn).
//
// Design property: codes.Aborted is a transient-failure code that releases the
// key so a same-key retry re-runs the handler and can commit.
func TestUnaryServerInterceptor_AbortedReleasesKey(t *testing.T) {
	store := NewMemoryStore()
	interceptor := UnaryServerInterceptor(store, 24*time.Hour)

	calls := 0
	handler := func(_ context.Context, req any) (any, error) {
		calls++
		if calls == 1 {
			// Simulate a DB serialization conflict: the tx aborted, nothing
			// committed. This is exactly what a generated/hand-written handler
			// returns on a Postgres 40001 / serialization failure.
			return nil, status.Error(codes.Aborted, "transaction aborted (serialization conflict)")
		}
		return req, nil // retry after the conflict clears succeeds
	}
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(GRPCMetadataKey, "tx-conflict-key"))
	info := &grpc.UnaryServerInfo{FullMethod: idemFullMethod}

	// First call: handler aborts. The key MUST be released.
	if _, err := interceptor(ctx, "req", info, handler); status.Code(err) != codes.Aborted {
		t.Fatalf("first call: got %s, want Aborted", status.Code(err))
	}
	if got := store.Len(); got != 0 {
		t.Errorf("store.Len after Aborted: got %d, want 0 (Aborted must release the key, #3307)", got)
	}

	// Same-key retry MUST reach the handler again and succeed — not
	// AlreadyExists (which would mean the key was burned).
	if _, err := interceptor(ctx, "req", info, handler); err != nil {
		t.Errorf("retry after Aborted: got %s, want success (key must have been released, #3307)", status.Code(err))
	}
	if calls != 2 {
		t.Errorf("handler calls: got %d, want 2 (abort + successful retry); a burned key would leave it at 1", calls)
	}
}

// captureInvoker is a test stub that captures the outgoing gRPC
// metadata from the context passed to the invoker. Tests use it to
// assert that [GRPCUnaryClientInterceptor] correctly appended the
// idempotency key to outgoing metadata.
type captureInvoker struct {
	capturedMD metadata.MD
}

func (c *captureInvoker) invoke(
	ctx context.Context,
	_ string, _, _ any,
	_ *grpc.ClientConn,
	_ ...grpc.CallOption,
) error {
	md, _ := metadata.FromOutgoingContext(ctx)
	c.capturedMD = md
	return nil
}

// TestGRPCUnaryClientInterceptor_PropagatesKey asserts the primary
// contract: when the idempotency key is present in the request ctx,
// the interceptor appends it to the outgoing gRPC metadata under
// [GRPCMetadataKey].
func TestGRPCUnaryClientInterceptor_PropagatesKey(t *testing.T) {
	const key = "idm-test-789"
	ctx := ContextWithIdempotencyKey(context.Background(), key)

	ci := &captureInvoker{}
	interceptor := GRPCUnaryClientInterceptor()

	err := interceptor(ctx, "/test.Service/Method", nil, nil, nil, ci.invoke)
	if err != nil {
		t.Fatalf("interceptor: unexpected error: %v", err)
	}

	vals := ci.capturedMD.Get(GRPCMetadataKey)
	if len(vals) == 0 {
		t.Fatalf("outgoing metadata %q: absent; want %q", GRPCMetadataKey, key)
	}
	if got := vals[0]; got != key {
		t.Errorf("outgoing metadata %q: got %q, want %q", GRPCMetadataKey, got, key)
	}
}

// TestGRPCUnaryClientInterceptor_AbsentKeyDoesNotAppend asserts that
// when no idempotency key is in ctx, the interceptor does not modify
// the outgoing metadata. This avoids adding an empty or zero-value
// metadata entry to unrelated RPC calls.
func TestGRPCUnaryClientInterceptor_AbsentKeyDoesNotAppend(t *testing.T) {
	ctx := context.Background() // no key stamped

	ci := &captureInvoker{}
	interceptor := GRPCUnaryClientInterceptor()

	err := interceptor(ctx, "/test.Service/Method", nil, nil, nil, ci.invoke)
	if err != nil {
		t.Fatalf("interceptor: unexpected error: %v", err)
	}

	vals := ci.capturedMD.Get(GRPCMetadataKey)
	if len(vals) != 0 {
		t.Errorf("outgoing metadata %q: expected absent (no key in ctx); got %v", GRPCMetadataKey, vals)
	}
}

// TestGRPCUnaryClientInterceptor_PreservesExistingMetadata asserts that
// the interceptor appends to (rather than replaces) any existing
// outgoing metadata already set on the context by a prior interceptor
// or the calling code. Other metadata keys must survive the append.
func TestGRPCUnaryClientInterceptor_PreservesExistingMetadata(t *testing.T) {
	const key = "idem-key-xyz"
	ctx := ContextWithIdempotencyKey(context.Background(), key)
	// Simulate a prior interceptor that already set some metadata.
	ctx = metadata.AppendToOutgoingContext(ctx, "x-tenant-id", "tenant-42")

	ci := &captureInvoker{}
	interceptor := GRPCUnaryClientInterceptor()

	err := interceptor(ctx, "/test.Service/Method", nil, nil, nil, ci.invoke)
	if err != nil {
		t.Fatalf("interceptor: unexpected error: %v", err)
	}

	// Both the pre-existing key and the idempotency key must be present.
	if vals := ci.capturedMD.Get("x-tenant-id"); len(vals) == 0 || vals[0] != "tenant-42" {
		t.Errorf("x-tenant-id lost after idempotency interceptor: %v", ci.capturedMD)
	}
	if vals := ci.capturedMD.Get(GRPCMetadataKey); len(vals) == 0 || vals[0] != key {
		t.Errorf("idempotency key not propagated: %v", ci.capturedMD)
	}
}

// TestGRPCUnaryClientInterceptor_InvokerErrorPropagates asserts that
// the interceptor transparently propagates invoker errors without
// swallowing or wrapping them.
func TestGRPCUnaryClientInterceptor_InvokerErrorPropagates(t *testing.T) {
	ctx := ContextWithIdempotencyKey(context.Background(), "k1")

	errInvoker := func(
		ctx context.Context,
		method string, req, reply any,
		cc *grpc.ClientConn,
		opts ...grpc.CallOption,
	) error {
		return context.DeadlineExceeded
	}

	interceptor := GRPCUnaryClientInterceptor()
	err := interceptor(ctx, "/test.Service/Method", nil, nil, nil, errInvoker)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("propagated error: got %v, want context.DeadlineExceeded", err)
	}
}

// ---------------------------------------------------------------------------
// StreamServerInterceptor (sec-pass-3 id 15 — stream/unary chain parity)
// ---------------------------------------------------------------------------

// fakeServerStream is a minimal [grpc.ServerStream] whose Context() returns a
// caller-supplied context. The stream interceptor only reads the stream's
// Context() (for incoming metadata) and never touches the send/recv path, so
// the embedded nil ServerStream is never dereferenced by these tests — the
// handler stub returns before any stream I/O.
type fakeServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *fakeServerStream) Context() context.Context { return s.ctx }

// streamInfo is the *grpc.StreamServerInfo passed to the interceptor — its
// contents are irrelevant to the dedup logic, which keys solely on metadata.
var streamInfo = &grpc.StreamServerInfo{FullMethod: idemFullMethod}

// TestStreamServerInterceptor_NoMetadataPassesThrough verifies a stream
// opened with NO incoming metadata at all is forwarded to the handler
// (opt-in per RPC — the dedup gate never engages without a key).
func TestStreamServerInterceptor_NoMetadataPassesThrough(t *testing.T) {
	store := NewMemoryStore()
	interceptor := StreamServerInterceptor(store, time.Hour)

	calls := 0
	handler := func(_ any, _ grpc.ServerStream) error { calls++; return nil }
	ss := &fakeServerStream{ctx: context.Background()}

	if err := interceptor(nil, ss, streamInfo, handler); err != nil {
		t.Fatalf("no-metadata stream: %v", err)
	}
	if calls != 1 {
		t.Errorf("handler called %d times; want 1", calls)
	}
	if got := store.Len(); got != 0 {
		t.Errorf("store.Len = %d; want 0 (no key → no mark)", got)
	}
}

// TestStreamServerInterceptor_EmptyKeyPassesThrough verifies metadata that is
// present but carries an empty idempotency-key value is treated as "no key".
func TestStreamServerInterceptor_EmptyKeyPassesThrough(t *testing.T) {
	store := NewMemoryStore()
	interceptor := StreamServerInterceptor(store, time.Hour)

	calls := 0
	handler := func(_ any, _ grpc.ServerStream) error { calls++; return nil }
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(GRPCMetadataKey, ""))
	ss := &fakeServerStream{ctx: ctx}

	if err := interceptor(nil, ss, streamInfo, handler); err != nil {
		t.Fatalf("empty-key stream: %v", err)
	}
	if calls != 1 {
		t.Errorf("handler called %d times; want 1", calls)
	}
	if got := store.Len(); got != 0 {
		t.Errorf("store.Len = %d; want 0 (empty key → no mark)", got)
	}
}

// TestStreamServerInterceptor_FirstCallSucceeds verifies a fresh key forwards
// to the handler and marks the store.
func TestStreamServerInterceptor_FirstCallSucceeds(t *testing.T) {
	store := NewMemoryStore()
	interceptor := StreamServerInterceptor(store, time.Hour)

	calls := 0
	handler := func(_ any, _ grpc.ServerStream) error { calls++; return nil }
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(GRPCMetadataKey, "stream-key-1"))
	ss := &fakeServerStream{ctx: ctx}

	if err := interceptor(nil, ss, streamInfo, handler); err != nil {
		t.Fatalf("first stream: %v", err)
	}
	if calls != 1 {
		t.Errorf("handler called %d times; want 1", calls)
	}
	if got := store.Len(); got != 1 {
		t.Errorf("store.Len = %d; want 1 (fresh key marked)", got)
	}
}

// TestStreamServerInterceptor_DuplicateKeyReturnsAlreadyExists is the core
// dedup contract — the streaming analogue of the unary duplicate test. A
// second stream opened with the same key within the TTL returns
// codes.AlreadyExists and the handler is NOT invoked a second time. This is
// the at-most-once guarantee that was silently absent from the stream chain
// before sec-pass-3 id 15.
func TestStreamServerInterceptor_DuplicateKeyReturnsAlreadyExists(t *testing.T) {
	store := NewMemoryStore()
	interceptor := StreamServerInterceptor(store, time.Hour)

	calls := 0
	handler := func(_ any, _ grpc.ServerStream) error { calls++; return nil }
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(GRPCMetadataKey, "stream-dup"))
	ss := &fakeServerStream{ctx: ctx}

	if err := interceptor(nil, ss, streamInfo, handler); err != nil {
		t.Fatalf("first stream: %v", err)
	}
	// Second open with the same key — must return AlreadyExists, handler not re-invoked.
	err := interceptor(nil, ss, streamInfo, handler)
	if status.Code(err) != codes.AlreadyExists {
		t.Errorf("duplicate stream: got code %s; want AlreadyExists", status.Code(err))
	}
	if calls != 1 {
		t.Errorf("handler invoked %d times; want 1 (duplicate must NOT re-invoke the stream handler)", calls)
	}
}

// TestStreamServerInterceptor_StoreErrorReturnsInternal verifies a Store.Mark
// error produces codes.Internal and the handler is never invoked.
func TestStreamServerInterceptor_StoreErrorReturnsInternal(t *testing.T) {
	interceptor := StreamServerInterceptor(&failingStore{}, time.Hour)

	calls := 0
	handler := func(_ any, _ grpc.ServerStream) error { calls++; return nil }
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(GRPCMetadataKey, "any-key"))
	ss := &fakeServerStream{ctx: ctx}

	err := interceptor(nil, ss, streamInfo, handler)
	if status.Code(err) != codes.Internal {
		t.Errorf("store error: got code %s; want Internal", status.Code(err))
	}
	if calls != 0 {
		t.Errorf("handler invoked %d times on store error; want 0", calls)
	}
}

// TestStreamServerInterceptor_TransientCodeReleasesKey verifies the
// transient-failure release contract is symmetric with the unary interceptor:
// a transient handler error releases the key so a same-key retry re-opens the
// stream.
func TestStreamServerInterceptor_TransientCodeReleasesKey(t *testing.T) {
	for _, code := range []codes.Code{
		codes.Internal, codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted, codes.Aborted,
	} {
		t.Run(code.String(), func(t *testing.T) {
			store := NewMemoryStore()
			interceptor := StreamServerInterceptor(store, time.Hour)

			calls := 0
			handler := func(_ any, _ grpc.ServerStream) error {
				calls++
				if calls == 1 {
					return status.Error(code, "transient")
				}
				return nil // retry succeeds
			}
			ctx := metadata.NewIncomingContext(context.Background(),
				metadata.Pairs(GRPCMetadataKey, "stream-transient"))
			ss := &fakeServerStream{ctx: ctx}

			if err := interceptor(nil, ss, streamInfo, handler); status.Code(err) != code {
				t.Fatalf("first open: got %s, want %s", status.Code(err), code)
			}
			if got := store.Len(); got != 0 {
				t.Errorf("store.Len after %s: got %d, want 0 (transient releases the key)", code, got)
			}
			// Same-key retry must reach the handler again, not AlreadyExists.
			if err := interceptor(nil, ss, streamInfo, handler); status.Code(err) == codes.AlreadyExists {
				t.Errorf("retry after %s: got AlreadyExists (key burned); transient must release", code)
			}
			if calls != 2 {
				t.Errorf("handler calls: got %d, want 2 (transient + retry)", calls)
			}
		})
	}
}

// TestStreamServerInterceptor_NonTransientCodeKeepsKey confirms the
// asymmetry: a non-transient stream-handler error leaves the key MARKED, so a
// same-key retry is deduplicated (AlreadyExists) rather than re-executed.
func TestStreamServerInterceptor_NonTransientCodeKeepsKey(t *testing.T) {
	store := NewMemoryStore()
	interceptor := StreamServerInterceptor(store, time.Hour)

	handler := func(_ any, _ grpc.ServerStream) error {
		return status.Error(codes.InvalidArgument, "bad input")
	}
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(GRPCMetadataKey, "stream-bad-input"))
	ss := &fakeServerStream{ctx: ctx}

	if err := interceptor(nil, ss, streamInfo, handler); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("got %s, want InvalidArgument", status.Code(err))
	}
	if got := store.Len(); got != 1 {
		t.Errorf("store.Len after InvalidArgument: got %d, want 1 (non-transient caches the key)", got)
	}
	if err := interceptor(nil, ss, streamInfo, handler); status.Code(err) != codes.AlreadyExists {
		t.Errorf("retry after InvalidArgument: got %s, want AlreadyExists (key stays cached)", status.Code(err))
	}
}

// ---------------------------------------------------------------------------
// Principal-scoping tests (sec-pass-3 — gRPC equivalent of HTTP fix)
// ---------------------------------------------------------------------------

// TestUnaryServerInterceptor_PrincipalScoped_CrossCallerIsolation asserts
// the core security property: two different authenticated callers using the
// SAME raw idempotency-key value do NOT collide in the store — peer B
// cannot squat a key that peer A will use and force peer A's RPC to return
// codes.AlreadyExists without the handler executing.
//
// Design property: when intersvcauth.CallerFromContext returns a non-empty
// caller, the store key is prefixed with that caller, so each principal's
// key namespace is disjoint.
func TestUnaryServerInterceptor_PrincipalScoped_CrossCallerIsolation(t *testing.T) {
	store := NewMemoryStore()
	interceptor := UnaryServerInterceptor(store, time.Hour)

	calls := 0
	handler := func(_ context.Context, req any) (any, error) {
		calls++
		return req, nil
	}
	info := &grpc.UnaryServerInfo{FullMethod: idemFullMethod}
	rawKey := "cross-caller-key"

	// Caller A marks the key.
	ctxA := metadata.NewIncomingContext(
		intersvcauth.WithCallerContext(context.Background(), "svc-a"),
		metadata.Pairs(GRPCMetadataKey, rawKey),
	)
	if _, err := interceptor(ctxA, "req", info, handler); err != nil {
		t.Fatalf("caller A first call: %v", err)
	}
	if calls != 1 {
		t.Fatalf("caller A: handler called %d times, want 1", calls)
	}

	// Caller A retries with the same key — should be blocked (AlreadyExists).
	_, err := interceptor(ctxA, "req", info, handler)
	if status.Code(err) != codes.AlreadyExists {
		t.Errorf("caller A retry: got code %s, want AlreadyExists", status.Code(err))
	}
	if calls != 1 {
		t.Errorf("caller A retry: handler called %d times, want 1 (must not re-execute)", calls)
	}

	// Caller B uses the SAME raw key — must NOT be blocked. Before the fix,
	// caller B would receive AlreadyExists because the store saw the same raw
	// key. After the fix, each caller's scoped key is distinct.
	ctxB := metadata.NewIncomingContext(
		intersvcauth.WithCallerContext(context.Background(), "svc-b"),
		metadata.Pairs(GRPCMetadataKey, rawKey),
	)
	if _, err := interceptor(ctxB, "req", info, handler); err != nil {
		t.Errorf("caller B first call with same raw key: got error %v; want nil (different caller, must not be blocked)", err)
	}
	if calls != 2 {
		t.Errorf("caller B: handler called %d times, want 2 (handler must execute for caller B)", calls)
	}

	// Caller B's key is now marked — its own retry is blocked.
	_, err = interceptor(ctxB, "req", info, handler)
	if status.Code(err) != codes.AlreadyExists {
		t.Errorf("caller B retry: got code %s, want AlreadyExists (key marked for caller B)", status.Code(err))
	}
}

// TestUnaryServerInterceptor_PrincipalScoped_NoCallerUsesRawKey asserts that
// when no caller identity is stamped on the context (unauthenticated path —
// intersvcauth not wired, or endpoint opts out), the interceptor falls back to
// deduping on the raw key. This is the no-auth backward-compatibility guarantee.
//
// Design property: the principal-scoping prefix is only applied when
// intersvcauth.CallerFromContext returns a non-empty string; an empty caller
// leaves the key untouched.
func TestUnaryServerInterceptor_PrincipalScoped_NoCallerUsesRawKey(t *testing.T) {
	store := NewMemoryStore()
	interceptor := UnaryServerInterceptor(store, time.Hour)

	calls := 0
	handler := func(_ context.Context, req any) (any, error) { calls++; return req, nil }
	info := &grpc.UnaryServerInfo{FullMethod: idemFullMethod}

	// Unauthenticated context (no caller stamped).
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(GRPCMetadataKey, "anon-key"))

	// First call should succeed.
	if _, err := interceptor(ctx, "req", info, handler); err != nil {
		t.Fatalf("anon first call: %v", err)
	}
	if calls != 1 {
		t.Fatalf("anon first call: handler count=%d, want 1", calls)
	}

	// Second call with same key should be blocked (AlreadyExists).
	_, err := interceptor(ctx, "req", info, handler)
	if status.Code(err) != codes.AlreadyExists {
		t.Errorf("anon retry: got code %s, want AlreadyExists", status.Code(err))
	}
	if calls != 1 {
		t.Errorf("anon retry: handler count=%d, want 1 (must not re-execute)", calls)
	}
}

// TestStreamServerInterceptor_PrincipalScoped_CrossCallerIsolation asserts the
// streaming analogue of the unary cross-caller isolation test: two peers using
// the same raw idempotency-key open independent streams, not the second blocked.
//
// Design property: the same principal-scoping prefix logic from
// UnaryServerInterceptor is applied to StreamServerInterceptor.
func TestStreamServerInterceptor_PrincipalScoped_CrossCallerIsolation(t *testing.T) {
	store := NewMemoryStore()
	interceptor := StreamServerInterceptor(store, time.Hour)

	calls := 0
	handler := func(_ any, _ grpc.ServerStream) error { calls++; return nil }
	rawKey := "stream-cross-caller-key"

	// Caller A marks the key.
	ctxA := metadata.NewIncomingContext(
		intersvcauth.WithCallerContext(context.Background(), "svc-a"),
		metadata.Pairs(GRPCMetadataKey, rawKey),
	)
	ssA := &fakeServerStream{ctx: ctxA}
	if err := interceptor(nil, ssA, streamInfo, handler); err != nil {
		t.Fatalf("caller A first stream: %v", err)
	}
	if calls != 1 {
		t.Fatalf("caller A: handler called %d times, want 1", calls)
	}

	// Caller A retry is blocked.
	if err := interceptor(nil, ssA, streamInfo, handler); status.Code(err) != codes.AlreadyExists {
		t.Errorf("caller A retry: got code %s, want AlreadyExists", status.Code(err))
	}

	// Caller B with the SAME raw key must NOT be blocked.
	ctxB := metadata.NewIncomingContext(
		intersvcauth.WithCallerContext(context.Background(), "svc-b"),
		metadata.Pairs(GRPCMetadataKey, rawKey),
	)
	ssB := &fakeServerStream{ctx: ctxB}
	if err := interceptor(nil, ssB, streamInfo, handler); err != nil {
		t.Errorf("caller B first stream with same raw key: got error %v; want nil (different caller, must not be blocked)", err)
	}
	if calls != 2 {
		t.Errorf("caller B: handler called %d times, want 2", calls)
	}

	// Caller B's key is now marked — its own retry is blocked.
	if err := interceptor(nil, ssB, streamInfo, handler); status.Code(err) != codes.AlreadyExists {
		t.Errorf("caller B retry: got code %s, want AlreadyExists", status.Code(err))
	}
}

// TestStreamServerInterceptor_PrincipalScoped_NoCallerUsesRawKey asserts the
// stream-path backward-compatibility guarantee: when no caller identity is
// stamped on the stream context, the raw key is used unchanged.
//
// Design property: the no-caller fallback is the same for both unary and
// stream interceptors — no behavioral regression on unauthenticated paths.
func TestStreamServerInterceptor_PrincipalScoped_NoCallerUsesRawKey(t *testing.T) {
	store := NewMemoryStore()
	interceptor := StreamServerInterceptor(store, time.Hour)

	calls := 0
	handler := func(_ any, _ grpc.ServerStream) error { calls++; return nil }

	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(GRPCMetadataKey, "anon-stream-key"))
	ss := &fakeServerStream{ctx: ctx}

	if err := interceptor(nil, ss, streamInfo, handler); err != nil {
		t.Fatalf("anon first stream: %v", err)
	}
	if calls != 1 {
		t.Fatalf("anon first stream: handler count=%d, want 1", calls)
	}

	if err := interceptor(nil, ss, streamInfo, handler); status.Code(err) != codes.AlreadyExists {
		t.Errorf("anon stream retry: got code %s, want AlreadyExists", status.Code(err))
	}
	if calls != 1 {
		t.Errorf("anon stream retry: handler count=%d, want 1 (must not re-execute)", calls)
	}
}

// ---------------------------------------------------------------------------
// gRPC idempotency interceptors leak dedup key on handler PANIC
// ---------------------------------------------------------------------------

// TestUnaryServerInterceptor_PanicReleasesKey is the RED-before-GREEN test
// Before the fix, a handler PANIC in UnaryServerInterceptor
// unwound past the transient-release code, leaving the key marked for the full
// TTL. A same-key retry then received codes.AlreadyExists — silent request
// loss. The fix wraps the handler invocation in a closure with a
// defer+recover+re-panic, mirroring the HTTP middleware (http.go:126-156).
//
// Design property: when a unary handler panics, the idempotency key MUST be
// released so the client's same-key retry re-executes the handler. The
// interceptor MUST re-panic so the outer RecoveryInterceptor can still
// convert the panic to codes.Internal for the client.
//
// RED before fix: store.Len() == 1 after the panic (key burned); a same-key
// retry returns codes.AlreadyExists rather than executing the handler.
// GREEN after fix: store.Len() == 0 after the panic (key released).
func TestUnaryServerInterceptor_PanicReleasesKey(t *testing.T) {
	store := NewMemoryStore()
	interceptor := UnaryServerInterceptor(store, time.Hour)

	calls := 0
	panicHandler := func(_ context.Context, _ any) (any, error) {
		calls++
		panic("handler panicked")
	}
	info := &grpc.UnaryServerInfo{FullMethod: idemFullMethod}
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(GRPCMetadataKey, "panic-key"))

	// Call the interceptor with a panicking handler; catch the re-panic.
	func() {
		defer func() { recover() }()
		_, _ = interceptor(ctx, "req", info, panicHandler)
	}()

	// Key MUST be released — store should be empty after the panic.
	if got := store.Len(); got != 0 {
		t.Errorf("store.Len after handler panic: got %d, want 0 (key must be released for retry, #2869)", got)
	}
	if calls != 1 {
		t.Errorf("handler calls: got %d, want 1", calls)
	}

	// Same-key retry must reach the handler again — NOT codes.AlreadyExists.
	calls = 0
	normalHandler := func(_ context.Context, req any) (any, error) { calls++; return req, nil }
	if _, err := interceptor(ctx, "req", info, normalHandler); err != nil {
		t.Errorf("retry after panic: got error %v; want nil (key must be released)", err)
	}
	if calls != 1 {
		t.Errorf("retry after panic: handler calls=%d, want 1 (must not be deduplicated)", calls)
	}
}

// TestStreamServerInterceptor_PanicReleasesKey is the streaming analogue of
// TestUnaryServerInterceptor_PanicReleasesKey. A stream handler
// PANIC must release the idempotency key so a same-key retry can re-open the
// stream, and the interceptor must re-panic so the outer RecoveryInterceptor
// converts it to codes.Internal.
//
// Design property: symmetric with the unary case — panic-safe key release via
// defer+recover+re-panic in StreamServerInterceptor.
//
// RED before fix: store.Len() == 1 after the stream-handler panic; retry is
// codes.AlreadyExists rather than reaching the handler again.
// GREEN after fix: store.Len() == 0 after the panic.
func TestStreamServerInterceptor_PanicReleasesKey(t *testing.T) {
	store := NewMemoryStore()
	interceptor := StreamServerInterceptor(store, time.Hour)

	calls := 0
	panicHandler := func(_ any, _ grpc.ServerStream) error {
		calls++
		panic("stream handler panicked")
	}
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(GRPCMetadataKey, "stream-panic-key"))
	ss := &fakeServerStream{ctx: ctx}

	// Call the interceptor with a panicking handler; catch the re-panic.
	func() {
		defer func() { recover() }()
		_ = interceptor(nil, ss, streamInfo, panicHandler)
	}()

	// Key MUST be released after the panic.
	if got := store.Len(); got != 0 {
		t.Errorf("store.Len after stream handler panic: got %d, want 0 (key must be released, #2869)", got)
	}
	if calls != 1 {
		t.Errorf("stream handler calls: got %d, want 1", calls)
	}

	// Same-key retry must NOT be codes.AlreadyExists.
	calls = 0
	normalHandler := func(_ any, _ grpc.ServerStream) error { calls++; return nil }
	if err := interceptor(nil, ss, streamInfo, normalHandler); err != nil {
		t.Errorf("retry after stream panic: got error %v; want nil (key must be released)", err)
	}
	if calls != 1 {
		t.Errorf("retry after stream panic: handler calls=%d, want 1", calls)
	}
}

// Compile-time check: the returned closure satisfies grpc.StreamServerInterceptor.
var _ grpc.StreamServerInterceptor = StreamServerInterceptor(NewMemoryStore(), time.Hour)

// ---------------------------------------------------------------------------
// GRPCUnaryClientInterceptor must UPSERT not APPEND
// ---------------------------------------------------------------------------

// TestGRPCUnaryClientInterceptor_UpsertNotAppend is the RED-before-GREEN test
// Before the fix, the client interceptor used
// metadata.AppendToOutgoingContext which appends a NEW value to the
// idempotency-key metadata slice. If a prior interceptor or calling code had
// already set idempotency-key in the outgoing context, the server would read
// values[0] (the OLD value), silently ignoring the context-propagated key from
// HTTPMiddleware. The fix must use Set (upsert) so the slice always contains
// exactly one entry equal to the current context key.
//
// Design property: GRPCUnaryClientInterceptor must replace any pre-existing
// idempotency-key outgoing metadata value with the key from the context.
//
// RED before fix: capturedMD[GRPCMetadataKey] has 2 entries (old + new);
// values[0] == "old-manual-key", not "ctx-key".
// GREEN after fix: capturedMD[GRPCMetadataKey] has exactly 1 entry == "ctx-key".
func TestGRPCUnaryClientInterceptor_UpsertNotAppend(t *testing.T) {
	const ctxKey = "ctx-propagated-key"
	const oldKey = "old-manual-key"

	// Context already has an idempotency key (e.g., set by a prior interceptor
	// or manual metadata call before GRPCUnaryClientInterceptor runs).
	ctx := ContextWithIdempotencyKey(context.Background(), ctxKey)
	ctx = metadata.AppendToOutgoingContext(ctx, GRPCMetadataKey, oldKey)

	ci := &captureInvoker{}
	interceptor := GRPCUnaryClientInterceptor()
	err := interceptor(ctx, "/test.Service/Method", nil, nil, nil, ci.invoke)
	if err != nil {
		t.Fatalf("interceptor: unexpected error: %v", err)
	}

	vals := ci.capturedMD.Get(GRPCMetadataKey)
	// Must have exactly one value — the context key, not the old one.
	if len(vals) != 1 {
		t.Errorf("outgoing metadata %q: got %d values %v, want exactly 1 (upsert, not append)", GRPCMetadataKey, len(vals), vals)
	} else if vals[0] != ctxKey {
		t.Errorf("outgoing metadata %q: got %q, want %q (context key must win)", GRPCMetadataKey, vals[0], ctxKey)
	}
}

// TestGRPCUnaryClientInterceptor_UpsertPreservesOtherKeys asserts that the
// upsert fix (replacing the idempotency-key value) does NOT discard other
// outgoing metadata keys. Only the idempotency-key entry is replaced.
func TestGRPCUnaryClientInterceptor_UpsertPreservesOtherKeys(t *testing.T) {
	const ctxKey = "new-idem-key"
	ctx := ContextWithIdempotencyKey(context.Background(), ctxKey)
	ctx = metadata.AppendToOutgoingContext(ctx, GRPCMetadataKey, "stale-idem-key")
	ctx = metadata.AppendToOutgoingContext(ctx, "x-trace-id", "trace-abc")

	ci := &captureInvoker{}
	if err := GRPCUnaryClientInterceptor()(ctx, "/m", nil, nil, nil, ci.invoke); err != nil {
		t.Fatalf("interceptor error: %v", err)
	}

	// idempotency-key must be replaced.
	if vals := ci.capturedMD.Get(GRPCMetadataKey); len(vals) != 1 || vals[0] != ctxKey {
		t.Errorf("idempotency-key: got %v, want [%q]", vals, ctxKey)
	}
	// Other keys must be preserved.
	if vals := ci.capturedMD.Get("x-trace-id"); len(vals) == 0 || vals[0] != "trace-abc" {
		t.Errorf("x-trace-id lost: got %v", vals)
	}
}

// ---------------------------------------------------------------------------
// First-non-empty value extraction for dedup guard
// ---------------------------------------------------------------------------

// TestUnaryServerInterceptor_MultiValueEmptyFirst is the RED-before-GREEN test
// The server interceptor checks `values[0] == ""` as the
// pass-through guard. When a gRPC client (or gateway) sends
// idempotency-key: ["", "real-key"], values[0] is "" and the guard passes
// through the RPC without dedup — a same-key retry then re-executes the
// handler, defeating exactly-once semantics for transactional RPCs.
//
// Design property: the interceptor must scan the values slice for the first
// non-empty entry and use that as the dedup key, rather than always reading
// values[0].
//
// RED before fix: the handler is called twice (dedup bypassed by empty-first).
// GREEN after fix: the second call returns codes.AlreadyExists (dedup works).
func TestUnaryServerInterceptor_MultiValueEmptyFirst(t *testing.T) {
	store := NewMemoryStore()
	interceptor := UnaryServerInterceptor(store, time.Hour)

	calls := 0
	handler := func(_ context.Context, req any) (any, error) {
		calls++
		return req, nil
	}
	info := &grpc.UnaryServerInfo{FullMethod: idemFullMethod}

	// Metadata: ["", "real-key"] — empty first entry, real key second.
	md := metadata.Pairs(GRPCMetadataKey, "", GRPCMetadataKey, "real-key")
	ctx := metadata.NewIncomingContext(context.Background(), md)

	// First call: should execute the handler (real-key is fresh).
	if _, err := interceptor(ctx, "req", info, handler); err != nil {
		t.Fatalf("first call (empty-first multi-value): unexpected error: %v", err)
	}
	if calls != 1 {
		t.Fatalf("first call: handler called %d times, want 1", calls)
	}

	// Second call with same metadata: must return AlreadyExists (key was marked).
	// Pre-fix: values[0]=="" → pass-through → handler called again.
	_, err := interceptor(ctx, "req", info, handler)
	if status.Code(err) != codes.AlreadyExists {
		t.Errorf("second call (duplicate real-key): got code %s, want AlreadyExists (dedup must use first non-empty value)", status.Code(err))
	}
	if calls != 1 {
		t.Errorf("duplicate call: handler invoked %d times, want 1 (must not re-execute)", calls)
	}
}

// TestStreamServerInterceptor_MultiValueEmptyFirst is the stream analogue of
// TestUnaryServerInterceptor_MultiValueEmptyFirst. The stream interceptor
// has the same `values[0] == ""` guard at line 202 of grpc.go, and must be
// fixed identically.
func TestStreamServerInterceptor_MultiValueEmptyFirst(t *testing.T) {
	store := NewMemoryStore()
	interceptor := StreamServerInterceptor(store, time.Hour)

	calls := 0
	handler := func(_ any, _ grpc.ServerStream) error {
		calls++
		return nil
	}

	md := metadata.Pairs(GRPCMetadataKey, "", GRPCMetadataKey, "real-stream-key")
	ctx := metadata.NewIncomingContext(context.Background(), md)
	ss := &fakeServerStream{ctx: ctx}

	// First call should succeed.
	if err := interceptor(nil, ss, streamInfo, handler); err != nil {
		t.Fatalf("first stream (empty-first multi-value): unexpected error: %v", err)
	}
	if calls != 1 {
		t.Fatalf("first stream: handler called %d times, want 1", calls)
	}

	// Second call must return AlreadyExists.
	err := interceptor(nil, ss, streamInfo, handler)
	if status.Code(err) != codes.AlreadyExists {
		t.Errorf("duplicate stream (empty-first): got code %s, want AlreadyExists", status.Code(err))
	}
	if calls != 1 {
		t.Errorf("duplicate stream: handler invoked %d times, want 1", calls)
	}
}

// =============================================================================
// UnaryServerInterceptor / StreamServerInterceptor nil-Store must panic
// =============================================================================

// TestUnaryServerInterceptor_NilStorePanics pins the fail-fast contract for
// passing a nil Store to UnaryServerInterceptor must panic
// immediately at construction time, not defer a nil-dereference to the first
// incoming RPC. The pattern is consistent with uploads.NewHandler which also
// fails fast on nil Storage.
func TestUnaryServerInterceptor_NilStorePanics(t *testing.T) {
	didPanic := false
	func() {
		defer func() {
			if r := recover(); r != nil {
				didPanic = true
			}
		}()
		_ = UnaryServerInterceptor(nil, time.Hour)
	}()
	if !didPanic {
		t.Errorf("UnaryServerInterceptor(nil, ...) should panic at construction time, not at first RPC (#2825)")
	}
}

// TestStreamServerInterceptor_NilStorePanics pins the fail-fast contract for
// passing a nil Store to StreamServerInterceptor must panic
// immediately at construction time, not defer a nil-dereference to the first
// incoming stream.
func TestStreamServerInterceptor_NilStorePanics(t *testing.T) {
	didPanic := false
	func() {
		defer func() {
			if r := recover(); r != nil {
				didPanic = true
			}
		}()
		_ = StreamServerInterceptor(nil, time.Hour)
	}()
	if !didPanic {
		t.Errorf("StreamServerInterceptor(nil, ...) should panic at construction time, not at first stream (#2825)")
	}
}
