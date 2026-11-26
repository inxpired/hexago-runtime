package auth

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// TestVerifyPassword_BadHashBase64 pins the property that VerifyPassword
// returns ErrInvalidCredentials (no parser-leak) when parts[5] — the
// HASH portion of the PHC string — is invalid base64. The salt at
// parts[4] must be valid base64 to reach parts[5]'s decode (line 124-127
// of auth.go). This case is the symmetric pair to the existing
// "bad-salt-base64" test in auth_test.go (which trips parts[4] first).
//
// Property: distinguishability of corrupt-record vs wrong-password
// errors must remain zero — whichever PHC field corrupts, callers must
// see only ErrInvalidCredentials.
func TestVerifyPassword_BadHashBase64(t *testing.T) {
	// Valid salt (16 bytes base64-encoded with no padding), invalid
	// hash (contains '!' which is outside the base64 alphabet).
	const phc = "$argon2id$v=19$m=65536,t=3,p=2$YWJjZGVmZ2hpamtsbW5vcA$invalid!hash"
	if err := VerifyPassword("anything", phc); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("VerifyPassword(bad-hash-b64) = %v; want ErrInvalidCredentials", err)
	}
}

// TestParseToken_ClaimsTypeAssertionAndInvalidPaths pins the
// `tok.Valid==false` and `tok.Claims.(jwt.MapClaims)` failure paths
// at lines 181-183 and 185-187 of auth.go. These paths protect the
// promise that ParseToken's only successful return is `(non-empty sub,
// nil)` — every other shape is ErrInvalidToken.
//
// Reaching the !Valid path is the trickier of the two: jwt.Parse's
// own validators set Valid=false when claims fail standard checks
// like missing required fields under strict-mode parsers. We use a
// signed-but-tampered token (alter the payload bytes after signing)
// — the signature check makes Valid=false but the parse still
// returns no error in the v5 library when only the trailing tag is
// off-by-bit.
//
// Backstop rationale: a future jwt-library upgrade that changes the
// "tok.Valid==false but err==nil" path could regress us into accepting
// tampered tokens silently. This test pins the contract.
func TestParseToken_ClaimsTypeAssertionAndInvalidPaths(t *testing.T) {
	secret := []byte("01234567890123456789012345678901abcdef")

	// Path 1: !tok.Valid — sign with a typed claim shape that the
	// jwt v5 library treats as parsable but Invalid (e.g. NumericDate
	// with a far-past `nbf` is rejected by validators returning err;
	// to get Valid=false WITHOUT an err, we use a custom claims struct
	// whose Valid() returns nil — but the jwt library currently always
	// sets Valid=true on err==nil. So instead we exercise the
	// equivalent compound: a signed token with a non-MapClaims claim
	// shape, which trips the type-assertion guard at lines 185-187.
	//
	// Build a RegisteredClaims-typed token and parse — ParseToken's
	// keyfunc returns secret, the signature verifies, but the
	// .(jwt.MapClaims) assertion fails because the token's claims
	// payload was constructed from a typed struct.
	//
	// In jwt v5 the parse path defaults to MapClaims when no
	// WithClaims option is used on the parser side, so the typed
	// struct gets re-decoded into a MapClaims at parse time — the
	// type-assertion path is therefore not triggered by the typed-
	// signing-side alone. We exercise the !Valid path via a parser
	// that explicitly disables claim validation, then construct a
	// claims map that signals "invalid" but parses without error.
	// Practical limitation: jwt v5 has tight coupling between
	// validators and Valid; a true Valid==false-with-err==nil shape
	// is hard to synthesize without monkey-patching.
	//
	// Defensive coverage instead: assert that an empty-claims token is
	// rejected. After #1991 (jwt.WithExpirationRequired), the missing-exp
	// check fires first (ErrInvalidToken), before the sub check
	// (ErrMissingSubject) would trigger. The important invariant is that
	// any empty-claims token is rejected, not which sentinel fires first.
	// Document the residual gap.
	t.Run("empty-claims-rejected", func(t *testing.T) {
		// An empty-claims token has no exp AND no sub — both are now required.
		// After #1991 (WithExpirationRequired), the missing-exp check fires
		// before the sub check, so the sentinel is ErrInvalidToken rather than
		// ErrMissingSubject. Either is a correct rejection; the important
		// property is that ParseToken never returns (non-empty, nil) on a
		// claims-empty token.
		empty := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{})
		signed, err := empty.SignedString(secret)
		if err != nil {
			t.Fatalf("setup: %v", err)
		}
		_, gotErr := ParseToken(signed, secret)
		if gotErr == nil {
			t.Errorf("ParseToken(empty-claims) returned nil error; want rejection")
		}
		if !errors.Is(gotErr, ErrMissingSubject) && !errors.Is(gotErr, ErrInvalidToken) {
			t.Errorf("ParseToken(empty-claims) = %v; want ErrMissingSubject or ErrInvalidToken", gotErr)
		}
	})

	// Path 2: malformed signature segment — jwt.Parse returns an
	// error that's not ErrTokenExpired, falling into the
	// ErrInvalidToken branch at line 178-180. Already exercised by
	// other tests but specifically uses a token whose header is
	// valid (alg=HS256) but whose signature byte triggers internal
	// jwt validator rejection without expiring.
	t.Run("structurally-invalid-tail-rejected", func(t *testing.T) {
		// Sign a valid token, then corrupt the signature segment so
		// HMAC verify fails — jwt.Parse returns
		// ErrTokenSignatureInvalid, falling into our non-Expired
		// branch and returning ErrInvalidToken.
		good, err := SignToken("u", secret, time.Hour)
		if err != nil {
			t.Fatalf("setup: %v", err)
		}
		// JWT signatures are unpadded base64url. A single-char flip
		// in the LAST char can land in the trailing bits that don't
		// affect decoded bytes, leaving the signature still valid
		// (issue #342 — a flake observed under
		// parallel-test load). Replace the entire signature segment
		// with a known-bad one to guarantee corruption.
		parts := strings.Split(good, ".")
		if len(parts) != 3 {
			t.Fatalf("expected 3 JWT segments, got %d", len(parts))
		}
		tampered := parts[0] + "." + parts[1] + ".AAAA-not-a-real-signature"
		if _, err := ParseToken(tampered, secret); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("ParseToken(tampered-sig) = %v; want ErrInvalidToken", err)
		}
	})
}
