// Package intersvcauth provides a service-to-service authentication
// primitive: one Hexago-built service authenticates the calls it
// receives FROM another Hexago-built service. Today's `auth`
// is end-user-only (Argon2 passwords + HS256 JWT with `sub` claim);
// this package models the orthogonal "service A is calling service
// B" identity.
//
// # Design
//
// The package exposes two small contracts — [Signer] and [Verifier]
// — and a default JWT-shaped implementation pair, [JWTSigner] /
// [JWTVerifier]. The Signer mints a short-lived token attesting that
// the caller is who they claim; the Verifier checks the signature,
// expiry, and audience binding, returning the caller identity.
//
// HTTP middleware + RoundTripper and gRPC interceptors
// build on top, so the same Signer / Verifier pair authenticates
// across both transports.
//
// # JWT v1 shape
//
//   - HMAC-SHA256 (symmetric) signing — every service holds the same
//     key; that's the trust assumption inside a single deployment.
//     Asymmetric (RS256) signing is appropriate when services span
//     trust boundaries; not v1.
//   - Short TTL — [DefaultTokenTTL] is 5 minutes. Tokens are minted
//     per-call, not long-lived. Narrower leak window than end-user
//     JWTs.
//   - Audience-bound — every token names its intended callee in the
//     `aud` claim. A token minted for service A used to call service
//     B is rejected. Protects against token-replay across the mesh.
//   - No explicit revocation in v1 — short TTL substitutes; `jti`
//     claim is included to enable future revocation lists.
//
// Claim set:
//
//	{
//	  "iss": "caller-service-name",
//	  "aud": "callee-service-name",
//	  "iat": <unix>,
//	  "exp": <unix + TTL>,
//	  "jti": "<random uuid>",
//	  "tenant_id": "<optional>", // present only when WithTenantID / SignWithClaims sets it
//	  "owner_id": "<optional>"   // present only when SignWithClaims sets a per-call owner
//	}
//
// # Owner ID propagation
//
// Orthogonal to tenant_id: where tenant_id names the organization a call
// acts within, owner_id names the individual end-user (the record owner's
// `sub`) an owned-entity read must be scoped to. It is per-call only (no
// signer-level option) and travels via [JWTSigner.SignWithClaims], which
// the [Transport] / [PerRPCCredentials] adapters invoke automatically when
// the signer implements the internal claimsSigner interface. Hexago's
// cross-context row-projection over an OWNED producer (T5b) propagates the
// declarer row's owner_id over this channel so the producing context
// applies its owner scope server-side from a TRUSTED s2s claim; the
// producer handler reads it with [OwnerFromContext]. An absent claim
// yields "" — an owner-scoped read then FAILS CLOSED.
//
// # Tenant ID propagation
//
// There are two ways to embed a tenant ID in outbound tokens.
//
// ## Option A — signer-level (all tokens from this signer share the same tenant)
//
// Suitable for single-tenant services or when the tenant is known at
// construction time:
//
//	signer, _ := intersvcauth.NewJWTSigner(key,
//	    intersvcauth.WithTenantID("acme-corp"))
//
// ## Option B — per-call (tenant ID varies per request, resolved at call time)
//
// In multi-tenant services the tenant ID is request-scoped (read from
// the inbound JWT via [TenantFromContext]). Use [JWTSigner.SignWithTenantID]
// to override the signer-level tenant ID on a single call:
//
//	tenantID := intersvcauth.TenantFromContext(ctx)
//	tok, err := signer.SignWithTenantID(ctx, "auth", "billing", tenantID)
//
// When operators use the [Transport] RoundTripper or [PerRPCCredentials],
// per-call tenant ID propagation is **automatic** — the adapters extract
// [TenantFromContext] from the request context and call [JWTSigner.SignWithTenantID]
// internally. No operator wiring change needed beyond using [TenantFromContext]
// in the inbound handler:
//
//	// Downstream handler reads tenant ID from verified inbound JWT.
//	tid := intersvcauth.TenantFromContext(ctx) // "" when absent
//
// # Operator wiring
//
//	// One shared HMAC key per deployment, configured via env.
//	key := []byte(os.Getenv("INTERSVC_AUTH_KEY"))
//	signer, err := intersvcauth.NewJWTSigner(key)
//	verifier, err := intersvcauth.NewJWTVerifier(key)
//
//	// Outbound ([Transport] wraps this into an http.RoundTripper):
//	tok, err := signer.Sign(ctx, "orders", "billing")
//	req.Header.Set("Authorization", "Bearer " + tok)
//
//	// Inbound ([HTTPMiddleware] wraps this into HTTP middleware):
//	caller, err := verifier.Verify(ctx, tok, "billing")
//
// # Zero-downtime key rotation
//
// During a rotation window, construct the verifier with the NEW key as
// primary and the OLD key as a fallback. Tokens signed with either key
// are accepted, enabling a rolling service restart without 401 spikes:
//
//	newKey := []byte(os.Getenv("INTERSVC_AUTH_KEY"))
//	oldKey := []byte(os.Getenv("INTERSVC_AUTH_KEY_OLD")) // may be empty
//	var opts []intersvcauth.JWTVerifierOption
//	if len(oldKey) >= intersvcauth.MinKeyBytes {
//	    opts = append(opts, intersvcauth.WithVerifierFallbackKeys(oldKey))
//	}
//	verifier, err := intersvcauth.NewJWTVerifier(newKey, opts...)
//
// Once all services have been redeployed with the new primary key,
// drop INTERSVC_AUTH_KEY_OLD and remove the fallback.
package intersvcauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/inxpired/hexago-runtime/errcat"
)

// DefaultTokenTTL is the lifetime of a minted inter-service token.
// 5 minutes — short by design. Tokens are minted per-call by the
// Signer, not long-lived; the per-call cost (a single HMAC) is
// negligible compared to the security gain of a narrow leak window.
const DefaultTokenTTL = 5 * time.Minute

// DefaultClockSkew is the tolerance the [Verifier] grants for
// verifier-side clock drift relative to the signer. 30s covers the
// realistic NTP-synced-deployment baseline; values above ~60s
// effectively erode the TTL discipline.
const DefaultClockSkew = 30 * time.Second

// MinKeyBytes is the minimum HMAC-SHA256 key length. RFC 7518 §3.2
// requires ≥ key size of the hash output (32 bytes for SHA-256).
// Anything shorter is fail-loud rejected at constructor time.
const MinKeyBytes = 32

// Sentinel errors.
//
// The five token-validation sentinels (ErrInvalidToken, ErrExpired,
// ErrNotYetValid, ErrWrongAudience, ErrUnknownIssuer) are
// `errcat.Unauthorized`-categorized so the transport adapters (httperr,
// grpcerr) translate them to 401 / gRPC Unauthenticated without per-handler
// wiring on any codepath — not just the manual writes inside the middleware /
// interceptor.
//
// ErrInsecureKey is `errcat.Internal`-categorized because it represents
// operator misconfig at construction time (key too short), not a client-side
// authentication failure. If it ever escapes a constructor into a transport
// adapter it must map to HTTP 500 / codes.Internal, not 400 / 401.
//
// The sentinels are distinct so callers can log discriminating reasons
// (debug aid) but should NOT be exposed to wire clients with different status
// codes — all five auth-failure sentinels map to a single "unauthenticated"
// outcome at the transport boundary.
var (
	// ErrInvalidToken is returned when the token's signature fails,
	// the token is malformed (not three dot-separated segments,
	// non-JWT alg header, etc.), or any non-time, non-audience
	// validation step fails.
	ErrInvalidToken = errcat.New("intersvcauth: invalid token", errcat.Unauthorized)

	// ErrExpired is returned when the token's `exp` claim is in the
	// past (after subtracting the configured clock skew).
	ErrExpired = errcat.New("intersvcauth: token expired", errcat.Unauthorized)

	// ErrNotYetValid is returned when the token's `nbf` (not-before)
	// claim is still in the future (after adding the configured clock
	// skew) — the token names an activation instant that hasn't arrived
	// (RFC 7519 §4.1.5). The claim is OPTIONAL: [JWTSigner] never mints
	// an `nbf`, so this only bites tokens crafted by external issuers.
	ErrNotYetValid = errcat.New("intersvcauth: token not yet valid", errcat.Unauthorized)

	// ErrWrongAudience is returned when the token's `aud` claim
	// doesn't match the callee name passed to [Verifier.Verify].
	// This is the "token minted for service A, presented to service
	// B" case — protects against token-replay across the mesh.
	ErrWrongAudience = errcat.New("intersvcauth: wrong audience", errcat.Unauthorized)

	// ErrUnknownIssuer is returned when the verifier is configured
	// with an issuer allow-list and the token's `iss` claim isn't on
	// it. Without a configured allow-list the verifier accepts any
	// non-empty issuer (the inter-service-mesh trust assumption).
	ErrUnknownIssuer = errcat.New("intersvcauth: unknown issuer", errcat.Unauthorized)

	// ErrInsecureKey is returned at constructor time when the
	// supplied HMAC key is shorter than [MinKeyBytes]. Fail-loud
	// rather than silent insecure default. Categorized Internal
	// because it is a server-side misconfig, not a client error.
	ErrInsecureKey = errcat.New("intersvcauth: signing key must be at least 32 bytes", errcat.Internal)
)

// Signer mints a token authenticating a call from caller to callee.
// Implementations honor ctx deadlines. The returned token is opaque
// (string); callers attach it to outgoing requests via HTTP
// Authorization header / gRPC metadata ([Transport] and
// [PerRPCCredentials] do this).
type Signer interface {
	Sign(ctx context.Context, caller, callee string) (string, error)
}

// Verifier checks a token's signature, expiry, and audience claim.
// Returns the caller identity (`iss` claim) on success, one of the
// sentinel errors on failure.
//
// expectedCallee is the name of THIS service (the one running the
// verifier); the token is rejected if its `aud` claim doesn't match.
type Verifier interface {
	Verify(ctx context.Context, token, expectedCallee string) (caller string, err error)
}

// JWTClaims holds the typed claim set extracted by a successful
// [JWTVerifier.VerifyFull] call. It is the substrate-native,
// strongly-typed view of the decoded JWT payload.
//
//   - Caller is the `iss` claim — the service that minted the token.
//   - TenantID is the `tenant_id` claim — empty string when the signer
//     did not embed a tenant ID (backward-compatible: tokens minted
//     before [WithTenantID] was introduced have no `tenant_id` claim
//     and TenantID is "").
type JWTClaims struct {
	// Caller is the verified service identity (JWT `iss` claim).
	Caller string

	// TenantID is the tenant the calling service was acting on behalf of
	// (JWT `tenant_id` custom claim). Empty when the token was minted
	// without [WithTenantID]. Never panics on absence — [TenantFromContext]
	// returns "" in that case.
	TenantID string

	// OwnerID is the record owner the calling service was acting on behalf
	// of (JWT `owner_id` custom claim) — the end-user `sub` an owned-entity
	// read must be scoped to. Empty when the token was minted without a
	// per-call owner ([JWTSigner.SignWithClaims] with a non-empty owner).
	// Never panics on absence — [OwnerFromContext] returns "" in that case,
	// so an owner-scoped producer read FAILS CLOSED. Orthogonal to TenantID:
	// tenant_id scopes to an organization, owner_id to an individual owner.
	OwnerID string
}

// JWTSigner is the v1 [Signer] implementation: HMAC-SHA256 JWT with
// the documented claim set. The zero value is not usable — call
// [NewJWTSigner].
type JWTSigner struct {
	key      []byte
	ttl      time.Duration
	now      func() time.Time
	tenantID string // optional; emitted as "tenant_id" claim when non-empty
}

// JWTSignerOption configures optional knobs on [JWTSigner].
type JWTSignerOption func(*JWTSigner)

// WithSignerTTL overrides [DefaultTokenTTL]. Pass a positive duration;
// non-positive values are ignored (the constructor falls back to
// DefaultTokenTTL).
func WithSignerTTL(ttl time.Duration) JWTSignerOption {
	return func(s *JWTSigner) {
		if ttl > 0 {
			s.ttl = ttl
		}
	}
}

// WithSignerClock injects a deterministic clock for tests. Production
// callers should not need this.
func WithSignerClock(now func() time.Time) JWTSignerOption {
	return func(s *JWTSigner) {
		if now != nil {
			s.now = now
		}
	}
}

// NewJWTSigner constructs a [JWTSigner] with the supplied HMAC key
// (must be ≥ [MinKeyBytes] bytes). Returns [ErrInsecureKey] if key is
// too short.
func NewJWTSigner(key []byte, opts ...JWTSignerOption) (*JWTSigner, error) {
	if len(key) < MinKeyBytes {
		return nil, ErrInsecureKey
	}
	s := &JWTSigner{
		key: key,
		ttl: DefaultTokenTTL,
		now: time.Now,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s, nil
}

// WithTenantID returns a [JWTSignerOption] that embeds a `tenant_id`
// claim into every token minted by [JWTSigner.Sign]. The claim is
// omitted when id is empty (backward-compatible: existing deployments
// that never set this option produce tokens without the claim).
//
// On the receiving side, the verifier middleware extracts the claim
// and injects it into the request context under an unexported key;
// downstream handlers read it via [TenantFromContext].
//
// Scope: tenant ID propagation only. Generic arbitrary-claim injection
// is deferred (issue #588).
func WithTenantID(id string) JWTSignerOption {
	return func(s *JWTSigner) {
		s.tenantID = id
	}
}

// Sign satisfies [Signer]. Returns ErrInvalidToken for empty caller
// or callee (the claim set requires both — empty `iss` / `aud` is
// silently insecure) and propagates ctx cancellation.
//
// When the signer was configured with [WithTenantID], the minted JWT
// includes a `tenant_id` string claim. Tokens minted without the
// option omit the claim entirely (no zero-value `"tenant_id":""`
// emitted — the field is set only when non-empty).
//
// For per-call tenant ID override use [JWTSigner.SignWithTenantID].
func (s *JWTSigner) Sign(ctx context.Context, caller, callee string) (string, error) {
	return s.mint(ctx, caller, callee, s.tenantID, "")
}

// SignWithTenantID is like [Sign] but overrides the signer-level
// tenant ID ([WithTenantID]) with the provided tenantID for this
// single call. Passing "" omits the `tenant_id` claim (same as a
// signer with no [WithTenantID] configured).
//
// Use this when the tenant ID is request-scoped (e.g., read from the
// inbound JWT via [TenantFromContext]) and varies per call:
//
//	tenantID := intersvcauth.TenantFromContext(r.Context())
//	tok, err := signer.SignWithTenantID(r.Context(), "auth", "billing", tenantID)
//
// The [Transport] and [PerRPCCredentials] adapters call SignWithTenantID
// automatically when the signer implements the internal [tenantSigner]
// interface — which [JWTSigner] does. Operators using those adapters
// get per-request tenant propagation without calling SignWithTenantID
// themselves.
func (s *JWTSigner) SignWithTenantID(ctx context.Context, caller, callee, tenantID string) (string, error) {
	return s.mint(ctx, caller, callee, tenantID, "")
}

// SignWithClaims is like [SignWithTenantID] but ALSO embeds a per-call
// `owner_id` claim — the record owner (end-user `sub`) the calling
// service is acting on behalf of. Passing "" for either id omits that
// claim (same posture as a signer with no [WithTenantID] / no owner).
//
// This is the full-claims mint the [Transport] and [PerRPCCredentials]
// adapters call automatically when the signer implements the internal
// claimsSigner interface — which [JWTSigner] does. It propagates the
// request-scoped tenant AND owner from ctx ([TenantFromContext] /
// [OwnerFromContext]) into the outbound token:
//
//	tok, err := signer.SignWithClaims(ctx, "orders", "billing",
//	    intersvcauth.TenantFromContext(ctx), intersvcauth.OwnerFromContext(ctx))
//
// Hexago's cross-context row-projection over an OWNED producer uses this
// to carry the declarer row's owner_id to the producing service, which
// applies its owner scope server-side from the TRUSTED claim.
func (s *JWTSigner) SignWithClaims(ctx context.Context, caller, callee, tenantID, ownerID string) (string, error) {
	return s.mint(ctx, caller, callee, tenantID, ownerID)
}

// mint is the shared token-minting core. tenantID / ownerID are the
// resolved claims to embed (each may be empty, in which case that claim
// is omitted). Called by [Sign] (signer-level tenant, no owner),
// [SignWithTenantID] (per-call tenant, no owner), and [SignWithClaims]
// (per-call tenant + owner).
func (s *JWTSigner) mint(ctx context.Context, caller, callee, tenantID, ownerID string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if caller == "" || callee == "" {
		return "", ErrInvalidToken
	}
	now := s.now()
	claims := jwt.MapClaims{
		"iss": caller,
		"aud": callee,
		"iat": now.Unix(),
		"exp": now.Add(s.ttl).Unix(),
		"jti": uuid.NewString(),
	}
	if tenantID != "" {
		claims["tenant_id"] = tenantID
	}
	if ownerID != "" {
		claims["owner_id"] = ownerID
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := tok.SignedString(s.key)
	if err != nil {
		return "", fmt.Errorf("sign token: %w", err)
	}
	return signed, nil
}

// JWTVerifier is the v1 [Verifier] implementation. The zero value is
// not usable — call [NewJWTVerifier].
type JWTVerifier struct {
	key            []byte
	fallbackKeys   [][]byte // additional keys tried on primary-key sig failure
	clockSkew      time.Duration
	allowedIssuers map[string]struct{} // nil = accept any non-empty issuer
	now            func() time.Time
}

// JWTVerifierOption configures optional knobs on [JWTVerifier].
type JWTVerifierOption func(*JWTVerifier)

// WithVerifierClockSkew overrides [DefaultClockSkew]. Negative values
// are clamped to zero.
func WithVerifierClockSkew(skew time.Duration) JWTVerifierOption {
	return func(v *JWTVerifier) {
		if skew < 0 {
			skew = 0
		}
		v.clockSkew = skew
	}
}

// WithAllowedIssuers configures an issuer allow-list. Tokens whose
// `iss` claim isn't in the list are rejected with [ErrUnknownIssuer].
// Without this option (or when all supplied strings are empty), the
// verifier accepts any non-empty `iss`.
//
// Empty strings in the variadic list are silently filtered out. If no
// non-empty issuers remain after filtering (including the len==0 case),
// allowedIssuers is left nil — meaning "no restriction" — matching the
// documented intent of passing no arguments or only blank strings to
// disable the allow-list check. This prevents the silent
// "reject-everything" failure that occurs when a non-nil empty map is
// set: VerifyFull's `allowedIssuers != nil` guard passes but every
// lookup returns false → ErrUnknownIssuer for ALL valid tokens (#2159).
func WithAllowedIssuers(issuers ...string) JWTVerifierOption {
	return func(v *JWTVerifier) {
		m := make(map[string]struct{}, len(issuers))
		for _, iss := range issuers {
			if iss != "" {
				m[iss] = struct{}{}
			}
		}
		if len(m) == 0 {
			// No non-empty issuers — leave allowedIssuers nil (no restriction).
			return
		}
		v.allowedIssuers = m
	}
}

// WithVerifierClock injects a deterministic clock for tests.
func WithVerifierClock(now func() time.Time) JWTVerifierOption {
	return func(v *JWTVerifier) {
		if now != nil {
			v.now = now
		}
	}
}

// WithVerifierFallbackKeys adds additional HMAC keys that are tried
// when the primary key fails signature verification. This is the
// substrate-native zero-downtime key-rotation primitive.
//
// During a rotation window the operator sets the NEW key as the
// primary (what new signers mint against) and passes the OLD key
// here (so tokens minted against the old key are still accepted):
//
//	verifier, err := intersvcauth.NewJWTVerifier(
//	    newKey,
//	    intersvcauth.WithVerifierFallbackKeys(oldKey),
//	)
//
// Once all services have been redeployed with the new primary key the
// fallback can be dropped. Multiple fallbacks can be supplied for
// rolling multi-step rotations — they are tried in the order given.
//
// Each fallback key must satisfy [MinKeyBytes]; keys shorter than 32
// bytes are silently ignored (they can't have been used to produce
// valid tokens since [NewJWTSigner] rejects short keys at construction).
func WithVerifierFallbackKeys(keys ...[]byte) JWTVerifierOption {
	return func(v *JWTVerifier) {
		for _, k := range keys {
			if len(k) >= MinKeyBytes {
				v.fallbackKeys = append(v.fallbackKeys, k)
			}
		}
	}
}

// NewJWTVerifier constructs a [JWTVerifier] with the supplied HMAC
// key (must be ≥ [MinKeyBytes] bytes). Returns [ErrInsecureKey] if
// key is too short.
func NewJWTVerifier(key []byte, opts ...JWTVerifierOption) (*JWTVerifier, error) {
	if len(key) < MinKeyBytes {
		return nil, ErrInsecureKey
	}
	v := &JWTVerifier{
		key:       key,
		clockSkew: DefaultClockSkew,
		now:       time.Now,
	}
	for _, opt := range opts {
		opt(v)
	}
	return v, nil
}

// Verify satisfies [Verifier]. See package doc for the sentinel
// discrimination policy. expectedCallee MUST be non-empty — passing
// "" returns ErrInvalidToken (callers that don't know their own
// service name shouldn't be verifying).
func (v *JWTVerifier) Verify(ctx context.Context, token, expectedCallee string) (string, error) {
	c, err := v.VerifyFull(ctx, token, expectedCallee)
	if err != nil {
		return "", err
	}
	return c.Caller, nil
}

// VerifyFull verifies the token identically to [Verify] but returns a
// [JWTClaims] value that exposes all typed claims — in particular
// [JWTClaims.TenantID] when the token was minted with [WithTenantID].
//
// The HTTP middleware and gRPC interceptors call VerifyFull
// (via a type-assertion to the unexported [claimsVerifier] interface)
// so that tenant_id is injected into the request context and
// retrievable downstream via [TenantFromContext].
//
// Callers that only need the caller identity should prefer the simpler
// [Verify] method; VerifyFull is for callers that need the full claim set.
func (v *JWTVerifier) VerifyFull(ctx context.Context, token, expectedCallee string) (JWTClaims, error) {
	return v.verifyFullAt(ctx, token, expectedCallee, v.now())
}

// VerifyFullAt verifies the token exactly like [JWTVerifier.VerifyFull],
// except that the temporal claims (exp, nbf, iat — each with the
// configured clock skew) are evaluated at the instant at instead of the
// verifier's clock. A zero at means "now" (identical to VerifyFull).
//
// It exists for DURABLE message delivery (#5113): a JetStream message is
// verified when it is consumed, which can be long after it was published
// — a consumer that was down, a redelivery deferred by an in-flight
// idempotency lease, a nak backoff — while the token minted at publish
// time lives only [DefaultTokenTTL]. The eventbus passes the instant the
// broker durably STORED the message, so the question asked is "was this
// token valid when the broker accepted the message?". For a message the
// broker really stored, the token-reuse window is unchanged: a captured
// token attached to a NEW message is stored at a later instant and
// expires exactly as it would on a live verification. nats-server assigns
// that instant, but it reaches the consumer in the delivery's reply
// subject, which a principal allowed to publish to the consumer's inbox
// can forge; the eventbus therefore honours it only within its
// redelivery horizon (eventbus.NATSConfig.TenantTokenRedeliveryHorizon)
// and documents the inbox-publish trust boundary.
//
// Signature, audience and issuer checks are identical to VerifyFull. Do
// not pass a caller-supplied instant, and bound one read off the wire: at
// must come from a source the token's bearer cannot influence, or be
// limited to a window that makes an old capture useless.
func (v *JWTVerifier) VerifyFullAt(ctx context.Context, token, expectedCallee string, at time.Time) (JWTClaims, error) {
	if at.IsZero() {
		at = v.now()
	}
	return v.verifyFullAt(ctx, token, expectedCallee, at)
}

// verifyFullAt is the shared body of VerifyFull and VerifyFullAt; now is
// the instant the temporal claims are evaluated at.
func (v *JWTVerifier) verifyFullAt(ctx context.Context, token, expectedCallee string, now time.Time) (JWTClaims, error) {
	if err := ctx.Err(); err != nil {
		return JWTClaims{}, err
	}
	if token == "" || expectedCallee == "" {
		return JWTClaims{}, ErrInvalidToken
	}

	// Parse without using jwt's built-in time validation — we apply
	// our own, with the configured clock-skew tolerance against the
	// injected clock. WithoutClaimsValidation disables jwt/v5's
	// exp/nbf/iat auto-checks; we re-implement all three below (exp →
	// ErrExpired, nbf → ErrNotYetValid, future-iat → ErrInvalidToken)
	// against the injected clock, and still validate signature here.
	//
	// tryParse attempts signature validation against one HMAC key.
	// Returns (tok, nil) on success, or (nil, err) on any failure.
	// Called first with the primary key and then with each fallback
	// key until one succeeds (zero-downtime key rotation support).
	parser := jwt.NewParser(jwt.WithoutClaimsValidation())
	tryParse := func(key []byte) (*jwt.Token, error) {
		return parser.Parse(token, func(t *jwt.Token) (any, error) {
			// Algorithm pinning (issue #2449): use a pointer-identity check
			// against jwt.SigningMethodHS256, not a family-type assertion
			// (*jwt.SigningMethodHMAC). The family type is shared by HS256,
			// HS384, and HS512 — a type assertion matches all three, letting
			// an HS384/HS512 token (signed with the same symmetric key) pass
			// validation even though this package only mints HS256.
			// Pointer-identity accepts ONLY the singleton HS256 instance.
			if t.Method != jwt.SigningMethodHS256 {
				return nil, ErrInvalidToken
			}
			return key, nil
		})
	}

	tok, err := tryParse(v.key)
	if err != nil || !tok.Valid {
		// Primary key failed — try each fallback key in order.
		// This supports zero-downtime rotation: during the rotation
		// window the new key is primary and the old key is a fallback,
		// so tokens signed with either key are accepted.
		for _, fb := range v.fallbackKeys {
			fbTok, fbErr := tryParse(fb)
			if fbErr == nil && fbTok.Valid {
				tok = fbTok
				err = nil
				break
			}
		}
	}
	if err != nil || !tok.Valid {
		// Signature failures, malformed tokens, wrong-alg headers
		// all collapse to ErrInvalidToken.
		return JWTClaims{}, ErrInvalidToken
	}

	rawClaims, ok := tok.Claims.(jwt.MapClaims)
	if !ok {
		return JWTClaims{}, ErrInvalidToken
	}

	// Audience check — token MUST be addressed to expectedCallee.
	//
	// RFC 7519 §4.1.3 permits the `aud` claim to be either a single
	// StringOrURI or an array of StringOrURIs. External issuers (and
	// libraries with MarshalSingleStringAsArray enabled) may emit the
	// single-callee case as a one-element JSON array. We handle both:
	//   - string: exact match required.
	//   - []interface{}: expectedCallee must be present in the slice.
	// An empty array or a non-string element type is rejected as invalid.
	switch audVal := rawClaims["aud"].(type) {
	case string:
		if audVal == "" {
			return JWTClaims{}, ErrInvalidToken
		}
		if audVal != expectedCallee {
			return JWTClaims{}, ErrWrongAudience
		}
	case []any:
		if len(audVal) == 0 {
			return JWTClaims{}, ErrInvalidToken
		}
		// Scan ALL elements (no early break): a non-string element makes the
		// aud claim malformed regardless of where it sits relative to the
		// match, so the rejection is order-independent — otherwise
		// ["billing", 42] would be accepted while [42, "billing"] is rejected.
		found := false
		for _, elem := range audVal {
			s, ok := elem.(string)
			if !ok {
				return JWTClaims{}, ErrInvalidToken
			}
			if s == expectedCallee {
				found = true
			}
		}
		if !found {
			return JWTClaims{}, ErrWrongAudience
		}
	default:
		return JWTClaims{}, ErrInvalidToken
	}

	// Issuer check — must be present; allow-list applied if configured.
	iss, ok := rawClaims["iss"].(string)
	if !ok || iss == "" {
		return JWTClaims{}, ErrInvalidToken
	}
	if v.allowedIssuers != nil {
		if _, allowed := v.allowedIssuers[iss]; !allowed {
			return JWTClaims{}, ErrUnknownIssuer
		}
	}

	// Expiry check — applied with clock-skew tolerance against the
	// injected clock. exp is float64 in MapClaims (JSON numbers).
	expRaw, ok := rawClaims["exp"]
	if !ok {
		return JWTClaims{}, ErrInvalidToken
	}
	expUnix, expErr := claimToInt64(expRaw)
	if expErr != nil {
		return JWTClaims{}, ErrInvalidToken
	}
	expiry := time.Unix(expUnix, 0)
	if now.After(expiry.Add(v.clockSkew)) {
		return JWTClaims{}, ErrExpired
	}

	// Not-before check (RFC 7519 §4.1.5) — a token carrying an `nbf`
	// claim is not valid until that instant. Applied with the same
	// clock-skew tolerance as `exp`, in the mirror direction: reject
	// while `now + clockSkew` is still before nbf. WithoutClaimsValidation
	// (above) disabled jwt/v5's built-in nbf check, so we re-implement it
	// here — otherwise a validly-signed token with a future nbf would be
	// accepted before its activation window. The claim is OPTIONAL:
	// mint() never emits nbf, so this only gates externally-crafted
	// tokens; an absent nbf passes untouched.
	if nbfRaw, present := rawClaims["nbf"]; present {
		nbfUnix, nbfErr := claimToInt64(nbfRaw)
		if nbfErr != nil {
			return JWTClaims{}, ErrInvalidToken
		}
		notBefore := time.Unix(nbfUnix, 0)
		if notBefore.After(now.Add(v.clockSkew)) {
			return JWTClaims{}, ErrNotYetValid
		}
	}

	// Issued-at sanity (RFC 7519 §4.1.6) — reject a token whose `iat` is
	// meaningfully in the FUTURE (beyond clock-skew tolerance). A future
	// issue-time implies a clock-skewed or manipulated signer rather than
	// a legitimate activation window, so it is treated as malformed
	// (ErrInvalidToken), not a temporal-not-yet-valid state. jwt/v5's
	// built-in iat check was disabled above; we re-implement the
	// forward-dated guard here. The claim is OPTIONAL and every token
	// mint() emits carries iat == now(), so past/present iat (the normal
	// case) passes untouched.
	if iatRaw, present := rawClaims["iat"]; present {
		iatUnix, iatErr := claimToInt64(iatRaw)
		if iatErr != nil {
			return JWTClaims{}, ErrInvalidToken
		}
		issuedAt := time.Unix(iatUnix, 0)
		if issuedAt.After(now.Add(v.clockSkew)) {
			return JWTClaims{}, ErrInvalidToken
		}
	}

	// Extract optional tenant_id / owner_id claims — "" when absent
	// (backward compat: tokens minted before these claims existed have
	// neither, and both fields default to "").
	tenantID, _ := rawClaims["tenant_id"].(string)
	ownerID, _ := rawClaims["owner_id"].(string)

	return JWTClaims{
		Caller:   iss,
		TenantID: tenantID,
		OwnerID:  ownerID,
	}, nil
}

// claimToInt64 normalizes the JSON-decoded numeric forms a JWT
// timestamp claim may take (float64 from MapClaims is the common
// case; jwt/v5 also supports json.Number). Returns ErrInvalidToken
// if the value isn't numeric.
func claimToInt64(v any) (int64, error) {
	switch x := v.(type) {
	case float64:
		return int64(x), nil
	case int64:
		return x, nil
	case int:
		return int64(x), nil
	case json.Number:
		n, err := x.Int64()
		if err != nil {
			return 0, ErrInvalidToken
		}
		return n, nil
	}
	return 0, errors.New("non-numeric claim")
}
