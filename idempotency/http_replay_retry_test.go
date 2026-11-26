package idempotency_test

// http_replay_retry_test.go — the exact #5430 failure scenario end to
// end, on HTTP and on gRPC: a POST carrying an Idempotency-Key commits on the server, the
// response is lost on the wire, and resilience.HTTPTransport retries with
// the same key (its documented opt-in for retrying a non-idempotent
// method). The retry must come back with the original 201 and body, and
// the handler must run once. Before the fix the retry's 409 became the
// final result and the caller reported a failure for a committed charge.

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/inxpired/hexago-runtime/authn"
	"github.com/inxpired/hexago-runtime/idempotency"
	"github.com/inxpired/hexago-runtime/resilience"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// authAsAlice stands in for the application's auth middleware wrapped
// OUTSIDE HTTPMiddleware (around the whole mux): it stamps the
// authenticated user, which scopes and binds the idempotency record
// (#5559). Replay only ever answers the principal the record is bound to.
func authAsAlice(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(authn.WithUserID(r.Context(), "alice")))
	})
}

func TestHTTPTransport_LostResponseRetryGetsReplayedSuccess(t *testing.T) {
	var charges atomic.Int32
	srv := httptest.NewServer(authAsAlice(idempotency.HTTPMiddleware(idempotency.NewMemoryStore(), time.Hour)(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			charges.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"charge":"ch_1"}`))
		}))))
	defer srv.Close()

	// Attempt 1 reaches the server (the charge commits) but its response
	// is dropped, as a connection reset would; later attempts pass through.
	var attempts atomic.Int32
	lossy := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := srv.Client().Transport.RoundTrip(req)
		if attempts.Add(1) == 1 {
			if err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}
			return nil, errors.New("read tcp: connection reset by peer")
		}
		return resp, err
	})
	retry, err := resilience.NewRetry(resilience.RetryConfig{MaxAttempts: 3, BaseBackoff: time.Millisecond, BackoffCap: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: resilience.HTTPTransport(nil, retry, lossy)}

	req, err := http.NewRequest(http.MethodPost, srv.URL+"/charges", bytes.NewReader([]byte(`{"amount":100}`)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(idempotency.HTTPHeader, "pay-123")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST with a lost first response: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusCreated || string(body) != `{"charge":"ch_1"}` {
		t.Errorf("final result = %d %q; want the original 201 {\"charge\":\"ch_1\"} (a 409 here is the #5430 bug)", resp.StatusCode, body)
	}
	if got := resp.Header.Get(idempotency.HTTPReplayedHeader); got != "true" {
		t.Errorf("%s = %q, want \"true\" (the retry was answered from the record)", idempotency.HTTPReplayedHeader, got)
	}
	if n := attempts.Load(); n != 2 {
		t.Errorf("transport attempts = %d, want 2 (one lost, one retried)", n)
	}
	if n := charges.Load(); n != 1 {
		t.Errorf("handler ran %d times, want 1 (the charge must not repeat)", n)
	}
}

// TestGRPCUnaryClient_LostResponseRetryGetsReplayedReply is the gRPC half:
// resilience.UnaryClientInterceptor retries a unary call that carries the
// idempotency-key metadata (grpcSafeToRetry). Attempt 1 commits on the
// server but its reply is lost (surfaced as Unavailable, which the retry
// policy retries); attempt 2 must get the original reply, not the
// AlreadyExists that used to end the call as a failure.
func TestGRPCUnaryClient_LostResponseRetryGetsReplayedReply(t *testing.T) {
	const method = "/idempotency.retry.Charges/Create"
	var charges atomic.Int32
	lis := bufconn.Listen(1 << 20)
	s := grpc.NewServer(grpc.UnaryInterceptor(idempotency.UnaryServerInterceptor(idempotency.NewMemoryStore(), time.Hour)))
	s.RegisterService(&grpc.ServiceDesc{
		ServiceName: "idempotency.retry.Charges",
		HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{{MethodName: "Create", Handler: func(_ any, ctx context.Context, dec func(any) error, ic grpc.UnaryServerInterceptor) (any, error) {
			in := new(wrapperspb.StringValue)
			if err := dec(in); err != nil {
				return nil, err
			}
			return ic(ctx, in, &grpc.UnaryServerInfo{FullMethod: method}, func(context.Context, any) (any, error) {
				return wrapperspb.String("ch_" + strconv.Itoa(int(charges.Add(1)))), nil
			})
		}}},
		Metadata: "http_replay_retry_test.go",
	}, struct{}{})
	t.Cleanup(s.Stop)
	go func() { _ = s.Serve(lis) }()

	breaker, err := resilience.NewBreaker(resilience.BreakerConfig{})
	if err != nil {
		t.Fatal(err)
	}
	retry, err := resilience.NewRetry(resilience.RetryConfig{MaxAttempts: 3, BaseBackoff: time.Millisecond, BackoffCap: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	lossy := func(ctx context.Context, m string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		err := invoker(ctx, m, req, reply, cc, opts...)
		if attempts.Add(1) == 1 && err == nil {
			return status.Error(codes.Unavailable, "transport is closing") // the reply never arrived
		}
		return err
	}
	// The documented client chain: the idempotency interceptor outermost,
	// forwarding the key and — with WithUserScopeKey — the end-user scope
	// token that binds the server's record to alice (#5559), then
	// resilience retrying the keyed call.
	conn, err := grpc.NewClient("passthrough:///bufconn",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithChainUnaryInterceptor(
			idempotency.GRPCUnaryClientInterceptor(idempotency.WithUserScopeKey([]byte("per-deployment-secret"))),
			resilience.UnaryClientInterceptor(breaker, retry),
			lossy,
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ctx := idempotency.ContextWithIdempotencyKey(authn.WithUserID(context.Background(), "alice"), "pay-123")
	reply := new(wrapperspb.StringValue)
	if err := conn.Invoke(ctx, method, wrapperspb.String("100"), reply); err != nil {
		t.Fatalf("call with a lost first reply = %v; want the replayed reply (AlreadyExists here is the #5430 bug)", err)
	}
	if reply.GetValue() != "ch_1" {
		t.Errorf("reply = %q, want the original ch_1", reply.GetValue())
	}
	if n := attempts.Load(); n != 2 {
		t.Errorf("attempts = %d, want 2", n)
	}
	if n := charges.Load(); n != 1 {
		t.Errorf("handler ran %d times, want 1", n)
	}
}
