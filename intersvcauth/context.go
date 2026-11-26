package intersvcauth

import "context"

// callerCtxKey is the unexported context key under which the verified
// caller identity is stamped by transport adapters (HTTP middleware
// + gRPC interceptors). The unexported type guarantees no collision
// with other packages that happen to use the same string key.
//
// The HTTP middleware and the gRPC interceptors both stamp this
// key; [CallerFromContext] retrieves it irrespective of transport, so
// downstream handlers that span both transports see a uniform API.
type callerCtxKey struct{}

// tenantIDKey is the unexported context key under which the verified
// tenant ID claim is stamped by transport adapters when the inbound
// JWT contains a `tenant_id` claim (set by [WithTenantID] on the
// caller's [JWTSigner]).
//
// Only [JWTVerifier]-backed transports inject this key (via the
// internal [claimsVerifier] interface). Transports wrapping a plain
// [Verifier] do not inject it; [TenantFromContext] returns "" safely.
type tenantIDKey struct{}

// ownerIDKey is the unexported context key under which the verified
// record-owner ID claim is stamped by transport adapters when the
// inbound JWT contains an `owner_id` claim (set per-call via
// [JWTSigner.SignWithClaims]).
//
// It is the orthogonal sibling of [tenantIDKey]: where tenant_id names
// the organization/tenant a call acts within, owner_id names the
// individual end-user (the record owner's `sub`) an owned-entity read
// must be scoped to. Hexago's cross-context row-projection over an
// OWNED producer (T5b) propagates the declarer row's owner_id over this
// channel so the producing context applies its owner scope server-side
// from a TRUSTED s2s claim — never a wire-supplied, forgeable owner_id.
//
// Only [JWTVerifier]-backed transports inject this key (via the
// internal [claimsVerifier] interface). Transports wrapping a plain
// [Verifier] do not inject it; [OwnerFromContext] returns "" safely,
// so an owner-scoped producer read FAILS CLOSED (no record has an
// empty owner_id).
type ownerIDKey struct{}

// claimsVerifier is an internal interface satisfied by [JWTVerifier].
// It extends [Verifier] with [JWTVerifier.VerifyFull] so that the
// HTTP middleware and gRPC interceptors can extract the full
// [JWTClaims] — including [JWTClaims.TenantID] — and stamp all
// claims onto the request context via a single type-assertion.
//
// Third-party [Verifier] implementations that don't expose a full
// claims set are unaffected: the transport adapters fall back to the
// plain [Verifier.Verify] path when the assertion fails.
type claimsVerifier interface {
	VerifyFull(ctx context.Context, token, expectedCallee string) (JWTClaims, error)
}

// tenantSigner is an internal interface satisfied by [JWTSigner].
// It extends [Signer] with [JWTSigner.SignWithTenantID] so that
// the HTTP [Transport] and gRPC [PerRPCCredentials] adapters can
// propagate the request-scoped tenant ID (extracted from ctx via
// [TenantFromContext]) into every outbound token — without changing
// the public [Signer] interface.
//
// The pattern mirrors [claimsVerifier] on the verifier side: an
// internal interface, satisfied by the package-provided concrete
// type, used only by transport adapters that need richer behaviour
// than the minimal public contract.
//
// Third-party [Signer] implementations that don't implement
// [JWTSigner.SignWithTenantID] are unaffected: the transport
// adapters fall back to plain [Signer.Sign] when the assertion fails.
type tenantSigner interface {
	SignWithTenantID(ctx context.Context, caller, callee, tenantID string) (string, error)
}

// claimsSigner is an internal interface satisfied by [JWTSigner].
// It extends [Signer] with [JWTSigner.SignWithClaims] so the HTTP
// [Transport] and gRPC [PerRPCCredentials] adapters can propagate BOTH
// the request-scoped tenant ID AND the record-owner ID (extracted from
// ctx via [TenantFromContext] / [OwnerFromContext]) into every outbound
// token in a single mint — without changing the public [Signer]
// interface.
//
// It supersedes [tenantSigner] for signers that expose the full claim
// set: the transport adapters prefer claimsSigner (both claims), fall
// back to tenantSigner (tenant only), and finally to plain [Signer.Sign]
// (neither). A third-party [Signer] that implements only tenantSigner
// keeps propagating tenant exactly as before; owner propagation is
// additive and never regresses the tenant path.
type claimsSigner interface {
	SignWithClaims(ctx context.Context, caller, callee, tenantID, ownerID string) (string, error)
}

// CallerFromContext returns the caller identity attached by either
// the HTTP middleware or the gRPC server interceptors.
// Returns "" when no caller has been verified — either an anonymous
// request, the middleware/interceptor didn't run, or the verification
// rejected the call (in which case the handler won't have been
// invoked anyway).
func CallerFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(callerCtxKey{}).(string); ok {
		return v
	}
	return ""
}

// TenantFromContext returns the tenant ID stamped by the inbound
// transport middleware when the JWT carried a `tenant_id` claim
// (minted via [WithTenantID] on the signer side).
//
// Returns "" in all non-error cases where no tenant ID is present:
//   - The request went through middleware backed by a plain [Verifier]
//     (not a [JWTVerifier]) — tenant ID injection requires the internal
//     [claimsVerifier] path.
//   - The signer did not call [WithTenantID].
//   - The middleware / interceptor did not run (anonymous request, or
//     rejected before reaching the handler — rejected requests never
//     reach the handler at all).
//
// Never panics. Callers that require a tenant ID should treat "" as
// "not provided" and respond with the appropriate business-level error.
//
// If you need to distinguish "claim absent" from "claim present but
// explicitly empty", use [TenantFromContextOK] instead.
func TenantFromContext(ctx context.Context) string {
	v, _ := TenantFromContextOK(ctx)
	return v
}

// TenantFromContextOK returns the tenant ID stamped by the inbound
// transport middleware, along with a boolean sentinel indicating
// whether the claim was present in the JWT.
//
// The two-return form makes it possible to discriminate "claim absent"
// from "claim present with a value":
//   - ok == false → no `tenant_id` claim was in the JWT (the signer
//     did not call [WithTenantID] or [JWTSigner.SignWithTenantID], the
//     middleware didn't run, or the request reached the handler without
//     going through the middleware).
//   - ok == true → the JWT carried a non-empty `tenant_id` claim;
//     value is the claim value.
//
// Note: [JWTSigner] omits the `tenant_id` claim from the JWT payload
// when the tenant ID is empty (no claim emitted vs. empty-string claim).
// Correspondingly, [withClaims] only stamps the tenant context key when
// the claim is non-empty. As a result, ok==true always implies a
// non-empty value when using the substrate-provided [JWTSigner] /
// [JWTVerifier] pair. The ok/value split is still useful for two things:
//  1. Testing claim presence vs. empty-context (distinguishing "never
//     went through middleware" from "middleware ran but no tenant claim").
//  2. Guard logic in [RequireTenant] that must 403 on absent-claim
//     regardless of whether a value is present.
//
// In practice the overwhelming majority of callers should use
// [TenantFromContext]. Use TenantFromContextOK only when operator logic
// must act on claim presence as distinct from value.
//
// [RequireTenant] uses this to gate access on claim presence (passes
// through on ok == true, returns 403 on ok == false).
func TenantFromContextOK(ctx context.Context) (string, bool) {
	v, ok := ctx.Value(tenantIDKey{}).(string)
	return v, ok
}

// OwnerFromContext returns the record-owner ID stamped by the inbound
// transport middleware when the JWT carried an `owner_id` claim (minted
// per-call via [JWTSigner.SignWithClaims]).
//
// It is the orthogonal sibling of [TenantFromContext]. Hexago's
// cross-context row-projection over an OWNED producer reads this on the
// PRODUCER side to owner-scope the ListBy/GetByID it serves: the CONSUMER
// (declarer) stamps the parent row's owner into ctx via [WithOwnerContext]
// before the outbound projection RPC, [PerRPCCredentials] signs it as an
// `owner_id` claim, and the producer's verifier stamps it back here.
//
// Returns "" in all non-error cases where no owner ID is present (plain
// [Verifier], no `owner_id` claim minted, or middleware did not run /
// rejected the call before the handler). Never panics — an owner-scoped
// producer read treats "" as "no trusted owner claim" and FAILS CLOSED
// (no record has an empty owner_id), which is the required posture for an
// unauthenticated/unclaimed cross-service call.
//
// Use [OwnerFromContextOK] to distinguish "claim absent" from "claim
// present but explicitly empty".
func OwnerFromContext(ctx context.Context) string {
	v, _ := OwnerFromContextOK(ctx)
	return v
}

// OwnerFromContextOK returns the record-owner ID stamped by the inbound
// transport middleware, along with a boolean sentinel indicating whether
// the `owner_id` claim was present in the verified JWT. Mirrors
// [TenantFromContextOK]: ok==false means the token carried no `owner_id`
// claim (the signer did not call [JWTSigner.SignWithClaims] with a
// non-empty owner, the middleware did not run, or the request reached the
// handler without going through the middleware); ok==true means the JWT
// carried a non-empty `owner_id` claim.
//
// [JWTSigner] omits the `owner_id` claim when the owner ID is empty, and
// [withClaims] only stamps the context key for a non-empty owner — so
// ok==true always implies a non-empty value with the substrate-provided
// signer/verifier pair.
func OwnerFromContextOK(ctx context.Context) (string, bool) {
	v, ok := ctx.Value(ownerIDKey{}).(string)
	return v, ok
}

// WithCallerContext returns a new context derived from ctx with the
// caller identity stamped under the canonical caller context key.
// This is the exported counterpart to the unexported transport-adapter
// path ([withClaims]) for use in test helpers and middleware that
// synthesize a verified caller identity without going through the full
// JWT verification flow (e.g. test doubles, integration harnesses).
//
// When caller is empty, the context key is NOT stamped — callers that
// omit a name are treated as unauthenticated by [CallerFromContext]
// (returns ""). Use the authenticated transport adapters
// ([UnaryServerInterceptor], HTTP middleware) for production paths.
func WithCallerContext(ctx context.Context, caller string) context.Context {
	if caller != "" {
		return context.WithValue(ctx, callerCtxKey{}, caller)
	}
	return ctx
}

// WithTenantContext returns a new context derived from ctx with the
// tenant ID stamped under the canonical tenant context key. This is
// the package-level primitive for stamping a tenant claim into any
// context — used by transport adapters (HTTP middleware, gRPC
// interceptors, and [github.com/inxpired/hexago-runtime/eventbus.NATSBus] async consumers) after
// a successful claim extraction.
//
// When tenantID is empty, the context key is NOT stamped — this
// preserves the [TenantFromContextOK] invariant: ok==false reliably
// means "no tenant claim was present", which is distinct from "the
// claim was present with an empty value".
//
// Callers that need to stamp both caller identity and tenant ID (e.g.
// HTTP middleware + gRPC interceptors after a [JWTVerifier.VerifyFull]
// call) should use the unexported [withClaims] helper instead.
func WithTenantContext(ctx context.Context, tenantID string) context.Context {
	if tenantID != "" {
		return context.WithValue(ctx, tenantIDKey{}, tenantID)
	}
	return ctx
}

// WithOwnerContext returns a new context derived from ctx with the
// record-owner ID stamped under the canonical owner context key. This is
// the package-level primitive used by the generated cross-context
// row-projection gRPC adapter: the CONSUMER (declarer) service stamps the
// parent row's owner_id here before the outbound projection RPC so that
// [PerRPCCredentials] propagates it as a signed `owner_id` claim, and the
// producer's inbound interceptor stamps it back via [withClaims] for the
// producer handler to read with [OwnerFromContext].
//
// When ownerID is empty, the context key is NOT stamped — preserving the
// [OwnerFromContextOK] invariant (ok==false reliably means "no owner
// claim present", distinct from "present with an empty value"). An empty
// owner therefore mints no `owner_id` claim, so the producer read FAILS
// CLOSED rather than matching an owner-less record.
func WithOwnerContext(ctx context.Context, ownerID string) context.Context {
	if ownerID != "" {
		return context.WithValue(ctx, ownerIDKey{}, ownerID)
	}
	return ctx
}

// withClaims returns a new context derived from ctx with both the
// caller identity and the tenant ID stamped under their respective
// context keys. Used by transport adapters (HTTP middleware + gRPC
// interceptors) after a successful [JWTVerifier.VerifyFull] call.
//
// The tenant ID key is only stamped when [JWTClaims.TenantID] is
// non-empty. This mirrors the signer-side behavior: [JWTSigner] omits
// the `tenant_id` claim from the JWT payload when no tenant ID is set.
// Keeping the context key absent for empty TenantID is what makes
// [TenantFromContextOK] semantically meaningful — ok==false reliably
// means "the JWT did not carry a tenant_id claim".
func withClaims(ctx context.Context, c JWTClaims) context.Context {
	ctx = context.WithValue(ctx, callerCtxKey{}, c.Caller)
	if c.TenantID != "" {
		ctx = context.WithValue(ctx, tenantIDKey{}, c.TenantID)
	}
	// Stamp the owner_id claim only when non-empty — same posture as
	// tenant_id, keeping [OwnerFromContextOK]'s ok==false meaningful and
	// ensuring an owner-less token never scopes a producer read to "".
	if c.OwnerID != "" {
		ctx = context.WithValue(ctx, ownerIDKey{}, c.OwnerID)
	}
	return ctx
}
