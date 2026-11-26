package idempotency

// grpc_server_user_binding_test.go — #5563: a gRPC server that
// authenticates end users itself (a server interceptor stamps
// authn.WithUserID before UnaryServerInterceptor runs) and opts in with
// WithGRPCUserReplayBinding binds a completed call's replay record to that
// user, so the user's own lost-reply retry is replayed. The store key is
// unchanged (the user is NOT folded into it), so two users presenting one
// key still share an entry: the second gets codes.AlreadyExists, never the
// first user's reply. The default (no option) is pinned in
// grpc_server_user_optin_test.go.

import (
	"context"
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

// serverUserCall runs one unary call through server with raw key key. The
// server context carries the intersvcauth caller (when non-empty) and the
// end user uid stamped by a server-side auth interceptor (when
// non-empty); scope, when non-empty, is a forwarded end-user scope token.
// The request names who asked, so replyEcho answers "reply-for-<asker>".
func serverUserCall(server grpc.UnaryServerInterceptor, caller, uid, scope, key, asker string, h grpc.UnaryHandler) (any, error) {
	ctx := context.Background()
	if caller != "" {
		ctx = intersvcauth.WithCallerContext(ctx, caller)
	}
	if uid != "" {
		ctx = authn.WithUserID(ctx, uid)
	}
	md := metadata.Pairs(GRPCMetadataKey, key)
	if scope != "" {
		md.Append(GRPCUserScopeMetadataKey, scope)
	}
	ctx = metadata.NewIncomingContext(ctx, md)
	return server(ctx, wrapperspb.String(asker), &grpc.UnaryServerInfo{FullMethod: protoUpperMethod}, h)
}

// assertGRPCNoLeak fails unless (resp, err) is the plain AlreadyExists
// duplicate answer with no reply attached.
func assertGRPCNoLeak(t *testing.T, resp any, err error) {
	t.Helper()
	if st := status.Convert(err); st.Code() != codes.AlreadyExists || st.Message() != "duplicate idempotency key" {
		t.Errorf("err = %v; want AlreadyExists \"duplicate idempotency key\"", err)
	}
	if resp != nil {
		t.Errorf("received a reply %v; want none (it would be another principal's)", resp)
	}
}

// TestUnaryServerInterceptor_ServerUserBindsReplay_5563: a call whose
// server context carries an authenticated end user, and no scope token,
// is principal-bound on a server that opted in: the same user's same-key
// retry gets the recorded reply and the handler runs once. Without the
// option the retry gets AlreadyExists, because only a scope token counts
// as a binding.
func TestUnaryServerInterceptor_ServerUserBindsReplay_5563(t *testing.T) {
	for _, caller := range []string{"", "svc-a"} {
		t.Run("caller="+caller, func(t *testing.T) {
			calls := map[string]int{}
			server := serverUserOptIn(NewMemoryStore())
			first, err := serverUserCall(server, caller, "alice", "", "k-1", "alice", replyEcho(calls))
			if err != nil || !proto.Equal(first.(proto.Message), wrapperspb.String("reply-for-alice")) {
				t.Fatalf("alice first = %v, %v", first, err)
			}
			replay, err := serverUserCall(server, caller, "alice", "", "k-1", "alice", replyEcho(calls))
			if err != nil {
				t.Fatalf("alice retry = %v; want the replayed reply", err)
			}
			if !proto.Equal(replay.(proto.Message), first.(proto.Message)) {
				t.Errorf("alice retry = %v; want the replayed %v", replay, first)
			}
			if calls["alice"] != 1 {
				t.Errorf("handler calls = %v; want alice:1", calls)
			}
		})
	}
}

// TestUnaryServerInterceptor_ServerUserReplayNeverCrossesUsers_5563 is the
// cross-principal negative: the user is not part of the store key, so bob
// presenting alice's key meets alice's completed record. He must get
// AlreadyExists with no reply, his handler must not run, and alice's own
// retry is still replayed.
func TestUnaryServerInterceptor_ServerUserReplayNeverCrossesUsers_5563(t *testing.T) {
	for _, caller := range []string{"", "svc-a"} {
		t.Run("caller="+caller, func(t *testing.T) {
			calls := map[string]int{}
			server := serverUserOptIn(NewMemoryStore())
			if _, err := serverUserCall(server, caller, "alice", "", "shared", "alice", replyEcho(calls)); err != nil {
				t.Fatalf("alice first = %v", err)
			}
			resp, err := serverUserCall(server, caller, "bob", "", "shared", "bob", replyEcho(calls))
			assertGRPCNoLeak(t, resp, err)
			// An unbound call (no user, no token) meets the same record.
			resp, err = serverUserCall(server, caller, "", "", "shared", "anon", replyEcho(calls))
			assertGRPCNoLeak(t, resp, err)
			if calls["bob"] != 0 || calls["anon"] != 0 || calls["alice"] != 1 {
				t.Errorf("handler calls = %v; want alice:1 bob:0 anon:0", calls)
			}
			replay, err := serverUserCall(server, caller, "alice", "", "shared", "alice", replyEcho(calls))
			if err != nil || !proto.Equal(replay.(proto.Message), wrapperspb.String("reply-for-alice")) {
				t.Errorf("alice retry = %v, %v; want her replayed reply", replay, err)
			}
		})
	}
}

// TestUnaryServerInterceptor_ServerUserAndScopeTokenBothBind_5563: when a
// call carries a scope token AND a server-authenticated user, the binding
// folds both. The token is part of the store key and the user is not, so
// bob sending alice's token meets her record: no replay. A token-only call
// (no server user) is a different binding too.
func TestUnaryServerInterceptor_ServerUserAndScopeTokenBothBind_5563(t *testing.T) {
	calls := map[string]int{}
	server := serverUserOptIn(NewMemoryStore())
	if _, err := serverUserCall(server, "svc-a", "alice", "tok-T", "k-1", "alice", replyEcho(calls)); err != nil {
		t.Fatalf("alice first = %v", err)
	}
	resp, err := serverUserCall(server, "svc-a", "bob", "tok-T", "k-1", "bob", replyEcho(calls))
	assertGRPCNoLeak(t, resp, err)
	resp, err = serverUserCall(server, "svc-a", "", "tok-T", "k-1", "token-only", replyEcho(calls))
	assertGRPCNoLeak(t, resp, err)
	replay, err := serverUserCall(server, "svc-a", "alice", "tok-T", "k-1", "alice", replyEcho(calls))
	if err != nil || !proto.Equal(replay.(proto.Message), wrapperspb.String("reply-for-alice")) {
		t.Errorf("alice retry = %v, %v; want her replayed reply", replay, err)
	}
	if calls["alice"] != 1 || calls["bob"] != 0 || calls["token-only"] != 0 {
		t.Errorf("handler calls = %v; want alice:1 bob:0 token-only:0", calls)
	}
}

// TestUnaryServerInterceptor_ServerUserBindingIsDistinctFromScopeToken_5563
// checks the bindings themselves, with seeded records under the IDENTICAL
// store key a live request uses (a live-only test would pass on store-key
// separation alone). A scope token is client-controlled metadata, so a
// token that spells a user ID must never match that user's binding, and
// the other way round.
func TestUnaryServerInterceptor_ServerUserBindingIsDistinctFromScopeToken_5563(t *testing.T) {
	reply, err := proto.Marshal(wrapperspb.String("secret-of-alice"))
	if err != nil {
		t.Fatal(err)
	}
	record := func(principal string) []byte {
		return replayRecord{V: replayRecordVersion, K: replayKindGRPC, P: principal, FP: grpcFingerprint(protoUpperMethod), T: "google.protobuf.StringValue", R: reply}.encode()
	}
	cases := []struct {
		name               string
		storeKey           string
		bound              string // the binding the seeded record carries
		caller, uid, scope string // the live call that meets it
	}{
		{
			name:     "token spelling a user meets the user's record",
			storeKey: clientKey{caller: "svc-a", key: "k", scope: "alice"}.storeKey(),
			bound:    grpcUserPrincipal("svc-a", "", "alice"),
			caller:   "svc-a", scope: "alice",
		},
		{
			name:     "user meets a record bound to a token spelling them",
			storeKey: clientKey{caller: "svc-a", key: "k"}.storeKey(),
			bound:    grpcPrincipal("svc-a", "alice"),
			caller:   "svc-a", uid: "alice",
		},
		{
			name:     "user meets another caller's record for the same user",
			storeKey: clientKey{caller: "svc-a", key: "k"}.storeKey(),
			bound:    grpcUserPrincipal("svc-b", "", "alice"),
			caller:   "svc-a", uid: "alice",
		},
		{
			name:     "unbound call meets a user's record",
			storeKey: clientKey{caller: "svc-a", key: "k"}.storeKey(),
			bound:    grpcUserPrincipal("svc-a", "", "alice"),
			caller:   "svc-a",
		},
		{
			name:     "user without the token meets the user-and-token record",
			storeKey: clientKey{caller: "svc-a", key: "k", scope: "tok"}.storeKey(),
			bound:    grpcUserPrincipal("svc-a", "tok", "alice"),
			caller:   "svc-a", uid: "mallory", scope: "tok",
		},
	}
	for _, tc := range cases {
		for cfg, opts := range map[string][]ServerOption{"opted-in": {WithGRPCUserReplayBinding()}, "default": nil} {
			t.Run(tc.name+"/"+cfg, func(t *testing.T) {
				store := NewMemoryStore()
				seedCompleted(t, store, tc.storeKey, record(tc.bound))
				ran := false
				resp, err := serverUserCall(UnaryServerInterceptor(store, time.Hour, opts...), tc.caller, tc.uid, tc.scope, "k", "x", func(context.Context, any) (any, error) {
					ran = true
					return wrapperspb.String("fresh"), nil
				})
				assertGRPCNoLeak(t, resp, err)
				if ran {
					t.Error("handler ran over a completed key")
				}
			})
		}
	}
	if grpcUserPrincipal("svc-a", "", "alice") == grpcPrincipal("svc-a", "alice") {
		t.Error("a server-authenticated user and a scope token share a binding")
	}
}

// TestUnaryServerInterceptor_ServerUserReplayIsChargedPerUser_5563: a
// record bound to a server-authenticated user is charged to that user's
// share of the replay budget (with the calling service), not to the
// calling service alone. Directly authenticated calls usually have no
// calling service, so a caller-only share would put every user in one
// bucket and let one user's records stop every other user's replay.
func TestUnaryServerInterceptor_ServerUserReplayIsChargedPerUser_5563(t *testing.T) {
	probe := replayRecord{V: replayRecordVersion, K: replayKindGRPC, P: grpcUserPrincipal("", "", "alice"), FP: grpcFingerprint(protoUpperMethod), T: "google.protobuf.StringValue", R: []byte("0123456789abcdefghij")}
	one := int64(len(probe.encode())) + replayChargeOverhead
	withReplayBudget(t, newReplayBudget(64*one, one+one/2, time.Now)) // one record per principal
	calls := map[string]int{}
	server := serverUserOptIn(NewMemoryStore())
	for _, k := range []string{"a-1", "a-2"} {
		if _, err := serverUserCall(server, "", "alice", "", k, "alice", replyEcho(calls)); err != nil {
			t.Fatalf("alice %s = %v", k, err)
		}
	}
	// alice's second record did not fit her share: completed, not replayable.
	resp, err := serverUserCall(server, "", "alice", "", "a-2", "alice", replyEcho(calls))
	assertGRPCNoLeak(t, resp, err)
	// bob has his own share.
	if _, err := serverUserCall(server, "", "bob", "", "b-1", "bob", replyEcho(calls)); err != nil {
		t.Fatalf("bob first = %v", err)
	}
	replay, err := serverUserCall(server, "", "bob", "", "b-1", "bob", replyEcho(calls))
	if err != nil || !proto.Equal(replay.(proto.Message), wrapperspb.String("reply-for-bob")) {
		t.Errorf("bob retry = %v, %v; want his replayed reply (his own budget share)", replay, err)
	}
}

// TestUnaryServerInterceptor_ServerUserReplayOverTheWire_5563 runs the
// binding through a real gRPC server whose own auth interceptor stamps the
// end user before the idempotency interceptor: alice's retry carries the
// replay header, bob's same-key call gets AlreadyExists.
func TestUnaryServerInterceptor_ServerUserReplayOverTheWire_5563(t *testing.T) {
	const userMD = "x-test-user"
	idem := serverUserOptIn(NewMemoryStore())
	authThenIdem := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		if u := md.Get(userMD); len(u) == 1 {
			ctx = authn.WithUserID(ctx, u[0])
		}
		return idem(ctx, req, info, h)
	}
	srv := &protoUpperServer{}
	conn := dialProtoUpper(t, srv, authThenIdem)
	call := func(uid string) (*wrapperspb.StringValue, metadata.MD, error) {
		ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(GRPCMetadataKey, "k-wire", userMD, uid))
		var header metadata.MD
		reply := new(wrapperspb.StringValue)
		err := conn.Invoke(ctx, protoUpperMethod, wrapperspb.String(uid), reply, grpc.Header(&header))
		return reply, header, err
	}
	if first, _, err := call("alice"); err != nil || first.GetValue() != "ALICE" {
		t.Fatalf("alice first = %v, %v", first, err)
	}
	replay, header, err := call("alice")
	if err != nil || replay.GetValue() != "ALICE" {
		t.Fatalf("alice retry = %v, %v; want the replayed ALICE", replay, err)
	}
	if got := header.Get(GRPCReplayedMetadataKey); len(got) != 1 || got[0] != "true" {
		t.Errorf("replay header %s = %v, want [true]", GRPCReplayedMetadataKey, got)
	}
	bob, _, err := call("bob")
	if st := status.Convert(err); st.Code() != codes.AlreadyExists || st.Message() != "duplicate idempotency key" {
		t.Errorf("bob = %v, %v; want AlreadyExists", bob, err)
	}
	if bob.GetValue() == "ALICE" {
		t.Error("bob received alice's reply")
	}
	if n := srv.calls.Load(); n != 1 {
		t.Errorf("handler calls = %d, want 1", n)
	}
}
