package auth

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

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

// TestSignToken_RejectsEmptySubject guards #3864 (regression of #1794):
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

// TestParseToken_RejectsHS384AndHS512 is the regression test for issue #3274.
// ParseToken must accept ONLY HS256 tokens. HS384 and HS512 share the same
// *jwt.SigningMethodHMAC concrete type, so the previous family-type assertion
// accepted them when signed with the correct secret — violating the documented
// HS256-only contract that intersvcauth already pins via pointer
// identity (issue #2449). Both variants MUST now be rejected with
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
	// real hash already starts with "00" — see issue #750.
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
