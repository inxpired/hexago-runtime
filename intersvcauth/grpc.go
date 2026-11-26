package intersvcauth

import (
	"context"
	"errors"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// authMetadataKey is the gRPC metadata key the server interceptors
// read inbound tokens from and the client per-RPC credentials write
// outbound tokens to. Lowercase per gRPC metadata convention (gRPC
// canonicalizes keys to lower case at the wire boundary).
const authMetadataKey = "authorization"

// bearerPrefix is the documented prefix for HTTP-Bearer-style tokens
// presented in the `authorization` metadata key. The server-side
// interceptors strip it case-insensitively (real-world clients vary
// in capitalization); the client-side per-RPC credentials always
// emit canonical "Bearer ".
const bearerPrefix = "Bearer "

// UnaryServerInterceptor returns a [grpc.UnaryServerInterceptor] that
// verifies the `authorization` metadata header on each inbound RPC.
//
//   - Reads `authorization` from incoming metadata
//   - Strips a leading `Bearer ` prefix (case-insensitive)
//   - Calls verifier.Verify with expectedCallee
//   - On success, attaches the verified caller identity to the
//     handler ctx (retrievable via [CallerFromContext])
//   - On failure, returns [status.Errorf]([codes.Unauthenticated], …)
//
// Plug into [grpc.NewServer] via [grpc.UnaryInterceptor] (single) or
// [grpc.ChainUnaryInterceptor] (chained alongside logging / tracing /
// recovery):
//
//	srv := grpc.NewServer(
//	    grpc.ChainUnaryInterceptor(
//	        intersvcauth.UnaryServerInterceptor(verifier, "billing"),
//	        // ... other interceptors
//	    ),
//	)
//
// Pair with [StreamServerInterceptor] when serving streaming RPCs.
//
// expectedCallee MUST be non-empty — passing "" causes every RPC to
// be rejected (matches [Verifier.Verify]'s fail-loud behavior on
// missing self-name).
func UnaryServerInterceptor(verifier Verifier, expectedCallee string) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		newCtx, err := authenticateRPC(ctx, verifier, expectedCallee)
		if err != nil {
			return nil, err
		}
		return handler(newCtx, req)
	}
}

// StreamServerInterceptor returns a [grpc.StreamServerInterceptor]
// matching [UnaryServerInterceptor]'s contract for streaming RPCs.
// On success, the wrapped stream sees a context carrying the verified
// caller identity (retrievable via [CallerFromContext]); on failure,
// returns [codes.Unauthenticated] before the handler is invoked.
//
// Plug into [grpc.NewServer] via [grpc.StreamInterceptor] /
// [grpc.ChainStreamInterceptor].
func StreamServerInterceptor(verifier Verifier, expectedCallee string) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		newCtx, err := authenticateRPC(ss.Context(), verifier, expectedCallee)
		if err != nil {
			return err
		}
		return handler(srv, &authenticatedServerStream{ServerStream: ss, ctx: newCtx})
	}
}

// authenticateRPC is the shared inbound verification path used by
// both the unary and stream server interceptors. Returns an enriched
// ctx (carrying the verified caller) on success, or a gRPC
// status-coded error on failure.
//
// A nil verifier returns codes.Unauthenticated rather than panicking —
// this is the "INTERSVC_AUTH_KEY not configured" case. Closes #1457.
func authenticateRPC(ctx context.Context, verifier Verifier, expectedCallee string) (context.Context, error) {
	// Guard: nil verifier means INTERSVC_AUTH_KEY is unset on this service.
	// Reject rather than panic (nil-deref is a DoS vector for the server goroutine).
	// The generated main.go only wires UnaryServerInterceptor when intersvcVerifier != nil,
	// so this path is only reachable via direct calls in tests or hand-written wiring
	// where the nil check was accidentally omitted. Closes #1457.
	if verifier == nil {
		return ctx, status.Error(codes.Unauthenticated, "intersvcauth not configured")
	}
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return ctx, status.Error(codes.Unauthenticated, "missing metadata")
	}
	values := md.Get(authMetadataKey)
	// Scan for the first non-empty value rather than only checking values[0].
	// gRPC metadata allows multiple values per key; a proxy/gateway that
	// prepends an empty placeholder (e.g. authorization:["","Bearer valid"])
	// leaves values[0]=="" with the old guard, incorrectly producing
	// codes.Unauthenticated for a request that carries a valid token. This
	// mirrors the fix applied to the idempotency interceptor (#2457). Closes #2823.
	raw := firstNonEmptyAuthValue(values)
	if raw == "" {
		return ctx, status.Error(codes.Unauthenticated, "missing authorization metadata")
	}
	token := stripBearerPrefix(raw)
	if token == "" {
		return ctx, status.Error(codes.Unauthenticated, "empty bearer token")
	}

	if cv, ok := verifier.(claimsVerifier); ok {
		// Full-claims path: stamps both caller identity and tenant_id.
		c, err := cv.VerifyFull(ctx, token, expectedCallee)
		if err != nil {
			// Mirror the HTTP middleware's sentinel split:
			// - Auth-failure sentinels (bad token/expiry/audience) → Unauthenticated
			//   so the caller stops retrying (deny-final).
			// - Non-sentinel errors (e.g. transient network-backed verifier blip) →
			//   Unavailable so the caller can backoff + retry instead of treating
			//   the call as permanently denied.
			if isAuthSentinel(err) {
				return ctx, status.Error(codes.Unauthenticated, "auth verification failed")
			}
			return ctx, status.Error(codes.Unavailable, "auth verification failed")
		}
		return withClaims(ctx, c), nil
	}

	// Fallback: plain Verifier — only caller identity available.
	caller, err := verifier.Verify(ctx, token, expectedCallee)
	if err != nil {
		// Auth-failure sentinels carry errcat.Unauthorized → Unauthenticated
		// (deny-final). Non-sentinel errors (transient network blip from a
		// custom network-backed Verifier) → Unavailable (retry-friendly),
		// matching the HTTP middleware's 503 path for the same input.
		if isAuthSentinel(err) {
			return ctx, status.Error(codes.Unauthenticated, "auth verification failed")
		}
		return ctx, status.Error(codes.Unavailable, "auth verification failed")
	}

	return context.WithValue(ctx, callerCtxKey{}, caller), nil
}

// firstNonEmptyAuthValue returns the first non-empty string from values, or
// "" if all entries are empty or values is nil. Used by [authenticateRPC] to
// extract the authorization token from incoming gRPC metadata that may carry
// multiple values for the same key — for example a gateway/proxy that prepends
// an empty placeholder: ["", "Bearer token"]. Checking only values[0] would
// incorrectly reject a request that carries a valid token in a later position
// (issue #2823). Mirrored from the identical fix in idempotency (#2457).
func firstNonEmptyAuthValue(values []string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// stripBearerPrefix removes a leading "Bearer " from raw, matching
// case-insensitively. Returns the original string unchanged if the
// prefix isn't present (some legacy clients send the bare token).
func stripBearerPrefix(raw string) string {
	if len(raw) >= len(bearerPrefix) && strings.EqualFold(raw[:len(bearerPrefix)], bearerPrefix) {
		return raw[len(bearerPrefix):]
	}
	return raw
}

// authenticatedServerStream wraps a [grpc.ServerStream] to override
// its [grpc.ServerStream.Context] return value with a context that
// carries the verified caller identity. The streaming-RPC analogue
// of `handler(ctxWithCaller, req)` for unary RPCs.
type authenticatedServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

// Context overrides the embedded [grpc.ServerStream.Context]. The
// override is the standard pattern for stream interceptors that need
// to enrich ctx — see grpc-ecosystem/go-grpc-middleware for the
// reference shape.
func (s *authenticatedServerStream) Context() context.Context {
	return s.ctx
}

// PerRPCCredentials returns a [credentials.PerRPCCredentials] impl
// that calls signer.Sign for each outbound RPC and attaches the
// resulting token as `authorization: Bearer <token>` metadata.
//
//   - caller is THIS service's name (the iss claim in minted tokens).
//   - calleeFn extracts the target service name from the gRPC method.
//     Typical pattern is a closure returning a constant per dialed
//     connection: each grpc.NewClient targets a single peer service,
//     so calleeFn returns that peer's name regardless of method.
//
// Plug into the dial via [grpc.WithPerRPCCredentials]:
//
//	creds := intersvcauth.PerRPCCredentials(signer, "orders",
//	    func(method string) string { return "billing" })
//	conn, err := grpc.NewClient(target,
//	    grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{...})),
//	    grpc.WithPerRPCCredentials(creds),
//	)
//
// # Transport security
//
// These credentials do NOT require transport security: their
// RequireTransportSecurity method returns false, so gRPC attaches the bearer
// token to calls over an insecure (plaintext) connection too. Anyone who can
// read that traffic can replay the token against the same callee until it
// expires, with the tenant and owner claims it carries. Over any network you do
// not fully trust, either pair them with
// [grpc.WithTransportCredentials] + TLS or, better, use
// [SecurePerRPCCredentials], which makes gRPC refuse an insecure connection.
// The default stays permissive so that local development over insecure
// connections keeps working.
func PerRPCCredentials(signer Signer, caller string, calleeFn func(method string) string) credentials.PerRPCCredentials {
	return &signerCreds{
		signer:   signer,
		caller:   caller,
		calleeFn: calleeFn,
	}
}

// SecurePerRPCCredentials is [PerRPCCredentials] for deployments that must
// never send the token in clear text: the returned credentials mint the same
// tokens, but their RequireTransportSecurity method returns true. gRPC then
// refuses to use them without transport security. With
// [grpc.WithPerRPCCredentials], [grpc.NewClient] returns an error for a
// connection built with insecure transport credentials; with the
// [grpc.PerRPCCredentials] call option, the RPC fails with
// [codes.Unauthenticated] before anything is sent.
//
//	creds := intersvcauth.SecurePerRPCCredentials(signer, "orders",
//	    func(method string) string { return "billing" })
//	conn, err := grpc.NewClient(target,
//	    grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{...})),
//	    grpc.WithPerRPCCredentials(creds),
//	)
//
// The requirement is only that the connection has transport security. Whether
// the peer's certificate is verified is decided by the transport credentials
// you configure.
func SecurePerRPCCredentials(signer Signer, caller string, calleeFn func(method string) string) credentials.PerRPCCredentials {
	return &signerCreds{
		signer:     signer,
		caller:     caller,
		calleeFn:   calleeFn,
		requireTLS: true,
	}
}

// signerCreds is the v1 [credentials.PerRPCCredentials] impl backing
// [PerRPCCredentials] and [SecurePerRPCCredentials].
type signerCreds struct {
	signer     Signer
	caller     string
	calleeFn   func(method string) string
	requireTLS bool
}

// GetRequestMetadata satisfies [credentials.PerRPCCredentials]. The
// uri varargs carry the FQ method ("/pkg.Service/Method") for the
// outbound RPC; we hand the first uri to calleeFn to derive the
// callee name. If calleeFn returns "", the call is rejected before
// hitting the wire (an empty audience would be silently insecure).
//
// Per-call tenant ID propagation: when the signer implements the
// internal [tenantSigner] interface (which [JWTSigner] does),
// GetRequestMetadata extracts [TenantFromContext] from ctx and calls
// [JWTSigner.SignWithTenantID], forwarding the request-scoped tenant
// automatically. Third-party [Signer] implementations that don't
// satisfy [tenantSigner] fall back to plain [Signer.Sign].
//
// A ctx error from the signer (the caller cancelled, or its deadline passed,
// while the token was minted) is returned as [codes.Canceled] /
// [codes.DeadlineExceeded] via [status.FromContextError], so a
// resilience breaker sees a call the caller ended, on both the
// dial-option and the call-option path.
func (s *signerCreds) GetRequestMetadata(ctx context.Context, uri ...string) (map[string]string, error) {
	method := ""
	if len(uri) > 0 {
		method = uri[0]
	}
	callee := ""
	if s.calleeFn != nil {
		callee = s.calleeFn(method)
	}
	if callee == "" {
		return nil, status.Error(codes.Unauthenticated, "intersvcauth: empty callee for outbound RPC")
	}

	var (
		tok string
		err error
	)
	switch sg := s.signer.(type) {
	case claimsSigner:
		// Per-call full-claims propagation: the gRPC server interceptor
		// stamps tenant_id AND owner_id onto the handler ctx; that ctx is
		// the one passed to GetRequestMetadata here. Extract + forward both
		// so an owned cross-context projection carries the declarer's owner
		// to the producer over the SAME channel that already carries tenant.
		tok, err = sg.SignWithClaims(ctx, s.caller, callee, TenantFromContext(ctx), OwnerFromContext(ctx))
	case tenantSigner:
		// Tenant-only fallback (third-party signer without SignWithClaims).
		tok, err = sg.SignWithTenantID(ctx, s.caller, callee, TenantFromContext(ctx))
	default:
		tok, err = s.signer.Sign(ctx, s.caller, callee)
	}
	if err != nil {
		// A ctx error is returned as a status-coded error
		// ([status.FromContextError]: Canceled / DeadlineExceeded), not
		// raw. grpc-go wraps any non-status creds error as
		// codes.Internal when the credential is a call option
		// (grpc.PerRPCCredentials), which a breaker would count as a peer
		// failure although no byte reached the peer; a status error is
		// passed through, so the caller-ended call stays recognizable.
		// Every other Sign error (empty caller/callee, ErrInvalidToken)
		// is propagated verbatim: gRPC fails the RPC and sends no
		// metadata.
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, status.FromContextError(err).Err()
		}
		return nil, err
	}

	return map[string]string{
		authMetadataKey: bearerPrefix + tok,
	}, nil
}

// RequireTransportSecurity satisfies [credentials.PerRPCCredentials]. It
// returns false for [PerRPCCredentials], which allows insecure connections
// (see its doc for the risk), and true for [SecurePerRPCCredentials].
func (s *signerCreds) RequireTransportSecurity() bool {
	return s.requireTLS
}
