package intersvcauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// authHeader is the request header [HTTPMiddleware] reads, and
// [Transport] writes. Standard "Authorization: Bearer <token>" — the
// scheme is fixed; non-Bearer schemes are rejected at the middleware.
const authHeader = "Authorization"

// HTTPMiddleware returns a stdlib middleware that reads the
// `Authorization: Bearer <token>` header, calls verifier.Verify against
// the supplied expectedCallee, and rejects unauthorized requests with
// 401. On success, the verified caller identity is attached to ctx so
// downstream handlers can read it via [CallerFromContext].
//
// expectedCallee is THIS service's name — the audience claim in any
// incoming token must match it. Tokens minted for a different callee
// are rejected with 401 (audience mismatch is the load-bearing
// token-replay protection).
//
// Behavior matrix:
//
//   - nil verifier → 401 + `{"error":"intersvcauth not configured"}` when a
//     `Bearer` header is present (no panic). A nil verifier means the service
//     operator has not set INTERSVC_AUTH_KEY; sending a Bearer token to an
//     unconfigured verifier is rejected rather than crashing the handler goroutine
//     (a panic is a DoS vector). Requests with no Authorization header are also
//     rejected with 401 + `{"error":"missing authorization header"}` so the
//     nil-verifier path never passes through to the inner handler. Closes #1457.
//   - No `Authorization` header → 401 + `{"error":"missing
//     authorization header"}`
//   - Wrong scheme (e.g. `Basic`, raw token, missing space) → 401 +
//     `{"error":"invalid authorization header"}`
//   - `Bearer ` prefix + empty token → 401 same as above
//   - Valid `Bearer <token>` → caller verified, attached to ctx,
//     handler called, response flows back
//   - Verifier returns a sentinel error (expired / wrong-audience /
//     tampered) → 401 + `{"error":"unauthorized"}`. The sentinel is
//     intentionally NOT leaked — uniformity at the inter-service
//     boundary beats per-failure debugging-detail.
//   - Verifier returns a non-sentinel error (e.g. a future
//     network-backed Verifier hitting a transient blip) → 503 +
//     `{"error":"auth verification failed"}`. Distinguishes operational
//     failure from authentication failure so upstream callers can back
//     off + retry instead of treating the call as denied.
func HTTPMiddleware(verifier Verifier, expectedCallee string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw := r.Header.Get(authHeader)
			if raw == "" {
				writeJSONError(w, http.StatusUnauthorized, "missing authorization header")
				return
			}
			// Guard: a nil verifier means INTERSVC_AUTH_KEY is unset. We must
			// reject rather than panic (nil-deref on verifier.Verify is a DoS
			// vector — any client sending a Bearer header would crash the handler
			// goroutine). Return 401 so the caller knows the endpoint enforces
			// auth even when the key hasn't been configured yet. Closes #1457.
			if verifier == nil {
				writeJSONError(w, http.StatusUnauthorized, "intersvcauth not configured")
				return
			}
			// Case-insensitive "Bearer " prefix per RFC 7235 §2.1.
			if len(raw) <= len(bearerPrefix) || !strings.EqualFold(raw[:len(bearerPrefix)], bearerPrefix) {
				writeJSONError(w, http.StatusUnauthorized, "invalid authorization header")
				return
			}
			token := raw[len(bearerPrefix):]
			if token == "" {
				writeJSONError(w, http.StatusUnauthorized, "invalid authorization header")
				return
			}

			var enrichedCtx context.Context
			if cv, ok := verifier.(claimsVerifier); ok {
				// Full-claims path: JWTVerifier (and any impl that
				// embeds VerifyFull). Stamps both caller identity and
				// tenant_id onto ctx in one call.
				c, err := cv.VerifyFull(r.Context(), token, expectedCallee)
				if err != nil {
					if isAuthSentinel(err) {
						writeJSONError(w, http.StatusUnauthorized, "unauthorized")
						return
					}
					writeJSONError(w, http.StatusServiceUnavailable, "auth verification failed")
					return
				}
				enrichedCtx = withClaims(r.Context(), c)
			} else {
				// Fallback path: plain Verifier that doesn't expose
				// VerifyFull. Only caller identity is available.
				caller, err := verifier.Verify(r.Context(), token, expectedCallee)
				if err != nil {
					if isAuthSentinel(err) {
						writeJSONError(w, http.StatusUnauthorized, "unauthorized")
						return
					}
					writeJSONError(w, http.StatusServiceUnavailable, "auth verification failed")
					return
				}
				enrichedCtx = context.WithValue(r.Context(), callerCtxKey{}, caller)
			}

			next.ServeHTTP(w, r.WithContext(enrichedCtx))
		})
	}
}

// Transport wraps base with an [http.RoundTripper] that signs each
// outbound request via signer.Sign. The token is attached as
// `Authorization: Bearer <token>`.
//
// caller is THIS service's name (the iss claim baked into every
// minted token). calleeFn extracts the target service name per
// request — typically a closure that returns a constant for a
// single-peer client, or a host→service map for multi-peer clients.
//
// nil base falls back to [http.DefaultTransport] (matches the
// tracing.Transport convention).
//
// Sign errors propagate as RoundTrip errors — http.Client surfaces
// them; callers SHOULD log + back off. The wire request is NOT sent
// when Sign fails (fail-closed; phantom unsigned calls would be
// worse than a transient retry).
func Transport(signer Signer, caller string, calleeFn func(*http.Request) string, base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &signingTransport{
		signer:   signer,
		caller:   caller,
		calleeFn: calleeFn,
		base:     base,
	}
}

// signingTransport is the [http.RoundTripper] returned by [Transport].
type signingTransport struct {
	signer   Signer
	caller   string
	calleeFn func(*http.Request) string
	base     http.RoundTripper
}

// RoundTrip satisfies [http.RoundTripper]. Mints a token, attaches it
// as `Authorization: Bearer <token>`, then delegates to base. If Sign
// fails, the request is NOT sent — the request body is closed and the
// error is returned directly so http.Client surfaces it to the caller.
// After delegation, base owns the body.
//
// The request is cloned before adding the header (per RoundTripper
// contract — implementations must not modify the supplied *Request).
//
// Per-call tenant ID propagation: when the signer implements the
// internal [tenantSigner] interface (which [JWTSigner] does),
// RoundTrip extracts [TenantFromContext] from the request context and
// calls [JWTSigner.SignWithTenantID]. This makes tenant ID forwarding
// automatic when using [Transport] — no operator wiring change needed
// beyond having the inbound middleware stamp the tenant via
// [HTTPMiddleware] / [UnaryServerInterceptor].
func (t *signingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	callee := ""
	if t.calleeFn != nil {
		callee = t.calleeFn(req)
	}

	var (
		token string
		err   error
	)
	switch sg := t.signer.(type) {
	case claimsSigner:
		// Per-call full-claims propagation: extract tenant_id AND owner_id
		// from the inbound ctx (stamped by HTTPMiddleware /
		// UnaryServerInterceptor) and embed both in the outbound token
		// automatically — the owner claim rides the same path tenant does.
		token, err = sg.SignWithClaims(req.Context(), t.caller, callee, TenantFromContext(req.Context()), OwnerFromContext(req.Context()))
	case tenantSigner:
		// Tenant-only fallback (third-party signer without SignWithClaims).
		token, err = sg.SignWithTenantID(req.Context(), t.caller, callee, TenantFromContext(req.Context()))
	default:
		token, err = t.signer.Sign(req.Context(), t.caller, callee)
	}
	if err != nil {
		// base is never reached, so the RoundTripper contract (close the
		// request body, errors included) falls on this transport (#5935).
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	// Clone the request so we don't mutate the caller's *Request.
	cloned := req.Clone(req.Context())
	if cloned.Header == nil {
		cloned.Header = make(http.Header)
	}
	cloned.Header.Set(authHeader, bearerPrefix+token)
	return t.base.RoundTrip(cloned)
}

// RequireTenant returns a middleware that gates access on the presence
// of a tenant claim in the verified JWT. It is designed to be layered
// after [HTTPMiddleware] (or the gRPC [UnaryServerInterceptor]):
//
//	mux.Handle("/api/", intersvcauth.HTTPMiddleware(verifier, "billing")(
//	    intersvcauth.RequireTenant(
//	        http.HandlerFunc(myHandler),
//	    ),
//	))
//
// Decision matrix:
//
//   - No tenant claim in ctx (ok == false per [TenantFromContextOK]):
//     403 + `{"error":"tenant_required","message":"this endpoint requires a tenant claim in the JWT"}`
//   - Tenant claim present, value is "" (ok == true, value empty):
//     passes through — the JWT explicitly carried an empty tenant ID.
//     Operators that want to reject empty strings SHOULD add a
//     second check inside the handler or layer a thin wrapper.
//   - Tenant claim present, value non-empty (the common case):
//     passes through.
//
// Note: RequireTenant checks for claim *presence*, not claim *validity*.
// Authentication (signature, expiry, audience) is the responsibility of
// the preceding [HTTPMiddleware]. RequireTenant only asks "did the verified
// caller include a tenant_id claim?".
func RequireTenant(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := TenantFromContextOK(r.Context()); !ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"tenant_required","message":"this endpoint requires a tenant claim in the JWT"}`))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// TenantFromHTTPHeader returns an HTTP middleware that reads the named
// request header and stamps its value onto the request context via
// [WithTenantContext]. This is the user-facing HTTP counterpart to the
// inter-service JWT path: end-user requests from a web client or API
// gateway that carry a tenant identifier in a plain HTTP header (e.g.
// `X-Tenant-ID`) can be plumbed into `intersvcauth.TenantFromContext`
// without requiring a full inter-service JWT.
//
// Typical wiring:
//
//	// In main.go, after the existing middleware chain:
//	mux.Handle("/api/", TenantFromHTTPHeader("X-Tenant-ID")(apiHandler))
//
//	// Handler reads the tenant normally:
//	tenantID := intersvcauth.TenantFromContext(r.Context()) // e.g. "acme-corp"
//
// Behaviour:
//   - If the header is present and non-empty, the value is stamped onto
//     the request context via [WithTenantContext] and the inner handler
//     is called with the enriched context.
//   - If the header is absent or empty, the inner handler is called
//     with the original context unchanged — [TenantFromContext] returns
//     `""` in that case. The middleware is permissive: tenant-required
//     enforcement belongs downstream in [RequireTenant].
//   - If the context already carries a non-empty tenant (e.g. the
//     verified `tenant_id` claim stamped by [HTTPMiddleware]) and the
//     header value differs, the request is rejected with 403
//     `{"error":"tenant header does not match authenticated tenant"}`
//     and the inner handler is NOT called: the header can never
//     override a verified tenant (issue #5436). A matching header is a
//     no-op.
//   - The header name is canonical-form matched by net/http (case-
//     insensitive lookup), so `x-tenant-id` and `X-Tenant-ID` are
//     equivalent at the wire level.
//
// This middleware is opt-in: it is NOT wired automatically by the
// scaffold. Operators who need header-based tenant routing add it by
// hand (or through the commented `@hexago:wire:middleware` block in
// `cmd/<ctx>/main.go`) alongside the standard middleware chain.
//
// Security note: this middleware trusts the header value without
// additional authentication. Use it only on routes protected by
// prior authentication middleware ([HTTPMiddleware] for inter-service
// calls, or the application's own auth middleware for end-user routes)
// where the upstream caller is already verified to act on behalf of
// the named tenant. This module ships no end-user middleware; one built
// on [github.com/inxpired/hexago-runtime/auth.ParseToken] looks like:
//
//	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
//	if !ok {
//	    http.Error(w, "unauthorized", http.StatusUnauthorized)
//	    return
//	}
//	userID, err := auth.ParseToken(token, secret)
//	if err != nil {
//	    http.Error(w, "unauthorized", http.StatusUnauthorized)
//	    return
//	}
//	next.ServeHTTP(w, r.WithContext(authn.WithUserID(r.Context(), userID)))
func TenantFromHTTPHeader(headerName string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if tenantID := r.Header.Get(headerName); tenantID != "" {
				// A tenant already in ctx came from a verified source
				// (the JWT claim stamped by HTTPMiddleware). The header is
				// caller-controlled, so it must never override it (#5436).
				if verified := TenantFromContext(r.Context()); verified != "" && verified != tenantID {
					writeJSONError(w, http.StatusForbidden, "tenant header does not match authenticated tenant")
					return
				}
				r = r.WithContext(WithTenantContext(r.Context(), tenantID))
			}
			next.ServeHTTP(w, r)
		})
	}
}

// isAuthSentinel reports whether err is one of the package's
// authentication-failure sentinels. The transport boundary should
// uniformly return 401 for these — discriminating per-sentinel leaks
// debugging detail to remote callers.
//
// ErrNotYetValid (a future-`nbf` token) is included alongside the other
// token-validation sentinels (#3867): all five carry errcat.Unauthorized,
// and omitting one here previously fell through to the 503/Unavailable
// branch below — misreporting a deterministically-denied client-auth
// condition as a transient outage, which invites callers with
// retry-on-503 semantics to busy-retry a call that will never succeed.
func isAuthSentinel(err error) bool {
	return errors.Is(err, ErrInvalidToken) ||
		errors.Is(err, ErrExpired) ||
		errors.Is(err, ErrNotYetValid) ||
		errors.Is(err, ErrWrongAudience) ||
		errors.Is(err, ErrUnknownIssuer)
}

// writeJSONError writes a small JSON response with the documented
// shape `{"error":"<msg>"}`. Inlined here (rather than calling out to
// httperr) to keep intersvcauth a leaf package —
// importing httperr would tangle the import graph. Mirrors the
// idempotency convention.
//
// msg is JSON-encoded via json.Marshal so that a future caller passing
// a message with quotes or backslashes cannot produce malformed or
// injectable JSON (fixes #2216 — the previous raw-concat approach was
// latent; all current callers pass compile-time literals, but the
// function signature provided no enforcement).
func writeJSONError(w http.ResponseWriter, status int, msg string) {
	encoded, err := json.Marshal(msg)
	if err != nil {
		// json.Marshal on a plain string never errors; fall back to a
		// safe static body rather than writing nothing.
		encoded = []byte(`"internal error"`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(append([]byte(`{"error":`), encoded...), '}'))
}
