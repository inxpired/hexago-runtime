package authn_test

import (
	"context"
	"testing"

	"github.com/inxpired/hexago-runtime/authn"
)

// TestWithUserIDRoundTrip proves the writer/reader pair round-trips a
// non-empty identity: WithUserID stamps it, UserIDFromContext recovers the
// exact value with ok=true.
func TestWithUserIDRoundTrip(t *testing.T) {
	ctx := authn.WithUserID(context.Background(), "user-123")
	got, ok := authn.UserIDFromContext(ctx)
	if !ok {
		t.Fatalf("UserIDFromContext: ok = false, want true after WithUserID")
	}
	if got != "user-123" {
		t.Fatalf("UserIDFromContext: id = %q, want %q", got, "user-123")
	}
}

// TestUserIDFromContextDefaultEmpty proves an un-stamped context reports
// ok=false and an empty id — the "unauthenticated" signal owner-scoped
// create handlers reject on.
func TestUserIDFromContextDefaultEmpty(t *testing.T) {
	got, ok := authn.UserIDFromContext(context.Background())
	if ok {
		t.Fatalf("UserIDFromContext on bare ctx: ok = true, want false")
	}
	if got != "" {
		t.Fatalf("UserIDFromContext on bare ctx: id = %q, want empty", got)
	}
}

// TestWithUserIDEmptyIsUnauthenticated proves that stamping an empty identity
// is treated as unauthenticated: UserIDFromContext returns ok=false for an
// empty id so owner-scoped handlers applying the !ok gate consistently reject
// both "no identity stamped" AND "empty identity stamped". The generated
// ParseToken already rejects tokens with an empty `sub` before calling
// WithUserID, so this only matters for non-standard custom middleware; the
// defense-in-depth guard here ensures those cases are handled safely too.
func TestWithUserIDEmptyIsUnauthenticated(t *testing.T) {
	ctx := authn.WithUserID(context.Background(), "")
	got, ok := authn.UserIDFromContext(ctx)
	if ok {
		t.Fatalf("UserIDFromContext after WithUserID(\"\"): ok = true, want false (empty identity must be treated as unauthenticated)")
	}
	if got != "" {
		t.Fatalf("UserIDFromContext after WithUserID(\"\"): id = %q, want empty", got)
	}
}

// TestWithUserIDEmptyVsAbsentBothRejectOwned proves the security property:
// both "no identity stamped" (absent context) and "empty identity stamped"
// (WithUserID("")) result in ok=false, so an owner-scoped handler applying
// `if !ok { return 401 }` rejects both cases uniformly without needing a
// separate empty-string check.
func TestWithUserIDEmptyVsAbsentBothRejectOwned(t *testing.T) {
	absent := context.Background()
	empty := authn.WithUserID(context.Background(), "")

	_, absentOK := authn.UserIDFromContext(absent)
	_, emptyOK := authn.UserIDFromContext(empty)

	if absentOK {
		t.Error("absent identity: ok = true, want false")
	}
	if emptyOK {
		t.Error("empty identity: ok = true, want false — owner-scoped handlers must reject empty subs")
	}
}

// TestWithUserIDOverwrite proves a later WithUserID overrides an earlier
// one on the derived context (last writer wins).
func TestWithUserIDOverwrite(t *testing.T) {
	ctx := authn.WithUserID(context.Background(), "first")
	ctx = authn.WithUserID(ctx, "second")
	got, ok := authn.UserIDFromContext(ctx)
	if !ok || got != "second" {
		t.Fatalf("UserIDFromContext after overwrite: got %q ok=%v, want \"second\" true", got, ok)
	}
}

// TestUserIDFromContextWrongValueType proves the key is collision-proof in
// practice: a context value stamped under a DIFFERENT key (here a plain
// string key holding a string) is NOT mistaken for the authn identity —
// UserIDFromContext reports ok=false because it only reads the unexported
// authn key.
func TestUserIDFromContextWrongValueType(t *testing.T) {
	type otherKey struct{}
	ctx := context.WithValue(context.Background(), otherKey{}, "decoy")
	got, ok := authn.UserIDFromContext(ctx)
	if ok {
		t.Fatalf("UserIDFromContext: ok = true for a foreign key, want false (key must be collision-proof)")
	}
	if got != "" {
		t.Fatalf("UserIDFromContext: id = %q for a foreign key, want empty", got)
	}
}

// TestFunctionValueKeyIsNotContextKey is a regression pinning test for issue
// #1981: documents the hazard that motivated fixing the godoc example in the
// generated auth handler templates.
//
// In the generated auth package, UserIDKey is a FUNCTION: `func UserIDKey()
// any { return userIDKey }`. The corrected documented usage is:
//
//	uid, _ := r.Context().Value(pkg.UserIDKey()).(string)  // correct: call the fn
//
// NOT:
//
//	uid, _ := r.Context().Value(pkg.UserIDKey).(string)    // wrong: function value as key
//
// This test demonstrates the distinction using an analogous exported function
// key: stamping under keyFn() (the call result) is visible only via
// ctx.Value(keyFn()), NOT via ctx.Value(keyFn) (the function itself). Any
// consumer copying the wrong (no-parens) example always reads "" and false —
// an unauthenticated-looking result despite a valid token.
func TestFunctionValueKeyIsNotContextKey(t *testing.T) {
	// Analogous to the generated auth package's unexported ctxKey type.
	type ctxKey string
	const userIDKeyVal ctxKey = "userID"

	// Analogous to: func UserIDKey() any { return userIDKey }
	userIDKeyFn := func() any { return userIDKeyVal }

	ctx := context.WithValue(context.Background(), userIDKeyVal, "alice")

	// Correct pattern — calling the function returns the key value:
	got, ok := ctx.Value(userIDKeyFn()).(string)
	if !ok || got != "alice" {
		t.Errorf("ctx.Value(userIDKeyFn()) = %q,%v; want alice,true (corrected documented pattern must round-trip)", got, ok)
	}

	// Wrong pattern — passing the function itself as the key never matches:
	gotWrong, okWrong := ctx.Value(userIDKeyFn).(string)
	if okWrong || gotWrong != "" {
		t.Errorf("ctx.Value(userIDKeyFn) = %q,%v; want \"\",false (function-as-key must NOT match)", gotWrong, okWrong)
	}
}

// TestWithUserEmailRoundTrip proves the display-only email writer/reader pair
// round-trips a non-empty email: WithUserEmail stamps it, UserEmailFromContext
// recovers the exact value with ok=true.
func TestWithUserEmailRoundTrip(t *testing.T) {
	ctx := authn.WithUserEmail(context.Background(), "jane@acme.test")
	got, ok := authn.UserEmailFromContext(ctx)
	if !ok {
		t.Fatalf("UserEmailFromContext: ok = false, want true after WithUserEmail")
	}
	if got != "jane@acme.test" {
		t.Fatalf("UserEmailFromContext: email = %q, want %q", got, "jane@acme.test")
	}
}

// TestUserEmailFromContextDefaultEmpty proves an un-stamped context reports
// ok=false and an empty email — the signal the avatar uses to fall back to the
// user id (then to the generic placeholder).
func TestUserEmailFromContextDefaultEmpty(t *testing.T) {
	got, ok := authn.UserEmailFromContext(context.Background())
	if ok {
		t.Fatalf("UserEmailFromContext on bare ctx: ok = true, want false")
	}
	if got != "" {
		t.Fatalf("UserEmailFromContext on bare ctx: email = %q, want empty", got)
	}
}

// TestWithUserEmailEmptyIsAbsent proves that stamping an empty email is
// indistinguishable from no email: UserEmailFromContext returns ok=false so the
// avatar fall-through (email → id → placeholder) treats it as absent.
func TestWithUserEmailEmptyIsAbsent(t *testing.T) {
	ctx := authn.WithUserEmail(context.Background(), "")
	got, ok := authn.UserEmailFromContext(ctx)
	if ok {
		t.Fatalf("UserEmailFromContext after WithUserEmail(\"\"): ok = true, want false")
	}
	if got != "" {
		t.Fatalf("UserEmailFromContext after WithUserEmail(\"\"): email = %q, want empty", got)
	}
}

// TestUserIDAndEmailDoNotAlias proves the id and email travel under DISTINCT
// keys: stamping only the id leaves the email absent (and vice-versa), and when
// both are present each is recovered independently with its own value. This is
// the security-relevant property — the display-only email can never be mistaken
// for the authorization id by a handler reading UserIDFromContext.
func TestUserIDAndEmailDoNotAlias(t *testing.T) {
	idOnly := authn.WithUserID(context.Background(), "id-1")
	if _, ok := authn.UserEmailFromContext(idOnly); ok {
		t.Error("WithUserID alone leaked into UserEmailFromContext (keys must not alias)")
	}

	emailOnly := authn.WithUserEmail(context.Background(), "a@b.test")
	if _, ok := authn.UserIDFromContext(emailOnly); ok {
		t.Error("WithUserEmail alone leaked into UserIDFromContext (keys must not alias)")
	}

	both := authn.WithUserEmail(authn.WithUserID(context.Background(), "id-1"), "a@b.test")
	gotID, idOK := authn.UserIDFromContext(both)
	gotEmail, emailOK := authn.UserEmailFromContext(both)
	if !idOK || gotID != "id-1" {
		t.Errorf("UserIDFromContext(both) = %q,%v; want id-1,true", gotID, idOK)
	}
	if !emailOK || gotEmail != "a@b.test" {
		t.Errorf("UserEmailFromContext(both) = %q,%v; want a@b.test,true", gotEmail, emailOK)
	}
}
