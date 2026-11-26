package intersvcauth

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/encoding"
	_ "google.golang.org/grpc/encoding/proto" // register default proto codec
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

// echoServiceFullName + echoMethodName describe the inline gRPC
// service used by the round-trip tests. We avoid generating a .proto
// file by registering the service via [grpc.ServiceDesc] with a
// pass-through codec (rawCodec) that ferries strings on the wire.
const (
	echoServiceFullName  = "intersvcauth.test.EchoService"
	echoUnaryMethodName  = "Echo"
	echoStreamMethodName = "EchoStream"
	echoFullUnaryMethod  = "/" + echoServiceFullName + "/" + echoUnaryMethodName
	echoFullStreamMethod = "/" + echoServiceFullName + "/" + echoStreamMethodName
)

// rawCodecName is the name we register rawCodec under via
// [encoding.RegisterCodec]. Using a unique name avoids colliding with
// the global proto codec registration the gRPC import-side-effects
// install.
const rawCodecName = "intersvcauth-test-raw"

// rawCodec is a [encoding.Codec] that ferries Go strings as raw bytes
// — sidesteps the need for a proto-generated message type. Used only
// for these tests.
type rawCodec struct{}

func (rawCodec) Marshal(v any) ([]byte, error) {
	switch x := v.(type) {
	case *string:
		return []byte(*x), nil
	case string:
		return []byte(x), nil
	}
	return nil, errors.New("rawCodec: unsupported type")
}

func (rawCodec) Unmarshal(data []byte, v any) error {
	switch x := v.(type) {
	case *string:
		*x = string(data)
		return nil
	}
	return errors.New("rawCodec: unsupported type")
}

func (rawCodec) Name() string { return rawCodecName }

func init() {
	encoding.RegisterCodec(rawCodec{})
}

// echoServer is the test-only handler implementation. It records the
// last caller seen via [CallerFromContext] (so round-trip tests can
// assert ctx propagation) and echoes the request back unchanged.
type echoServer struct {
	lastCaller atomic.Value // string
}

func (e *echoServer) unaryHandler(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	in := new(string)
	if err := dec(in); err != nil {
		return nil, err
	}
	handler := func(ctx context.Context, req any) (any, error) {
		e.lastCaller.Store(CallerFromContext(ctx))
		return req, nil
	}
	if interceptor == nil {
		return handler(ctx, in)
	}
	info := &grpc.UnaryServerInfo{Server: srv, FullMethod: echoFullUnaryMethod}
	return interceptor(ctx, in, info, handler)
}

func (e *echoServer) streamHandler(srv any, stream grpc.ServerStream) error {
	e.lastCaller.Store(CallerFromContext(stream.Context()))
	for {
		var msg string
		if err := stream.RecvMsg(&msg); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if err := stream.SendMsg(&msg); err != nil {
			return err
		}
	}
}

// echoServiceDesc is the inline [grpc.ServiceDesc] registered with
// the test server. Two methods: unary "Echo" + bidi-stream
// "EchoStream".
func echoServiceDesc(e *echoServer) *grpc.ServiceDesc {
	return &grpc.ServiceDesc{
		ServiceName: echoServiceFullName,
		HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{
			{
				MethodName: echoUnaryMethodName,
				Handler:    e.unaryHandler,
			},
		},
		Streams: []grpc.StreamDesc{
			{
				StreamName:    echoStreamMethodName,
				Handler:       e.streamHandler,
				ServerStreams: true,
				ClientStreams: true,
			},
		},
		Metadata: "intersvcauth_grpc_test.go",
	}
}

// testServer wraps a bufconn-backed gRPC server alongside a small
// helper for client dialing. Built per-test; teardown is via t.Cleanup.
type testServer struct {
	listener *bufconn.Listener
	srv      *grpc.Server
	echo     *echoServer
}

// newTestServer wires a bufconn listener + grpc.Server with the
// supplied unary + stream interceptors. The echo service is
// registered automatically.
func newTestServer(t *testing.T, unary grpc.UnaryServerInterceptor, stream grpc.StreamServerInterceptor) *testServer {
	t.Helper()
	const bufSize = 1 << 20
	lis := bufconn.Listen(bufSize)
	opts := []grpc.ServerOption{}
	if unary != nil {
		opts = append(opts, grpc.UnaryInterceptor(unary))
	}
	if stream != nil {
		opts = append(opts, grpc.StreamInterceptor(stream))
	}
	srv := grpc.NewServer(opts...)

	echo := &echoServer{}
	srv.RegisterService(echoServiceDesc(echo), echo)

	go func() {
		// Errors from the bufconn listener (e.g. clean shutdown
		// closing the channel) are expected; ignore.
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})

	return &testServer{listener: lis, srv: srv, echo: echo}
}

// dial returns a *grpc.ClientConn wired to the bufconn listener with
// the supplied dial options layered onto the bufconn dialer +
// insecure-transport defaults.
//
// The context dialer uses the per-call ctx (not a closed-over outer
// ctx) so per-test deadlines flow through to the listener accept.
func (ts *testServer) dial(t *testing.T, extra ...grpc.DialOption) *grpc.ClientConn {
	t.Helper()
	opts := []grpc.DialOption{
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return ts.listener.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	}
	opts = append(opts, extra...)
	conn, err := grpc.NewClient("passthrough://bufconn", opts...)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// echoUnary invokes the echo unary RPC over conn with the supplied
// payload. Forces our rawCodec via grpc.ForceCodec.
func echoUnary(ctx context.Context, conn *grpc.ClientConn, payload string) (string, error) {
	var resp string
	err := conn.Invoke(ctx, echoFullUnaryMethod, &payload, &resp, grpc.ForceCodec(rawCodec{}))
	return resp, err
}

// echoStream opens the bidi-stream RPC, sends one payload, receives
// one echo reply, then half-closes. Returns the echoed reply or err.
//
// SendMsg returns io.EOF when the server has already closed the stream
// (e.g. the stream interceptor rejected the open with an error status
// before reading any client data). In that case the proper gRPC status
// lives in the trailer and surfaces via RecvMsg — we do NOT return the
// EOF directly. Treat io.EOF from SendMsg as a signal to skip CloseSend
// and go straight to RecvMsg, which returns the real status error.
func echoStream(ctx context.Context, conn *grpc.ClientConn, payload string) (string, error) {
	desc := &grpc.StreamDesc{
		StreamName:    echoStreamMethodName,
		ServerStreams: true,
		ClientStreams: true,
	}
	cs, err := conn.NewStream(ctx, desc, echoFullStreamMethod, grpc.ForceCodec(rawCodec{}))
	if err != nil {
		return "", err
	}
	sendErr := cs.SendMsg(&payload)
	if sendErr != nil && !errors.Is(sendErr, io.EOF) {
		return "", sendErr
	}
	if sendErr == nil {
		// Only half-close if SendMsg succeeded; if it returned EOF the
		// server has already closed its end and CloseSend is a no-op at
		// best (or returns another benign error we can ignore).
		_ = cs.CloseSend()
	}
	var reply string
	if err := cs.RecvMsg(&reply); err != nil {
		return "", err
	}
	return reply, nil
}

// ===== Server-side unary tests =====

// TestUnaryServerInterceptor_RejectsMissingMetadata pins the
// no-metadata-at-all path. A bare RPC dialed without the
// PerRPCCredentials wiring carries no `authorization` header; the
// server must reject with codes.Unauthenticated before invoking the
// handler.
func TestUnaryServerInterceptor_RejectsMissingMetadata(t *testing.T) {
	verifier, _ := NewJWTVerifier(validKey)
	ts := newTestServer(t, UnaryServerInterceptor(verifier, "billing"), nil)
	conn := ts.dial(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_, err := echoUnary(ctx, conn, "hello")
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("RPC w/o auth metadata: code=%v, want Unauthenticated; err=%v", status.Code(err), err)
	}
}

// TestUnaryServerInterceptor_RejectsBadToken asserts a syntactically
// invalid token is rejected with Unauthenticated. Uses an outgoing
// metadata context to manually attach the bogus header.
func TestUnaryServerInterceptor_RejectsBadToken(t *testing.T) {
	verifier, _ := NewJWTVerifier(validKey)
	ts := newTestServer(t, UnaryServerInterceptor(verifier, "billing"), nil)
	conn := ts.dial(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, authMetadataKey, "Bearer not-a-real-jwt")

	_, err := echoUnary(ctx, conn, "hello")
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("RPC w/ bad token: code=%v, want Unauthenticated; err=%v", status.Code(err), err)
	}
}

// TestUnaryServerInterceptor_AcceptsValidToken_AttachesCaller pins
// the success path: a valid token passes through and the handler ctx
// carries the caller identity.
func TestUnaryServerInterceptor_AcceptsValidToken_AttachesCaller(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	verifier, _ := NewJWTVerifier(validKey)
	ts := newTestServer(t, UnaryServerInterceptor(verifier, "billing"), nil)
	conn := ts.dial(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	tok, err := signer.Sign(ctx, "orders", "billing")
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	ctx = metadata.AppendToOutgoingContext(ctx, authMetadataKey, "Bearer "+tok)

	resp, err := echoUnary(ctx, conn, "hello")
	if err != nil {
		t.Fatalf("RPC w/ valid token: %v", err)
	}
	if resp != "hello" {
		t.Errorf("echo: got %q, want %q", resp, "hello")
	}
	if got := ts.echo.lastCaller.Load(); got != "orders" {
		t.Errorf("CallerFromContext on server: got %v, want %q", got, "orders")
	}
}

// TestUnaryServerInterceptor_StripsBearerPrefixCaseInsensitive
// asserts the case-insensitive prefix strip — real-world clients vary
// in capitalization ("Bearer ", "bearer ", "BEARER ").
func TestUnaryServerInterceptor_StripsBearerPrefixCaseInsensitive(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	verifier, _ := NewJWTVerifier(validKey)
	ts := newTestServer(t, UnaryServerInterceptor(verifier, "billing"), nil)
	conn := ts.dial(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	tok, _ := signer.Sign(ctx, "orders", "billing")

	for _, prefix := range []string{"Bearer ", "bearer ", "BEARER ", "BeArEr "} {
		t.Run(prefix, func(t *testing.T) {
			callCtx := metadata.AppendToOutgoingContext(ctx, authMetadataKey, prefix+tok)
			if _, err := echoUnary(callCtx, conn, "hello"); err != nil {
				t.Errorf("RPC w/ prefix %q: %v", prefix, err)
			}
		})
	}
}

// TestUnaryServerInterceptor_AcceptsBareToken asserts a bare token
// (no Bearer prefix) is also accepted — some legacy clients send the
// raw JWT.
func TestUnaryServerInterceptor_AcceptsBareToken(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	verifier, _ := NewJWTVerifier(validKey)
	ts := newTestServer(t, UnaryServerInterceptor(verifier, "billing"), nil)
	conn := ts.dial(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	tok, _ := signer.Sign(ctx, "orders", "billing")
	ctx = metadata.AppendToOutgoingContext(ctx, authMetadataKey, tok)

	if _, err := echoUnary(ctx, conn, "hello"); err != nil {
		t.Errorf("RPC w/ bare token: %v", err)
	}
}

// TestUnaryServerInterceptor_RejectsWrongAudience pins the
// audience-replay protection at the gRPC layer. A token minted for
// "billing" presented to a server expecting "shipping" is rejected.
func TestUnaryServerInterceptor_RejectsWrongAudience(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	verifier, _ := NewJWTVerifier(validKey)
	ts := newTestServer(t, UnaryServerInterceptor(verifier, "shipping"), nil)
	conn := ts.dial(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	tok, _ := signer.Sign(ctx, "orders", "billing")
	ctx = metadata.AppendToOutgoingContext(ctx, authMetadataKey, "Bearer "+tok)

	_, err := echoUnary(ctx, conn, "hello")
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("RPC w/ wrong-audience token: code=%v, want Unauthenticated; err=%v", status.Code(err), err)
	}
}

// TestUnaryServerInterceptor_RejectsFutureNbf_Unauthenticated guards
// #3867 at the gRPC layer: isAuthSentinel previously omitted
// ErrNotYetValid, so a future-`nbf` token fell through to the
// Unavailable branch instead of Unauthenticated — misreporting a
// deterministically-denied client-auth condition as a retryable
// operational failure. Mirrors TestHTTPMiddleware_End2End_FutureNbf_Returns401.
func TestUnaryServerInterceptor_RejectsFutureNbf_Unauthenticated(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return base }
	tok := buildRawJWT(t, validKey, map[string]any{
		"iss": "orders",
		"aud": "billing",
		"iat": base.Unix(),
		"exp": base.Add(5 * time.Minute).Unix(),
		"nbf": base.Add(60 * time.Second).Unix(), // 60s in the future
	})

	verifier, err := NewJWTVerifier(validKey, WithVerifierClockSkew(0), WithVerifierClock(clock))
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}
	ts := newTestServer(t, UnaryServerInterceptor(verifier, "billing"), nil)
	conn := ts.dial(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, authMetadataKey, "Bearer "+tok)

	_, rpcErr := echoUnary(ctx, conn, "hello")
	if status.Code(rpcErr) != codes.Unauthenticated {
		t.Errorf("RPC w/ future-nbf token: code=%v, want Unauthenticated (not Unavailable — this is a deterministic denial, not an operational blip); err=%v", status.Code(rpcErr), rpcErr)
	}
}

// TestUnaryServerInterceptor_RejectsEmptyAuthHeader asserts that an
// `authorization` header with an empty value is rejected (catches
// the explicit-empty-string case versus completely-missing-header).
func TestUnaryServerInterceptor_RejectsEmptyAuthHeader(t *testing.T) {
	verifier, _ := NewJWTVerifier(validKey)
	ts := newTestServer(t, UnaryServerInterceptor(verifier, "billing"), nil)
	conn := ts.dial(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, authMetadataKey, "")

	_, err := echoUnary(ctx, conn, "hello")
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("RPC w/ empty header: code=%v, want Unauthenticated", status.Code(err))
	}
}

// TestUnaryServerInterceptor_AcceptsValidTokenAfterEmptyLeadingValue is the
// regression test for issue #2823: when a proxy/gateway prepends an empty
// placeholder to the authorization metadata (["","Bearer valid"]), the
// interceptor must accept the request rather than short-circuiting on the
// empty values[0]. Mirrored from the idempotency fix (#2457).
func TestUnaryServerInterceptor_AcceptsValidTokenAfterEmptyLeadingValue(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	verifier, _ := NewJWTVerifier(validKey)
	ts := newTestServer(t, UnaryServerInterceptor(verifier, "billing"), nil)
	conn := ts.dial(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	tok, err := signer.Sign(ctx, "orders", "billing")
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	// Manually craft outgoing metadata with an empty leading value followed by
	// the real token — this simulates a proxy inserting a blank placeholder.
	// metadata.AppendToOutgoingContext appends each call; we set two values for
	// the same key by calling it twice.
	ctx = metadata.AppendToOutgoingContext(ctx, authMetadataKey, "")
	ctx = metadata.AppendToOutgoingContext(ctx, authMetadataKey, "Bearer "+tok)

	resp, err := echoUnary(ctx, conn, "proxy-hello")
	if err != nil {
		t.Fatalf("RPC w/ empty-leading + valid token: %v", err)
	}
	if resp != "proxy-hello" {
		t.Errorf("echo: got %q, want %q", resp, "proxy-hello")
	}
	if got := ts.echo.lastCaller.Load(); got != "orders" {
		t.Errorf("CallerFromContext: got %v, want %q", got, "orders")
	}
}

// TestUnaryServerInterceptor_RejectsBearerPrefixOnly asserts the
// prefix-without-token case — `authorization: Bearer ` (trailing
// space, no token) — is rejected as Unauthenticated.
func TestUnaryServerInterceptor_RejectsBearerPrefixOnly(t *testing.T) {
	verifier, _ := NewJWTVerifier(validKey)
	ts := newTestServer(t, UnaryServerInterceptor(verifier, "billing"), nil)
	conn := ts.dial(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, authMetadataKey, "Bearer ")

	_, err := echoUnary(ctx, conn, "hello")
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("RPC w/ bearer-prefix-only: code=%v, want Unauthenticated", status.Code(err))
	}
}

// ===== Server-side stream tests =====

// TestStreamServerInterceptor_RejectsMissingMetadata mirrors the
// unary missing-metadata test on the streaming-RPC path.
func TestStreamServerInterceptor_RejectsMissingMetadata(t *testing.T) {
	verifier, _ := NewJWTVerifier(validKey)
	ts := newTestServer(t, nil, StreamServerInterceptor(verifier, "billing"))
	conn := ts.dial(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_, err := echoStream(ctx, conn, "hello")
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("stream w/o auth metadata: code=%v, want Unauthenticated; err=%v", status.Code(err), err)
	}
}

// TestStreamServerInterceptor_RejectsBadToken mirrors the unary
// bad-token test on the streaming path.
func TestStreamServerInterceptor_RejectsBadToken(t *testing.T) {
	verifier, _ := NewJWTVerifier(validKey)
	ts := newTestServer(t, nil, StreamServerInterceptor(verifier, "billing"))
	conn := ts.dial(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, authMetadataKey, "Bearer not-a-jwt")

	_, err := echoStream(ctx, conn, "hello")
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("stream w/ bad token: code=%v, want Unauthenticated; err=%v", status.Code(err), err)
	}
}

// TestStreamServerInterceptor_AcceptsValidToken_AttachesCaller pins
// the streaming success path: the wrapped stream sees a ctx carrying
// the caller identity.
func TestStreamServerInterceptor_AcceptsValidToken_AttachesCaller(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	verifier, _ := NewJWTVerifier(validKey)
	ts := newTestServer(t, nil, StreamServerInterceptor(verifier, "billing"))
	conn := ts.dial(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	tok, _ := signer.Sign(ctx, "orders", "billing")
	ctx = metadata.AppendToOutgoingContext(ctx, authMetadataKey, "Bearer "+tok)

	reply, err := echoStream(ctx, conn, "hello")
	if err != nil {
		t.Fatalf("stream w/ valid token: %v", err)
	}
	if reply != "hello" {
		t.Errorf("echo: got %q, want %q", reply, "hello")
	}
	if got := ts.echo.lastCaller.Load(); got != "orders" {
		t.Errorf("CallerFromContext on server stream: got %v, want %q", got, "orders")
	}
}

// ===== Client-side PerRPCCredentials tests =====

// TestPerRPCCredentials_AttachesBearerToken asserts the client-side
// per-RPC-credentials emit `authorization: Bearer <token>` to a
// minimal capture-only server (no auth interceptor). Uses a custom
// unary interceptor that records the inbound metadata so we can
// assert on shape directly.
func TestPerRPCCredentials_AttachesBearerToken(t *testing.T) {
	var seenAuth atomic.Value // string
	captureInterceptor := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if md, ok := metadata.FromIncomingContext(ctx); ok {
			if v := md.Get(authMetadataKey); len(v) > 0 {
				seenAuth.Store(v[0])
			}
		}
		return handler(ctx, req)
	}

	signer, _ := NewJWTSigner(validKey)
	ts := newTestServer(t, captureInterceptor, nil)
	creds := PerRPCCredentials(signer, "orders", func(_ string) string { return "billing" })
	conn := ts.dial(t, grpc.WithPerRPCCredentials(creds))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := echoUnary(ctx, conn, "hello"); err != nil {
		t.Fatalf("RPC: %v", err)
	}

	got, _ := seenAuth.Load().(string)
	if !strings.HasPrefix(got, bearerPrefix) {
		t.Fatalf("seen authorization header %q does not have %q prefix", got, bearerPrefix)
	}
	tok := strings.TrimPrefix(got, bearerPrefix)
	if strings.Count(tok, ".") != 2 {
		t.Errorf("expected JWT-shaped token (2 dots), got %q", tok)
	}
}

// TestPerRPCCredentials_PropagatesSignError asserts the contract that
// when signer.Sign fails (e.g. ctx cancelled, empty caller), the RPC
// never reaches the wire — gRPC fails the call with the underlying
// error. The captured server interceptor must NOT have seen any
// metadata.
func TestPerRPCCredentials_PropagatesSignError(t *testing.T) {
	var hits atomic.Int64
	captureInterceptor := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		hits.Add(1)
		return handler(ctx, req)
	}

	signer, _ := NewJWTSigner(validKey)
	ts := newTestServer(t, captureInterceptor, nil)
	// calleeFn returns "" → PerRPCCredentials.GetRequestMetadata
	// rejects before signing, surfaced as RPC abort.
	creds := PerRPCCredentials(signer, "orders", func(_ string) string { return "" })
	conn := ts.dial(t, grpc.WithPerRPCCredentials(creds))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := echoUnary(ctx, conn, "hello")
	if err == nil {
		t.Fatalf("expected RPC to fail when calleeFn returns empty string")
	}
	if hits.Load() != 0 {
		t.Errorf("server saw %d RPC(s); expected 0 — Sign error must abort RPC before wire", hits.Load())
	}
}

// TestPerRPCCredentials_RequireTransportSecurity_False pins the v1
// behavior: PerRPCCredentials returns false so operators may run over
// insecure for local-dev. Production deployments pair with TLS at the
// dial layer (see godoc for the production caveat).
func TestPerRPCCredentials_RequireTransportSecurity_False(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	creds := PerRPCCredentials(signer, "orders", func(_ string) string { return "billing" })
	if creds.RequireTransportSecurity() {
		t.Errorf("PerRPCCredentials.RequireTransportSecurity() = true; want false (v1 allows insecure for local dev)")
	}
}

// TestPerRPCCredentials_PropagatesCtxCancellation asserts ctx
// cancellation surfaces through Sign — the RPC must not hit the wire.
func TestPerRPCCredentials_PropagatesCtxCancellation(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	ts := newTestServer(t, nil, nil) // no interceptor; doesn't matter
	creds := PerRPCCredentials(signer, "orders", func(_ string) string { return "billing" })
	conn := ts.dial(t, grpc.WithPerRPCCredentials(creds))

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // pre-cancel
	_, err := echoUnary(ctx, conn, "hello")
	if err == nil {
		t.Fatalf("expected cancellation error")
	}
}

// ===== Round-trip integration test =====

// TestGRPCRoundTrip is the end-to-end contract: client signs the
// outbound RPC via PerRPCCredentials, server verifies via the unary
// interceptor, and the handler ctx carries the caller identity. The
// shape mirrors how the eventual init-template wiring will look.
func TestGRPCRoundTrip(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	verifier, _ := NewJWTVerifier(validKey)

	ts := newTestServer(t, UnaryServerInterceptor(verifier, "billing"), nil)
	creds := PerRPCCredentials(signer, "orders", func(_ string) string { return "billing" })
	conn := ts.dial(t, grpc.WithPerRPCCredentials(creds))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	resp, err := echoUnary(ctx, conn, "round-trip")
	if err != nil {
		t.Fatalf("round-trip RPC: %v", err)
	}
	if resp != "round-trip" {
		t.Errorf("echo: got %q, want %q", resp, "round-trip")
	}
	if got := ts.echo.lastCaller.Load(); got != "orders" {
		t.Errorf("CallerFromContext on server: got %v, want %q", got, "orders")
	}
}

// TestGRPCRoundTrip_WrongAudience asserts the audience-binding
// protection at the wire level: a server expecting "shipping" rejects
// an RPC signed with calleeFn returning "billing".
func TestGRPCRoundTrip_WrongAudience(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	verifier, _ := NewJWTVerifier(validKey)

	// Server expects "shipping"; client signs for "billing" → reject.
	ts := newTestServer(t, UnaryServerInterceptor(verifier, "shipping"), nil)
	creds := PerRPCCredentials(signer, "orders", func(_ string) string { return "billing" })
	conn := ts.dial(t, grpc.WithPerRPCCredentials(creds))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := echoUnary(ctx, conn, "hello")
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("wrong-aud round-trip: code=%v, want Unauthenticated; err=%v", status.Code(err), err)
	}
}

// TestGRPCRoundTrip_DifferentKeysRejected asserts the key-pinning
// property at the wire level: client signs with keyA, server verifies
// with keyB → Unauthenticated.
func TestGRPCRoundTrip_DifferentKeysRejected(t *testing.T) {
	keyA := append([]byte{}, validKey...)
	keyB := append([]byte{}, validKey...)
	keyB[0] ^= 0xFF // flip one byte → guaranteed different HMAC

	signer, _ := NewJWTSigner(keyA)
	verifier, _ := NewJWTVerifier(keyB)

	ts := newTestServer(t, UnaryServerInterceptor(verifier, "billing"), nil)
	creds := PerRPCCredentials(signer, "orders", func(_ string) string { return "billing" })
	conn := ts.dial(t, grpc.WithPerRPCCredentials(creds))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := echoUnary(ctx, conn, "hello")
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("different-keys round-trip: code=%v, want Unauthenticated; err=%v", status.Code(err), err)
	}
}

// TestGRPCRoundTrip_StreamingSuccess verifies the streaming round
// trip: client signs via PerRPCCredentials, server verifies via the
// stream interceptor, the wrapped stream's Context() carries caller.
func TestGRPCRoundTrip_StreamingSuccess(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	verifier, _ := NewJWTVerifier(validKey)

	ts := newTestServer(t, nil, StreamServerInterceptor(verifier, "billing"))
	creds := PerRPCCredentials(signer, "orders", func(_ string) string { return "billing" })
	conn := ts.dial(t, grpc.WithPerRPCCredentials(creds))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	reply, err := echoStream(ctx, conn, "stream-ping")
	if err != nil {
		t.Fatalf("streaming round-trip: %v", err)
	}
	if reply != "stream-ping" {
		t.Errorf("echo: got %q, want %q", reply, "stream-ping")
	}
	if got := ts.echo.lastCaller.Load(); got != "orders" {
		t.Errorf("CallerFromContext on server stream: got %v, want %q", got, "orders")
	}
}

// TestGRPCRoundTrip_KeyRotation_AcceptsOldKeyToken is the gRPC
// integration-level test for zero-downtime key rotation. It exercises
// the FALLBACK path end-to-end: a token signed with the old key is
// presented to a server whose UnaryServerInterceptor is wired with a
// verifier that has the new key as primary and the old key as a
// fallback. This test covers the wire path the existing B17_* unit
// tests (which call JWTVerifier.Verify/VerifyFull directly over
// bufconn) do NOT cover.
//
// The test also pins that once the old key is removed from the
// verifier, old-key-signed tokens are rejected with Unauthenticated.
func TestGRPCRoundTrip_KeyRotation_AcceptsOldKeyToken(t *testing.T) {
	signerOld, err := NewJWTSigner(oldKey)
	if err != nil {
		t.Fatalf("NewJWTSigner(oldKey): %v", err)
	}
	// Verifier: primary = newKey, fallback = oldKey (rotation window open).
	verifierWithFallback, err := NewJWTVerifier(newKey, WithVerifierFallbackKeys(oldKey))
	if err != nil {
		t.Fatalf("NewJWTVerifier(newKey+fallback): %v", err)
	}
	// Verifier after rotation completes: primary = newKey, NO fallback.
	verifierNoFallback, err := NewJWTVerifier(newKey)
	if err != nil {
		t.Fatalf("NewJWTVerifier(newKey only): %v", err)
	}

	// Mint an old-key-signed token using PerRPCCredentials backed by the
	// old signer. We use a custom signerCreds inline so we can reuse the
	// same token shape the PerRPCCredentials helper produces.
	credsOld := PerRPCCredentials(signerOld, "orders", func(_ string) string { return "billing" })

	t.Run("accepted_during_rotation_window", func(t *testing.T) {
		ts := newTestServer(t, UnaryServerInterceptor(verifierWithFallback, "billing"), nil)
		conn := ts.dial(t, grpc.WithPerRPCCredentials(credsOld))

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		resp, err := echoUnary(ctx, conn, "rotation-payload")
		if err != nil {
			t.Fatalf("RPC w/ old-key token (fallback present): %v", err)
		}
		if resp != "rotation-payload" {
			t.Errorf("echo: got %q, want %q", resp, "rotation-payload")
		}
		if got := ts.echo.lastCaller.Load(); got != "orders" {
			t.Errorf("CallerFromContext: got %v, want %q", got, "orders")
		}
	})

	t.Run("rejected_after_rotation_completes", func(t *testing.T) {
		ts := newTestServer(t, UnaryServerInterceptor(verifierNoFallback, "billing"), nil)
		conn := ts.dial(t, grpc.WithPerRPCCredentials(credsOld))

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		_, err := echoUnary(ctx, conn, "rotation-payload")
		if status.Code(err) != codes.Unauthenticated {
			t.Errorf("RPC w/ old-key token (no fallback): code=%v, want Unauthenticated; err=%v", status.Code(err), err)
		}
	})
}

// ===== Unit tests for helpers =====

// TestStripBearerPrefix unit-tests the prefix-strip helper. Captures
// each branch: prefix-present (case variations), prefix-absent, empty
// input, prefix-only-no-token.
func TestStripBearerPrefix(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"bearer-with-token", "Bearer abc.def.ghi", "abc.def.ghi"},
		{"bearer-lowercase", "bearer abc.def.ghi", "abc.def.ghi"},
		{"bearer-uppercase", "BEARER abc.def.ghi", "abc.def.ghi"},
		{"bearer-mixedcase", "BeArEr abc.def.ghi", "abc.def.ghi"},
		{"no-prefix", "abc.def.ghi", "abc.def.ghi"},
		{"prefix-only", "Bearer ", ""},
		{"too-short-for-prefix", "Be", "Be"},
		{"prefix-look-alike-no-space", "BearerXabc", "BearerXabc"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := stripBearerPrefix(tc.in); got != tc.want {
				t.Errorf("stripBearerPrefix(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestCallerFromContext_DefaultEmpty asserts the accessor returns ""
// when no caller has been stamped. This is the default-deny posture
// downstream handlers rely on for "is this an inter-service call?"
// checks.
func TestCallerFromContext_DefaultEmpty(t *testing.T) {
	if got := CallerFromContext(context.Background()); got != "" {
		t.Errorf("CallerFromContext on bare ctx: got %q, want empty", got)
	}
}

// TestCallerFromContext_RoundTrip pins the in-process round-trip:
// stamp via context.WithValue, retrieve via CallerFromContext.
func TestCallerFromContext_RoundTrip(t *testing.T) {
	ctx := context.WithValue(context.Background(), callerCtxKey{}, "orders")
	if got := CallerFromContext(ctx); got != "orders" {
		t.Errorf("CallerFromContext: got %q, want %q", got, "orders")
	}
}

// TestPerRPCCredentials_NilCalleeFn asserts the nil-calleeFn case is
// safe — returns Unauthenticated rather than panicking on nil-deref.
func TestPerRPCCredentials_NilCalleeFn(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	creds := PerRPCCredentials(signer, "orders", nil)
	_, err := creds.GetRequestMetadata(context.Background(), echoFullUnaryMethod)
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("PerRPCCredentials w/ nil calleeFn: code=%v, want Unauthenticated", status.Code(err))
	}
}

// TestGRPCRoundTrip_PropagatesTenantIDFromContext is the per-call
// tenant auto-propagation contract for gRPC: when the handler ctx
// carries a tenant ID (stamped by UnaryServerInterceptor on the
// inbound hop), PerRPCCredentials forwards it into the outbound token
// so the downstream service reads it via TenantFromContext.
//
// The test exercises the tenantSigner code path inside
// GetRequestMetadata — JWTSigner satisfies tenantSigner.
func TestGRPCRoundTrip_PropagatesTenantIDFromContext(t *testing.T) {
	signer, _ := NewJWTSigner(validKey) // no signer-level WithTenantID
	verifier, _ := NewJWTVerifier(validKey)

	// Server-side: capture the tenant ID the interceptor stamps.
	var seenTenantID string
	recordInterceptor := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		seenTenantID = TenantFromContext(ctx)
		return handler(ctx, req)
	}
	ts := newTestServer(t,
		func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			// Chain: auth interceptor first, then recorder.
			ctx2, err := authenticateRPC(ctx, verifier, "billing")
			if err != nil {
				return nil, err
			}
			return recordInterceptor(ctx2, req, info, handler)
		},
		nil,
	)

	// Client-side: build a ctx carrying the inbound tenant ID.
	// This simulates the handler reading TenantFromContext from the
	// already-verified inbound JWT and propagating it to an outbound
	// gRPC call.
	creds := PerRPCCredentials(signer, "auth", func(_ string) string { return "billing" })
	conn := ts.dial(t, grpc.WithPerRPCCredentials(creds))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// Stamp tenant onto the outbound-call ctx.
	ctx = context.WithValue(ctx, tenantIDKey{}, "acme-corp")

	if _, err := echoUnary(ctx, conn, "hello"); err != nil {
		t.Fatalf("RPC: %v", err)
	}

	if seenTenantID != "acme-corp" {
		t.Errorf("downstream TenantFromContext: got %q, want %q", seenTenantID, "acme-corp")
	}
}

// TestFirstNonEmptyAuthValue unit-tests the multi-value helper added for
// issue #2823. Exercises nil/empty/all-empty/mixed/all-non-empty inputs.
func TestFirstNonEmptyAuthValue(t *testing.T) {
	cases := []struct {
		name   string
		values []string
		want   string
	}{
		{"nil", nil, ""},
		{"empty-slice", []string{}, ""},
		{"all-empty", []string{"", "", ""}, ""},
		{"first-empty-second-valid", []string{"", "Bearer abc"}, "Bearer abc"},
		{"first-valid", []string{"Bearer abc", ""}, "Bearer abc"},
		{"all-valid", []string{"Bearer abc", "Bearer def"}, "Bearer abc"},
		{"single-valid", []string{"tok"}, "tok"},
		{"single-empty", []string{""}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := firstNonEmptyAuthValue(tc.values); got != tc.want {
				t.Errorf("firstNonEmptyAuthValue(%v) = %q, want %q", tc.values, got, tc.want)
			}
		})
	}
}

// TestInterfaceContracts is the compile-time pin: signerCreds
// satisfies credentials.PerRPCCredentials, the interceptor returns
// match the gRPC-required signatures.
var (
	_ credentials.PerRPCCredentials = (*signerCreds)(nil)
)
