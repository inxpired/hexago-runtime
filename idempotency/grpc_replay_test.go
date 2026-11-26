package idempotency

// grpc_replay_test.go — UnaryServerInterceptor over a TwoPhaseStore
// replays the recorded outcome of a COMPLETED call (the protobuf reply,
// or a non-transient status) to a same-key retry (#5430), with the
// idempotent-replayed response header. AlreadyExists stays for an
// in-flight duplicate, another method's record, a reply that cannot be
// replayed, a legacy store, and every stream duplicate.

import (
	"context"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const protoUpperMethod = "/idempotency.test.ProtoService/Upper"

// protoUpperServer is a bufconn gRPC service with one unary method that
// speaks real protobuf (wrapperspb.StringValue) through the default
// codec, so a replay is observed exactly as a client sees it.
type protoUpperServer struct {
	calls atomic.Int32
	fail  error // returned instead of a reply when non-nil
}

func (s *protoUpperServer) handle(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	in := new(wrapperspb.StringValue)
	if err := dec(in); err != nil {
		return nil, err
	}
	h := func(_ context.Context, req any) (any, error) {
		s.calls.Add(1)
		if s.fail != nil {
			return nil, s.fail
		}
		return wrapperspb.String(strings.ToUpper(req.(*wrapperspb.StringValue).GetValue())), nil
	}
	return interceptor(ctx, in, &grpc.UnaryServerInfo{FullMethod: protoUpperMethod}, h)
}

// dialProtoUpper starts srv behind interceptor and returns a client conn.
func dialProtoUpper(t *testing.T, srv *protoUpperServer, interceptor grpc.UnaryServerInterceptor) *grpc.ClientConn {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	s := grpc.NewServer(grpc.UnaryInterceptor(interceptor))
	s.RegisterService(&grpc.ServiceDesc{
		ServiceName: "idempotency.test.ProtoService",
		HandlerType: (*any)(nil),
		Methods:     []grpc.MethodDesc{{MethodName: "Upper", Handler: srv.handle}},
		Metadata:    "grpc_replay_test.go",
	}, srv)
	t.Cleanup(s.Stop)
	go func() { _ = s.Serve(lis) }()
	conn, err := grpc.NewClient("passthrough:///bufconn",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// testScopeToken is the end-user scope token the replay tests forward so
// that their store keys are principal-bound and a completed duplicate can
// be replayed (#5559). The server does not verify it; any valid value
// binds the record to that token.
const testScopeToken = "scope-token-of-u-test"

// boundMD is the incoming metadata of a call carrying key and the test
// end-user scope token.
func boundMD(key string) metadata.MD {
	return metadata.Pairs(GRPCMetadataKey, key, GRPCUserScopeMetadataKey, testScopeToken)
}

// callUpper invokes Upper with the idempotency key (and the test
// end-user scope token) and returns the reply, the response header
// metadata and the error.
func callUpper(t *testing.T, conn *grpc.ClientConn, key, in string) (*wrapperspb.StringValue, metadata.MD, error) {
	t.Helper()
	ctx := metadata.NewOutgoingContext(context.Background(), boundMD(key))
	var header metadata.MD
	reply := new(wrapperspb.StringValue)
	err := conn.Invoke(ctx, protoUpperMethod, wrapperspb.String(in), reply, grpc.Header(&header))
	return reply, header, err
}

// TestUnaryServerInterceptor_CompletedDuplicateReplaysReply is the #5430
// gRPC regression: the retry of a completed call gets the recorded reply
// (and the replay header) and the handler runs once. Before the fix the
// retry got codes.AlreadyExists, which a client treats as final.
func TestUnaryServerInterceptor_CompletedDuplicateReplaysReply(t *testing.T) {
	srv := &protoUpperServer{}
	conn := dialProtoUpper(t, srv, UnaryServerInterceptor(NewMemoryStore(), time.Hour))

	first, header, err := callUpper(t, conn, "k-charge", "charge")
	if err != nil || first.GetValue() != "CHARGE" {
		t.Fatalf("first call = %v, %v; want CHARGE", first, err)
	}
	if got := header.Get(GRPCReplayedMetadataKey); len(got) != 0 {
		t.Fatalf("first call carried %s=%v; want no replay marker", GRPCReplayedMetadataKey, got)
	}
	// The retry's request body differs: only the key and method count.
	replay, header, err := callUpper(t, conn, "k-charge", "something else")
	if err != nil {
		t.Fatalf("retry of a completed call = %v; want the replayed reply", err)
	}
	if !proto.Equal(replay, first) {
		t.Errorf("replayed reply = %v, want %v", replay, first)
	}
	if got := header.Get(GRPCReplayedMetadataKey); len(got) != 1 || got[0] != "true" {
		t.Errorf("replay header %s = %v, want [true]", GRPCReplayedMetadataKey, got)
	}
	if n := srv.calls.Load(); n != 1 {
		t.Errorf("handler calls = %d, want 1", n)
	}
}

// TestUnaryServerInterceptor_CompletedInvalidArgumentReplaysStatus: a
// completed non-transient error is replayed with its code and message.
func TestUnaryServerInterceptor_CompletedInvalidArgumentReplaysStatus(t *testing.T) {
	srv := &protoUpperServer{fail: status.Error(codes.InvalidArgument, "amount must be positive")}
	conn := dialProtoUpper(t, srv, UnaryServerInterceptor(NewMemoryStore(), time.Hour))
	if _, _, err := callUpper(t, conn, "k-bad", "x"); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("first call = %v, want InvalidArgument", err)
	}
	_, header, err := callUpper(t, conn, "k-bad", "x")
	st := status.Convert(err)
	if st.Code() != codes.InvalidArgument || st.Message() != "amount must be positive" {
		t.Errorf("retry = %v; want the replayed InvalidArgument \"amount must be positive\"", err)
	}
	if got := header.Get(GRPCReplayedMetadataKey); len(got) != 1 || got[0] != "true" {
		t.Errorf("replay header %s = %v, want [true]", GRPCReplayedMetadataKey, got)
	}
	if n := srv.calls.Load(); n != 1 {
		t.Errorf("handler calls = %d, want 1", n)
	}
}

// unaryDirect drives the interceptor without a server: method names the
// RPC, handler counts its calls. Every call carries the test end-user
// scope token, so its record is principal-bound (#5559).
func unaryDirect(store Store, method string, handler grpc.UnaryHandler) func(key string) (any, error) {
	interceptor := UnaryServerInterceptor(store, time.Hour)
	return func(key string) (any, error) {
		ctx := metadata.NewIncomingContext(context.Background(), boundMD(key))
		return interceptor(ctx, wrapperspb.String("in"), &grpc.UnaryServerInfo{FullMethod: method}, handler)
	}
}

// boundGRPCKey is the store key unaryDirect uses for key (no caller).
func boundGRPCKey(key string) string { return clientKey{key: key, scope: testScopeToken}.storeKey() }

// TestUnaryServerInterceptor_MethodMismatchAlreadyExists: a key completed
// by one method is never answered with that method's reply on another.
func TestUnaryServerInterceptor_MethodMismatchAlreadyExists(t *testing.T) {
	store := NewMemoryStore()
	calls := 0
	h := func(context.Context, any) (any, error) { calls++; return wrapperspb.String("secret"), nil }
	if _, err := unaryDirect(store, "/svc.A/Charge", h)("k-mm"); err != nil {
		t.Fatal(err)
	}
	resp, err := unaryDirect(store, "/svc.B/Refund", h)("k-mm")
	if st := status.Convert(err); st.Code() != codes.AlreadyExists || !strings.Contains(st.Message(), "different request") || resp != nil {
		t.Errorf("other method with a completed key = %v, %v; want AlreadyExists (different request) and no reply", resp, err)
	}
	if calls != 1 {
		t.Errorf("handler calls = %d, want 1", calls)
	}
}

// TestUnaryServerInterceptor_UnreplayableReplyAlreadyExists: a reply that
// is not a protobuf message, one over MaxReplayBodyBytes, or a recorded
// type the registry does not know still completes the key but answers
// the retry with AlreadyExists (the pre-#5430 answer).
func TestUnaryServerInterceptor_UnreplayableReplyAlreadyExists(t *testing.T) {
	big := wrapperspb.Bytes(make([]byte, MaxReplayBodyBytes+1))
	cases := map[string]any{
		"non-proto reply":      "plain string",
		"reply over the cap":   big,
		"nil reply on success": nil,
	}
	for label, reply := range cases {
		t.Run(label, func(t *testing.T) {
			calls := 0
			call := unaryDirect(NewMemoryStore(), protoUpperMethod, func(context.Context, any) (any, error) { calls++; return reply, nil })
			if _, err := call("k-nr"); err != nil {
				t.Fatal(err)
			}
			if _, err := call("k-nr"); status.Code(err) != codes.AlreadyExists {
				t.Errorf("retry = %v, want AlreadyExists", err)
			}
			if calls != 1 {
				t.Errorf("handler calls = %d, want 1", calls)
			}
		})
	}
	// The seeded records below carry the caller's own binding, so the
	// AlreadyExists comes from the record itself, not a missing principal.
	bound := grpcPrincipal("", testScopeToken)
	fp := grpcFingerprint(protoUpperMethod)
	t.Run("unregistered reply type", func(t *testing.T) {
		store := NewMemoryStore()
		rec := replayRecord{V: replayRecordVersion, K: replayKindGRPC, P: bound, FP: fp, T: "no.such.Message", R: []byte{}}
		seedCompleted(t, store, boundGRPCKey("k-nr"), rec.encode())
		calls := 0
		call := unaryDirect(store, protoUpperMethod, func(context.Context, any) (any, error) { calls++; return nil, nil })
		if _, err := call("k-nr"); status.Code(err) != codes.AlreadyExists || calls != 0 {
			t.Errorf("retry over an unregistered type = %v (calls=%d); want AlreadyExists and no run", err, calls)
		}
	})
	t.Run("HTTP or consumer record", func(t *testing.T) {
		store := NewMemoryStore()
		seedCompleted(t, store, boundGRPCKey("k-nr"), replayRecord{V: replayRecordVersion, K: replayKindHTTP, P: bound, FP: fp, S: 200}.encode())
		call := unaryDirect(store, protoUpperMethod, func(context.Context, any) (any, error) { return nil, nil })
		if _, err := call("k-nr"); status.Code(err) != codes.AlreadyExists {
			t.Errorf("retry over an HTTP record = %v, want AlreadyExists", err)
		}
	})
	// Positive control: a valid record seeded the same way IS replayed.
	t.Run("valid bound record replays", func(t *testing.T) {
		store := NewMemoryStore()
		reply, err := proto.Marshal(wrapperspb.String("seeded"))
		if err != nil {
			t.Fatal(err)
		}
		seedCompleted(t, store, boundGRPCKey("k-nr"), replayRecord{V: replayRecordVersion, K: replayKindGRPC, P: bound, FP: fp, T: "google.protobuf.StringValue", R: reply}.encode())
		call := unaryDirect(store, protoUpperMethod, func(context.Context, any) (any, error) {
			t.Error("handler ran over a completed key")
			return nil, nil
		})
		if resp, err := call("k-nr"); err != nil || !proto.Equal(resp.(proto.Message), wrapperspb.String("seeded")) {
			t.Errorf("retry over a valid bound record = %v, %v; want the seeded reply", resp, err)
		}
	})
}

// TestUnaryServerInterceptor_TwoPhaseInFlightAlreadyExists: a duplicate
// while the first call still runs gets AlreadyExists; once the first call
// completes, the next duplicate gets the replay.
func TestUnaryServerInterceptor_TwoPhaseInFlightAlreadyExists(t *testing.T) {
	store := NewMemoryStore()
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	call := unaryDirect(store, protoUpperMethod, func(context.Context, any) (any, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		return wrapperspb.String("done"), nil
	})
	done := make(chan error, 1)
	go func() { _, err := call("k-flight"); done <- err }()
	<-started
	if _, err := call("k-flight"); status.Code(err) != codes.AlreadyExists {
		t.Errorf("in-flight duplicate = %v, want AlreadyExists", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	resp, err := call("k-flight")
	if err != nil || !proto.Equal(resp.(proto.Message), wrapperspb.String("done")) {
		t.Errorf("duplicate after completion = %v, %v; want the replayed reply", resp, err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("handler calls = %d, want 1", n)
	}
}

// TestUnaryServerInterceptor_TwoPhaseTransientAndPanicAbort: transient
// codes and panics abort the lease, so the retry re-executes.
func TestUnaryServerInterceptor_TwoPhaseTransientAndPanicAbort(t *testing.T) {
	store := NewMemoryStore()
	calls := 0
	call := unaryDirect(store, protoUpperMethod, func(context.Context, any) (any, error) {
		calls++
		switch calls {
		case 1:
			return nil, status.Error(codes.Unavailable, "db down")
		case 2:
			panic("boom")
		}
		return wrapperspb.String("ok"), nil
	})
	if _, err := call("k-abort"); status.Code(err) != codes.Unavailable {
		t.Fatalf("first = %v, want Unavailable", err)
	}
	func() {
		defer func() {
			if r := recover(); r != "boom" {
				t.Errorf("recovered %v, want the re-raised \"boom\"", r)
			}
		}()
		_, _ = call("k-abort")
	}()
	if _, err := call("k-abort"); err != nil {
		t.Fatalf("third = %v, want success after two aborted attempts", err)
	}
	if calls != 3 || store.Len() != 1 {
		t.Errorf("calls=%d store.Len=%d; want 3 runs and one completed record", calls, store.Len())
	}
}

// TestUnaryServerInterceptor_TwoPhaseBeginErrorIsInternal: a Begin
// failure is codes.Internal and the handler does not run.
func TestUnaryServerInterceptor_TwoPhaseBeginErrorIsInternal(t *testing.T) {
	calls := 0
	call := unaryDirect(failingBeginStore{MemoryStore: NewMemoryStore()}, protoUpperMethod, func(context.Context, any) (any, error) { calls++; return nil, nil })
	if _, err := call("k-err"); status.Code(err) != codes.Internal || calls != 0 {
		t.Errorf("Begin error = %v (calls=%d); want Internal and no run", err, calls)
	}
}

// TestUnaryServerInterceptor_LegacyStoreKeepsAlreadyExists pins the
// pre-#5430 contract for a custom store without TwoPhaseStore: no replay,
// AlreadyExists for every duplicate; transient codes and panics release.
func TestUnaryServerInterceptor_LegacyStoreKeepsAlreadyExists(t *testing.T) {
	store := newLegacyMarkStore()
	calls := 0
	call := unaryDirect(store, protoUpperMethod, func(context.Context, any) (any, error) {
		calls++
		switch calls {
		case 1:
			return nil, status.Error(codes.Unavailable, "db down")
		case 2:
			panic("boom")
		}
		return wrapperspb.String("ok"), nil
	})
	_, _ = call("k-legacy")
	func() {
		defer func() { _ = recover() }()
		_, _ = call("k-legacy")
	}()
	if _, err := call("k-legacy"); err != nil {
		t.Fatalf("third = %v, want success after two released attempts", err)
	}
	if _, err := call("k-legacy"); status.Code(err) != codes.AlreadyExists {
		t.Errorf("duplicate on a legacy store = %v, want AlreadyExists (no replay)", err)
	}
	if calls != 3 {
		t.Errorf("handler calls = %d, want 3", calls)
	}
}

// TestStreamServerInterceptor_CompletedDuplicateStillAlreadyExists:
// streams cannot be replayed, so on a TwoPhaseStore every duplicate stream
// open — in flight or completed, even of a principal-bound key (#5559) —
// is AlreadyExists; a transient close or a panic aborts the lease.
func TestStreamServerInterceptor_CompletedDuplicateStillAlreadyExists(t *testing.T) {
	for label, store := range map[string]lenStore{"two-phase": NewMemoryStore(), "legacy": newLegacyMarkStore()} {
		t.Run(label, func(t *testing.T) {
			interceptor := StreamServerInterceptor(store, time.Hour)
			open := func(handler grpc.StreamHandler) error {
				ctx := metadata.NewIncomingContext(context.Background(), boundMD("k-stream"))
				return interceptor(nil, &fakeServerStream{ctx: ctx}, streamInfo, handler)
			}
			calls := 0
			transient := func(any, grpc.ServerStream) error { calls++; return status.Error(codes.Unavailable, "down") }
			panicking := func(any, grpc.ServerStream) error { calls++; panic("boom") }
			ok := func(any, grpc.ServerStream) error { calls++; return nil }

			if err := open(transient); status.Code(err) != codes.Unavailable {
				t.Fatalf("transient open = %v", err)
			}
			func() {
				defer func() {
					if r := recover(); r != "boom" {
						t.Errorf("recovered %v, want the re-raised \"boom\"", r)
					}
				}()
				_ = open(panicking)
			}()
			if store.Len() != 0 {
				t.Errorf("store.Len after a transient close and a panic = %d, want 0", store.Len())
			}
			if err := open(ok); err != nil {
				t.Fatalf("third open = %v", err)
			}
			if err := open(ok); status.Code(err) != codes.AlreadyExists {
				t.Errorf("duplicate stream after completion = %v, want AlreadyExists", err)
			}
			if calls != 3 {
				t.Errorf("handler calls = %d, want 3", calls)
			}
		})
	}
}

// TestStreamServerInterceptor_TwoPhaseInFlightAndErrors: an in-flight
// duplicate stream is AlreadyExists, and a Begin failure is Internal.
func TestStreamServerInterceptor_TwoPhaseInFlightAndErrors(t *testing.T) {
	interceptor := StreamServerInterceptor(NewMemoryStore(), time.Hour)
	ctx := metadata.NewIncomingContext(context.Background(), boundMD("k-sflight"))
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- interceptor(nil, &fakeServerStream{ctx: ctx}, streamInfo, func(any, grpc.ServerStream) error {
			close(started)
			<-release
			return nil
		})
	}()
	<-started
	if err := interceptor(nil, &fakeServerStream{ctx: ctx}, streamInfo, func(any, grpc.ServerStream) error { return nil }); status.Code(err) != codes.AlreadyExists {
		t.Errorf("in-flight duplicate stream = %v, want AlreadyExists", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	failing := StreamServerInterceptor(failingBeginStore{MemoryStore: NewMemoryStore()}, time.Hour)
	if err := failing(nil, &fakeServerStream{ctx: ctx}, streamInfo, func(any, grpc.ServerStream) error { return nil }); status.Code(err) != codes.Internal {
		t.Errorf("Begin error on a stream = %v, want Internal", err)
	}
}

// TestUnaryServerInterceptor_ReplayedStatusDropsDetails pins a documented
// replay limit (#5430): a completed non-transient error is replayed with
// its recorded code and message only. The original status details are
// not part of the record, so the replayed status carries none.
func TestUnaryServerInterceptor_ReplayedStatusDropsDetails(t *testing.T) {
	st, err := status.New(codes.FailedPrecondition, "card declined").WithDetails(wrapperspb.String("issuer: do-not-honor"))
	if err != nil {
		t.Fatalf("build status with details: %v", err)
	}
	calls := 0
	call := unaryDirect(NewMemoryStore(), protoUpperMethod, func(context.Context, any) (any, error) {
		calls++
		return nil, st.Err()
	})
	if _, err := call("k-details"); len(status.Convert(err).Details()) != 1 {
		t.Fatalf("first call = %v; want the handler's status with its one detail", err)
	}
	_, err = call("k-details")
	got := status.Convert(err)
	if got.Code() != codes.FailedPrecondition || got.Message() != "card declined" {
		t.Fatalf("replay = %v; want the recorded FailedPrecondition \"card declined\"", err)
	}
	if d := got.Details(); len(d) != 0 {
		t.Errorf("replayed status details = %v; want none (details are not recorded)", d)
	}
	if calls != 1 {
		t.Errorf("handler calls = %d, want 1", calls)
	}
}
