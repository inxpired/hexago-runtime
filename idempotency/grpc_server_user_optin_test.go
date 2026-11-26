package idempotency

// grpc_server_user_optin_test.go — the #5563 server-user binding is
// OPT-IN (WithGRPCUserReplayBinding). A hand-wired gRPC server may stamp
// a coarse identity through authn.WithUserID (a gateway's service
// account), and a binding to that value would replay one end user's reply
// to another. Without the option the binding is main's: (calling service,
// scope token), and a call with neither is unbound.

import (
	"context"
	"net/http"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/inxpired/hexago-runtime/authn"
)

// TestUnaryServerInterceptor_CoarseServerUserIsNotABindingByDefault_5563
// is the review's reproduction: a server whose auth interceptor stamps a
// gateway's service account ("gateway-sa") for every end user behind the
// gateway, and no scope token on the hop. End user Y reusing X's raw key
// must get AlreadyExists, never X's reply (the fail-closed answer main
// gave), and Y's handler must not run.
func TestUnaryServerInterceptor_CoarseServerUserIsNotABindingByDefault_5563(t *testing.T) {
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

// TestUnaryServerInterceptor_ServerUserRecordsNothingByDefault_5563: an
// unbound call stores no reply, whatever user the server stamped.
func TestUnaryServerInterceptor_ServerUserRecordsNothingByDefault_5563(t *testing.T) {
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

// TestUnaryServerInterceptor_PreUpgradeScopeRecordReplaysByDefault_5563:
// a record bound to (calling service, scope token), as main writes it,
// still replays to the same token when the server also stamps a user and
// has not opted in: the binding is byte-identical to main's.
func TestUnaryServerInterceptor_PreUpgradeScopeRecordReplaysByDefault_5563(t *testing.T) {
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

// serverUserOptIn is a server built with the #5563 opt-in.
func serverUserOptIn(store Store) grpc.UnaryServerInterceptor {
	return UnaryServerInterceptor(store, time.Hour, WithGRPCUserReplayBinding())
}

// TestUnaryServerInterceptor_OptInPerUserStampReplaysToThatUserOnly_5563:
// with the opt-in and a per-end-user stamp, each user's own retry is
// replayed and nobody else's call ever gets it: not another user with the
// same key, not an unbound call. The same user behind another calling
// service has another store key and runs fresh.
func TestUnaryServerInterceptor_OptInPerUserStampReplaysToThatUserOnly_5563(t *testing.T) {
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

// TestUnaryServerInterceptor_OptInUserWithForeignScopeTokenNeverReplays_5563
// keeps the hardening for opted-in servers: mallory, stamped by the
// server, presenting alice's scope token (so the same store key) never
// gets alice's reply.
func TestUnaryServerInterceptor_OptInUserWithForeignScopeTokenNeverReplays_5563(t *testing.T) {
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

// TestUnaryServerInterceptor_OptInPreUpgradeScopeRecordFailsClosed_5563
// pins the documented cost of opting in: a record written before (bound
// to the calling service and the token alone) is not replayed to a call
// that also carries a stamped user. It fails closed: AlreadyExists, the
// handler does not run, no reply.
func TestUnaryServerInterceptor_OptInPreUpgradeScopeRecordFailsClosed_5563(t *testing.T) {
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

// TestUnaryServerInterceptor_StampedUserIsNeverDeclared_5563: a call with
// a stamped user is not a call without an end user, whether or not the
// server binds to the user, so a WithReplayPrincipal extractor is never
// asked to name it. Without the opt-in that call stays unbound, so a
// declared "the caller is the principal" can never re-open #5559 for the
// end users behind a gateway.
func TestUnaryServerInterceptor_StampedUserIsNeverDeclared_5563(t *testing.T) {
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

// TestWithGRPCUserReplayBinding_DoesNotChangeHTTP_5563: the option is a
// gRPC option. HTTPMiddleware binds the authenticated user with or
// without it: alice's retry is replayed, and bob, whose key is scoped to
// him, runs fresh and never sees alice's response, in both
// configurations.
func TestWithGRPCUserReplayBinding_DoesNotChangeHTTP_5563(t *testing.T) {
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
