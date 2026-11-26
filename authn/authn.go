// Package authn is the shared, naming-stable seam through which the
// authenticated end-user identity (the JWT `sub`) travels from the auth
// middleware to entity handlers.
//
// It exists so that owner-scoped entity handlers can read the caller
// identity from a SINGLE fixed import path —
// `github.com/inxpired/hexago-runtime/authn` — instead of
// importing the per-project auth adapter package (whose name varies by
// entity: userrest, accountrest, …). The auth middleware writes the
// identity via [WithUserID]; owner-scoped entity handlers read it back via
// [UserIDFromContext]. The context key is an unexported struct{} type, so
// it cannot collide with any other package's context keys.
//
// Alongside the authorization identity, the auth middleware MAY also carry
// the caller's email — a human-friendly, display-only attribute — via
// [WithUserEmail], recovered with [UserEmailFromContext]. The UI shells
// prefer it for the sidebar avatar label so an authenticated page greets the
// caller by email rather than by the opaque `sub` id. The email is NEVER an
// authorization input: owner-scoping reads [UserIDFromContext] only.
//
// A project that uses a non-hexago auth middleware can satisfy the same
// contract by writing the identity through [WithUserID] (or by stamping the
// equivalent context value): `authn` is the documented integration
// point for owner-scoped authorization.
//
// The package depends on the standard library `context` only — it adds no
// third-party dependency to a generated app.
package authn

import "context"

// userIDKey is the unexported context key under which the authenticated
// end-user identity (the JWT `sub`) is stamped by the auth middleware via
// [WithUserID]. The unexported struct{} type guarantees no collision with
// any other package that happens to stamp a context value under a string
// (or any exported) key.
type userIDKey struct{}

// WithUserID returns a copy of ctx that carries the authenticated end-user
// identity id (the JWT `sub`). The auth middleware calls this after it has
// verified the inbound token, so that downstream owner-scoped entity
// handlers can recover the identity with [UserIDFromContext].
//
// [github.com/inxpired/hexago-runtime/auth.ParseToken] rejects empty `sub`
// claims, so a middleware built on it never stamps an empty identity. Callers using a custom middleware SHOULD pass a non-empty id;
// an empty id is stored but [UserIDFromContext] reports ok=false for it,
// so owner-scoped handlers treat it the same as an absent identity (401).
func WithUserID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, userIDKey{}, id)
}

// UserIDFromContext returns the authenticated end-user identity previously
// stamped on ctx by [WithUserID], reporting whether a valid (non-empty)
// identity is present.
//
// ok is false when no identity was stamped (the value is absent, was stored
// under a different key, or was the empty string) — owner-scoped handlers
// treat ok=false as "unauthenticated" and reject the request with 401.
// ok is true only when the stamped id is non-empty.
func UserIDFromContext(ctx context.Context) (id string, ok bool) {
	v, ok := ctx.Value(userIDKey{}).(string)
	return v, ok && v != ""
}

// userEmailKey is the unexported context key under which the authenticated
// caller's email (the optional JWT `email` claim) is stamped by the auth
// middleware via [WithUserEmail]. It is a distinct struct{} type from
// [userIDKey] so the display-only email and the authorization id never alias.
type userEmailKey struct{}

// WithUserEmail returns a copy of ctx that carries the authenticated caller's
// email — a human-friendly, DISPLAY-ONLY attribute the UI shells prefer for
// the avatar label. The auth middleware calls this after it verifies the
// inbound token, when the token carries a non-empty `email` claim.
//
// The email is metadata, not authority: it is never read by owner-scoped
// authorization (that path uses [UserIDFromContext] only). An empty email is
// stored but [UserEmailFromContext] reports ok=false for it, so callers treat
// it the same as an absent email (and fall back to the id / placeholder).
func WithUserEmail(ctx context.Context, email string) context.Context {
	return context.WithValue(ctx, userEmailKey{}, email)
}

// UserEmailFromContext returns the authenticated caller's email previously
// stamped on ctx by [WithUserEmail], reporting whether a non-empty email is
// present.
//
// ok is false when no email was stamped (the value is absent, was stored
// under a different key, or was the empty string) — callers then fall back to
// the user id, then to a generic placeholder, for the avatar label. Because
// the email is display-only, an absent email is never an authorization
// failure; it only changes which label the avatar shows.
func UserEmailFromContext(ctx context.Context) (email string, ok bool) {
	v, ok := ctx.Value(userEmailKey{}).(string)
	return v, ok && v != ""
}
