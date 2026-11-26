package auth

// Regression tests for batch-5a security fixes:
//   - #1990: VerifyPassword must not panic on crafted PHC strings (t=0/p=0/empty-hash)
//   - #1991: ParseToken must reject validly-signed JWTs with no exp claim
//   - #1992: SignToken / IssueRefreshToken must reject negative TTL

import (
	"errors"
	"testing"
	"time"

	"encoding/base64"

	"github.com/golang-jwt/jwt/v5"
)

// --- #1990: VerifyPassword PHC panic surface ---

// TestVerifyPassword_ZeroCostParams pins the property that cost parameters
// of zero in a PHC string return ErrInvalidCredentials rather than panicking.
// argon2.IDKey panics with "argon2: number of rounds too small" when
// iterations < 1, and "argon2: parallelism degree too low" when parallelism < 1.
// The guard must intercept before calling the KDF.
func TestVerifyPassword_ZeroCostParams(t *testing.T) {
	// Build a syntactically valid PHC with legitimate base64 salt + hash
	// but zero cost params. All parsing up to line 158 succeeds; the crash
	// is in argon2.IDKey on line 170.
	b64 := base64.RawStdEncoding
	salt := b64.EncodeToString(make([]byte, 16)) // valid 16-byte salt
	hash := b64.EncodeToString(make([]byte, 32)) // valid 32-byte hash

	cases := []struct {
		name string
		phc  string
	}{
		{
			name: "iterations-zero",
			// t=0 → argon2.IDKey panics "rounds too small"
			phc: "$argon2id$v=19$m=65536,t=0,p=2$" + salt + "$" + hash,
		},
		{
			name: "parallelism-zero",
			// p=0 → argon2.IDKey panics "parallelism degree too low"
			phc: "$argon2id$v=19$m=65536,t=3,p=0$" + salt + "$" + hash,
		},
		{
			name: "both-zero",
			phc:  "$argon2id$v=19$m=65536,t=0,p=0$" + salt + "$" + hash,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Use a recover so a panic surfaces as a test failure rather than
			// aborting the whole suite.
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("VerifyPassword(%s) panicked: %v", c.name, r)
					}
				}()
				err := VerifyPassword("anything", c.phc)
				if !errors.Is(err, ErrInvalidCredentials) {
					t.Errorf("VerifyPassword(%s) = %v; want ErrInvalidCredentials", c.name, err)
				}
			}()
		})
	}
}

// TestVerifyPassword_EmptyHashSegment pins the property that a PHC string
// with a trailing '$' (empty hash segment after base64 decode returns a
// zero-length byte slice) returns ErrInvalidCredentials and does not panic.
// Without the guard, len(want)==0 reaches argon2.IDKey with keyLen=0, then
// blake2b.New(0,nil) returns (nil,err); that nil hash.Hash is dereffed on
// the Write call — nil pointer dereference.
func TestVerifyPassword_EmptyHashSegment(t *testing.T) {
	b64 := base64.RawStdEncoding
	salt := b64.EncodeToString(make([]byte, 16))

	// Empty hash field (trailing '$' with nothing after it).
	phc := "$argon2id$v=19$m=65536,t=3,p=2$" + salt + "$"

	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("VerifyPassword(empty-hash-segment) panicked: %v", r)
			}
		}()
		err := VerifyPassword("anything", phc)
		if !errors.Is(err, ErrInvalidCredentials) {
			t.Errorf("VerifyPassword(empty-hash) = %v; want ErrInvalidCredentials", err)
		}
	}()
}

// --- #1991: ParseToken must reject no-exp tokens ---

// TestParseToken_RejectsNoExpClaim pins the property that a structurally valid,
// correctly-signed JWT without an exp claim is rejected with ErrInvalidToken
// (or ErrExpiredToken — the library surfaces ErrTokenRequiredClaimMissing which
// our handler maps to ErrInvalidToken). A missing exp means the token never
// expires, breaking the 24h session-expiry contract.
func TestParseToken_RejectsNoExpClaim(t *testing.T) {
	secret := []byte("01234567890123456789012345678901abcdef")

	// Craft a token with only sub+iat — deliberately no exp.
	claims := jwt.MapClaims{
		"sub": "user-noexp",
		"iat": time.Now().Unix(),
		// exp intentionally absent
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := tok.SignedString(secret)
	if err != nil {
		t.Fatalf("setup: sign no-exp token: %v", err)
	}

	_, parseErr := ParseToken(signed, secret)
	if parseErr == nil {
		t.Fatalf("ParseToken(no-exp) returned nil error; want ErrInvalidToken (non-expiring tokens must be rejected)")
	}
	// The error must be one of the defined sentinels — never a raw jwt error.
	if !errors.Is(parseErr, ErrInvalidToken) && !errors.Is(parseErr, ErrExpiredToken) {
		t.Errorf("ParseToken(no-exp) = %v; want ErrInvalidToken or ErrExpiredToken", parseErr)
	}
}

// --- #1992: SignToken / IssueRefreshToken reject negative TTL ---

// TestSignToken_RejectsNegativeTTL pins the property that SignToken returns
// ErrInvalidTTL on a negative duration rather than silently issuing an
// always-expired token. A misconfigured env-parsed TTL (e.g. -1h) should
// surface at issue-time, not silently at the client's first use.
func TestSignToken_RejectsNegativeTTL(t *testing.T) {
	secret := []byte("01234567890123456789012345678901abcdef")

	cases := []time.Duration{
		-time.Second,
		-time.Hour,
		-24 * time.Hour,
		-1,
	}
	for _, ttl := range cases {
		tok, err := SignToken("user-neg", secret, ttl)
		if !errors.Is(err, ErrInvalidTTL) {
			t.Errorf("SignToken(ttl=%v) = (%q, %v); want ErrInvalidTTL", ttl, tok, err)
		}
		if tok != "" {
			t.Errorf("SignToken(ttl=%v) returned non-empty token on error", ttl)
		}
	}
}

// TestIssueRefreshToken_RejectsNegativeTTL pins the property that
// IssueRefreshToken returns ErrInvalidTTL on a negative duration. A negative
// TTL produces an expiry instant in the past, so the issued token is dead on
// arrival — the caller should learn this at issue-time.
func TestIssueRefreshToken_RejectsNegativeTTL(t *testing.T) {
	cases := []time.Duration{
		-time.Second,
		-24 * time.Hour,
		-1,
	}
	for _, ttl := range cases {
		raw, hash, exp, err := IssueRefreshToken("user-neg", ttl)
		if !errors.Is(err, ErrInvalidTTL) {
			t.Errorf("IssueRefreshToken(ttl=%v) = (%q, %q, %v, %v); want ErrInvalidTTL", ttl, raw, hash, exp, err)
		}
		if raw != "" || hash != "" {
			t.Errorf("IssueRefreshToken(ttl=%v) returned non-empty raw/hash on error", ttl)
		}
	}
}
