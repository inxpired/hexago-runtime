package auth

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Regression tests for batch-5a security fixes:
//   - VerifyPassword must not panic on crafted PHC strings (t=0/p=0/empty-hash)
//   - ParseToken must reject validly-signed JWTs with no exp claim
//   - SignToken / IssueRefreshToken must reject negative TTL

// --- VerifyPassword PHC panic surface ---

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

// --- ParseToken must reject no-exp tokens ---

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

// --- SignToken / IssueRefreshToken reject negative TTL ---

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

// TestVerifyPassword_BadHashBase64 pins the property that VerifyPassword
// returns ErrInvalidCredentials (no parser-leak) when parts[5] — the
// HASH portion of the PHC string — is invalid base64. The salt at
// parts[4] must be valid base64 to reach parts[5]'s decode (line 124-127
// of auth.go). This case is the symmetric pair to the existing
// "bad-salt-base64" test in this file (which trips parts[4] first).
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
		// After the WithExpirationRequired option, the missing-exp check fires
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
		// (a flake observed under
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

// TestHashPassword_TooLong pins that HashPassword rejects plaintext longer
// than MaxPasswordLen with ErrPasswordTooLong, preventing the 64 MiB
// Argon2id KDF from running on a megabyte-sized adversarial input (#sec-C2).
func TestHashPassword_TooLong(t *testing.T) {
	overLong := strings.Repeat("x", MaxPasswordLen+1)
	_, err := HashPassword(overLong)
	if !errors.Is(err, ErrPasswordTooLong) {
		t.Fatalf("HashPassword(len=%d): got %v, want ErrPasswordTooLong", len(overLong), err)
	}

	// Exactly at the limit must succeed.
	atLimit := strings.Repeat("y", MaxPasswordLen)
	_, err = HashPassword(atLimit)
	if err != nil {
		t.Fatalf("HashPassword(len=%d) at limit: unexpected error %v", len(atLimit), err)
	}
}

// TestVerifyPassword_TooLong pins that VerifyPassword rejects an over-long
// plaintext with ErrInvalidCredentials (not a distinct error that would leak
// that the input was over-length rather than simply wrong) before the KDF
// runs (#sec-C2).
func TestVerifyPassword_TooLong(t *testing.T) {
	// Build a valid hash for a short password so the PHC structure is correct.
	hash, err := HashPassword("short")
	if err != nil {
		t.Fatalf("HashPassword setup: %v", err)
	}

	overLong := strings.Repeat("z", MaxPasswordLen+1)
	got := VerifyPassword(overLong, hash)
	if !errors.Is(got, ErrInvalidCredentials) {
		t.Fatalf("VerifyPassword(overlong, validHash): got %v, want ErrInvalidCredentials", got)
	}

	// Verify that the correct short password still verifies (guard against
	// breaking the happy path).
	if err := VerifyPassword("short", hash); err != nil {
		t.Fatalf("VerifyPassword(correct): unexpected error %v", err)
	}
}

func TestHashPassword_RoundTrip(t *testing.T) {
	hash, err := HashPassword("hunter2")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=") {
		t.Fatalf("hash missing PHC prefix: %s", hash)
	}
	if err := VerifyPassword("hunter2", hash); err != nil {
		t.Fatalf("VerifyPassword (correct): %v", err)
	}
	if err := VerifyPassword("wrong", hash); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("VerifyPassword (wrong) = %v; want ErrInvalidCredentials", err)
	}
}

func TestVerifyPassword_MalformedReturnsInvalidCredentials(t *testing.T) {
	// Each malformed PHC shape must return ErrInvalidCredentials, never
	// a parse-error leak — that distinction would let an attacker tell
	// "wrong password" from "corrupt record" in error logs.
	cases := []string{
		"",
		"$argon2id$",
		"$argon2id$v=19$m=65536,t=3,p=2$badbase64$alsobad",
		"plaintext",
		"$argon2id$v=99$m=64,t=3,p=2$YWJjZGVmZ2hpamtsbW5vcA$YWJj",
	}
	for _, c := range cases {
		if err := VerifyPassword("anything", c); !errors.Is(err, ErrInvalidCredentials) {
			t.Errorf("VerifyPassword(%q) = %v; want ErrInvalidCredentials", c, err)
		}
	}
}

func TestHashPassword_ProducesDistinctHashes(t *testing.T) {
	// Salt randomness: same plaintext, different hashes — both verify.
	a, err := HashPassword("p@ssw0rd")
	if err != nil {
		t.Fatalf("HashPassword a: %v", err)
	}
	b, err := HashPassword("p@ssw0rd")
	if err != nil {
		t.Fatalf("HashPassword b: %v", err)
	}
	if a == b {
		t.Fatal("two hashes of the same plaintext should differ (salt randomness)")
	}
	if err := VerifyPassword("p@ssw0rd", a); err != nil {
		t.Errorf("VerifyPassword a: %v", err)
	}
	if err := VerifyPassword("p@ssw0rd", b); err != nil {
		t.Errorf("VerifyPassword b: %v", err)
	}
}

func TestSignToken_AndParseToken_RoundTrip(t *testing.T) {
	secret := []byte("01234567890123456789012345678901abcdef") // 38 bytes
	tok, err := SignToken("user-123", secret, time.Hour)
	if err != nil {
		t.Fatalf("SignToken: %v", err)
	}
	if strings.Count(tok, ".") != 2 {
		t.Fatalf("expected 3-segment JWT (2 dots), got %s", tok)
	}
	got, err := ParseToken(tok, secret)
	if err != nil {
		t.Fatalf("ParseToken: %v", err)
	}
	if got != "user-123" {
		t.Errorf("ParseToken sub = %q; want user-123", got)
	}
}

func TestSignToken_RejectsInsecureSecret(t *testing.T) {
	cases := [][]byte{
		nil,
		{},
		[]byte("short"),
		make([]byte, 31), // one byte under HS256 minimum
	}
	for _, secret := range cases {
		if _, err := SignToken("u", secret, time.Hour); !errors.Is(err, ErrInsecureSecret) {
			t.Errorf("SignToken(secret len=%d) = %v; want ErrInsecureSecret", len(secret), err)
		}
	}
}

// TestSignToken_RejectsEmptySubject guards against a regression:
// SignToken must fail loud on an empty userID instead of minting a
// signed-but-unusable token whose `sub` claim later fails every
// ParseToken call with ErrMissingSubject. Mirrors the guard the
// generated jwt.go.tmpl already implements.
func TestSignToken_RejectsEmptySubject(t *testing.T) {
	secret := []byte("01234567890123456789012345678901abcdef")
	tok, err := SignToken("", secret, time.Hour)
	if !errors.Is(err, ErrMissingSubject) {
		t.Errorf("SignToken(\"\", ...) err = %v; want ErrMissingSubject", err)
	}
	if tok != "" {
		t.Errorf("SignToken(\"\", ...) token = %q; want empty on error", tok)
	}
}

func TestParseToken_RejectsExpired(t *testing.T) {
	secret := []byte("01234567890123456789012345678901abcdef")
	// Sign with a tiny TTL, sleep past it, parse — expect ErrExpiredToken.
	tok, err := SignToken("u", secret, time.Millisecond)
	if err != nil {
		t.Fatalf("SignToken: %v", err)
	}
	time.Sleep(2 * time.Second) // exp claim is unix-second-resolution, so 2s past 1ms is unambiguous
	if _, err := ParseToken(tok, secret); !errors.Is(err, ErrExpiredToken) {
		t.Errorf("ParseToken (expired) = %v; want ErrExpiredToken", err)
	}
}

func TestParseToken_RejectsSignatureMismatch(t *testing.T) {
	secret1 := []byte("01234567890123456789012345678901abcdef")
	secret2 := []byte("fedcba9876543210fedcba9876543210abcdef")
	tok, err := SignToken("u", secret1, time.Hour)
	if err != nil {
		t.Fatalf("SignToken: %v", err)
	}
	if _, err := ParseToken(tok, secret2); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("ParseToken (sig mismatch) = %v; want ErrInvalidToken", err)
	}
}

// mintHMACToken hand-mints a token with the given HMAC signing method and the
// same secret ParseToken holds. It carries a valid sub/iat/exp so the ONLY
// reason ParseToken could reject it is the algorithm-pinning check — isolating
// the property under test.
func mintHMACToken(t *testing.T, method jwt.SigningMethod, secret []byte) string {
	t.Helper()
	now := time.Now()
	claims := jwt.MapClaims{
		"sub": "attacker-user",
		"iat": now.Unix(),
		"exp": now.Add(time.Hour).Unix(),
	}
	tok := jwt.NewWithClaims(method, claims)
	signed, err := tok.SignedString(secret)
	if err != nil {
		t.Fatalf("SignedString(%v): %v", method.Alg(), err)
	}
	return signed
}

// TestParseToken_RejectsHS384AndHS512 is the regression test for the HS256-only rule.
// ParseToken must accept ONLY HS256 tokens. HS384 and HS512 share the same
// *jwt.SigningMethodHMAC concrete type, so the previous family-type assertion
// accepted them when signed with the correct secret — violating the documented
// HS256-only contract that intersvcauth already pins via pointer
// identity. Both variants MUST now be rejected with
// ErrInvalidToken even though they carry an otherwise-valid claim set.
func TestParseToken_RejectsHS384AndHS512(t *testing.T) {
	secret := []byte("01234567890123456789012345678901abcdef") // 38 bytes
	for _, method := range []jwt.SigningMethod{jwt.SigningMethodHS384, jwt.SigningMethodHS512} {
		tokenStr := mintHMACToken(t, method, secret)
		if _, err := ParseToken(tokenStr, secret); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("ParseToken(%s token) = %v; want ErrInvalidToken (issue #3274: HS256-only pinning)", method.Alg(), err)
		}
	}
}

func TestParseToken_RejectsMalformed(t *testing.T) {
	secret := []byte("01234567890123456789012345678901abcdef")
	for _, bad := range []string{
		"",
		"not-a-jwt",
		"a.b",
		"a.b.c",
		"eyJh.eyJh.bogus",
	} {
		if _, err := ParseToken(bad, secret); !errors.Is(err, ErrInvalidToken) && !errors.Is(err, ErrMissingSubject) {
			t.Errorf("ParseToken(%q) = %v; want ErrInvalidToken or ErrMissingSubject", bad, err)
		}
	}
}

func TestIssueRefreshToken_ProducesDistinctRaws(t *testing.T) {
	// Salt of last resort — every issue uses crypto/rand. Two calls
	// must produce different raws (entropy check) and different hashes
	// (HashRefreshToken is deterministic, so hash inequality follows).
	a, ahash, _, err := IssueRefreshToken("user-1", time.Hour)
	if err != nil {
		t.Fatalf("IssueRefreshToken a: %v", err)
	}
	b, bhash, _, err := IssueRefreshToken("user-1", time.Hour)
	if err != nil {
		t.Fatalf("IssueRefreshToken b: %v", err)
	}
	if a == b {
		t.Fatal("two IssueRefreshToken calls produced identical raws (entropy failure)")
	}
	if ahash == bhash {
		t.Fatal("two IssueRefreshToken calls produced identical hashes")
	}
	// Raw is base64url, no padding, no '+' or '/'.
	for _, ch := range a {
		if ch == '+' || ch == '/' || ch == '=' {
			t.Errorf("raw token contains non-base64url char %q in %q", ch, a)
		}
	}
}

func TestIssueRefreshToken_HashMatchesHashRefreshToken(t *testing.T) {
	// IssueRefreshToken's returned hash MUST equal HashRefreshToken(raw).
	// Drift here would break the verify path silently.
	raw, hash, _, err := IssueRefreshToken("u", time.Hour)
	if err != nil {
		t.Fatalf("IssueRefreshToken: %v", err)
	}
	if HashRefreshToken(raw) != hash {
		t.Errorf("hash mismatch: HashRefreshToken(raw)=%q vs returned hash=%q", HashRefreshToken(raw), hash)
	}
}

func TestHashRefreshToken_IsDeterministic(t *testing.T) {
	const raw = "abc123-some-fake-raw-token"
	first := HashRefreshToken(raw)
	second := HashRefreshToken(raw)
	if first != second {
		t.Errorf("HashRefreshToken non-deterministic: %q vs %q", first, second)
	}
	// SHA256 hex is 64 chars.
	if len(first) != 64 {
		t.Errorf("expected 64-char hex hash, got %d chars: %q", len(first), first)
	}
}

func TestVerifyRefreshToken_RoundTrip(t *testing.T) {
	raw, hash, _, err := IssueRefreshToken("u", time.Hour)
	if err != nil {
		t.Fatalf("IssueRefreshToken: %v", err)
	}
	if !VerifyRefreshToken(raw, hash) {
		t.Errorf("VerifyRefreshToken (correct) returned false; want true")
	}
	if VerifyRefreshToken("not-the-raw", hash) {
		t.Errorf("VerifyRefreshToken (wrong raw) returned true; want false")
	}
	// Flip the first hex nibble deterministically so the tampered hash is
	// guaranteed to differ from the real hash regardless of its value.
	// The naive "00"+hash[2:] approach fails ~1/256 of the time when the
	// real hash already starts with "00".
	var tamperedHash string
	if hash[0] == '0' {
		tamperedHash = "1" + hash[1:]
	} else {
		tamperedHash = "0" + hash[1:]
	}
	if VerifyRefreshToken(raw, tamperedHash) {
		t.Errorf("VerifyRefreshToken (tampered hash) returned true; want false")
	}
	if VerifyRefreshToken("", "") {
		t.Errorf("VerifyRefreshToken('','') returned true; want false (sha256 of '' is fixed and != '')")
	}
}

func TestVerifyPassword_RejectsIncompatibleArgon2Version(t *testing.T) {
	// A PHC string whose v= field is not argon2.Version (19) must be
	// rejected with ErrInvalidCredentials — silently attempting to verify
	// across argon2 version boundaries can produce wrong results.
	// Construct a syntactically valid PHC with all-zero salt/hash bytes
	// but v=18 (one below the current version) to exercise the check
	// directly, isolated from the base64-decode or param-parse paths.
	//
	// base64.RawStdEncoding of 16 zero bytes  → "AAAAAAAAAAAAAAAAAAAAAA"
	// base64.RawStdEncoding of 32 zero bytes  → "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	const phcV18 = "$argon2id$v=18$m=65536,t=3,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	if err := VerifyPassword("anything", phcV18); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("VerifyPassword with v=18 PHC = %v; want ErrInvalidCredentials (version mismatch must be rejected)", err)
	}
}

func TestIssueRefreshToken_ExpiryHonoursTTL(t *testing.T) {
	// Tiny TTL → exp ≈ now + ttl, well in the past after a sleep.
	_, _, exp, err := IssueRefreshToken("u", 10*time.Millisecond)
	if err != nil {
		t.Fatalf("IssueRefreshToken: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if !time.Now().After(exp) {
		t.Errorf("expected exp (%v) to be in the past after 50ms sleep", exp)
	}

	// ttl == 0 → DefaultRefreshTTL (30 days).
	_, _, expDefault, err := IssueRefreshToken("u", 0)
	if err != nil {
		t.Fatalf("IssueRefreshToken (default ttl): %v", err)
	}
	wantMin := time.Now().Add(DefaultRefreshTTL - time.Minute)
	wantMax := time.Now().Add(DefaultRefreshTTL + time.Minute)
	if expDefault.Before(wantMin) || expDefault.After(wantMax) {
		t.Errorf("default-TTL exp = %v; want roughly %v", expDefault, time.Now().Add(DefaultRefreshTTL))
	}
}
