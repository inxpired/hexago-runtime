package auth

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// TestParseToken_RejectsInsecureSecret pins the property that ParseToken
// fails closed with ErrInsecureSecret when called with a secret shorter
// than HS256's 32-byte minimum — the same fail-loud guarantee SignToken
// makes. Symmetric guard: if SignToken refuses to mint, ParseToken must
// refuse to verify, otherwise a misconfigured caller (short secret on the
// verify side only) could silently accept tokens minted with a different
// secret and pass jwt.Parse's structural checks against an HS256-but-too-
// short key.
func TestParseToken_RejectsInsecureSecret(t *testing.T) {
	cases := [][]byte{
		nil,
		{},
		[]byte("short"),
		make([]byte, 31), // one byte under the HS256 minimum
	}
	// Mint a structurally valid token with a valid secret so that the
	// short-secret rejection is definitively the early-return guard,
	// not a downstream signature mismatch.
	good := []byte("01234567890123456789012345678901abcdef")
	tok, err := SignToken("u", good, time.Hour)
	if err != nil {
		t.Fatalf("SignToken (setup): %v", err)
	}
	for _, secret := range cases {
		if _, err := ParseToken(tok, secret); !errors.Is(err, ErrInsecureSecret) {
			t.Errorf("ParseToken(secret len=%d) = %v; want ErrInsecureSecret", len(secret), err)
		}
	}
}

// TestParseToken_RejectsNonHMACAlg pins the property that ParseToken's
// keyfunc rejects any non-HMAC signing method — most importantly the
// classic `alg=none` confused-deputy bypass. A malicious caller crafting
// an unsigned token MUST be rejected even though the structural shape
// (header.payload.signature) is otherwise valid. Returning ErrInvalidToken
// keeps the failure indistinguishable from any other parse failure (no
// information leak about why the token was rejected).
func TestParseToken_RejectsNonHMACAlg(t *testing.T) {
	secret := []byte("01234567890123456789012345678901abcdef")
	// Build a token with alg=none — the github.com/golang-jwt/jwt v5
	// library exposes SigningMethodNone explicitly so we can reproduce
	// the attack surface deterministically.
	claims := jwt.MapClaims{
		"sub": "u",
		"exp": time.Now().Add(time.Hour).Unix(),
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodNone, claims)
	signed, err := tok.SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatalf("setup: signing alg=none token: %v", err)
	}
	if _, err := ParseToken(signed, secret); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("ParseToken(alg=none) = %v; want ErrInvalidToken (confused-deputy bypass guard)", err)
	}
}

// TestParseToken_RejectsMissingSubject pins the property that a token
// whose claims lack a non-empty `sub` returns ErrMissingSubject. This is
// the discriminator between "the JWT is structurally valid and signature-
// correct" and "the JWT is usable as an identity assertion" — callers
// downstream rely on the returned subject as a non-empty user id.
func TestParseToken_RejectsMissingSubject(t *testing.T) {
	secret := []byte("01234567890123456789012345678901abcdef")
	for _, claims := range []jwt.MapClaims{
		// No `sub` at all.
		{"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()},
		// `sub` present but empty.
		{"sub": "", "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()},
		// `sub` present but non-string (number).
		{"sub": 42, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()},
	} {
		signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(secret)
		if err != nil {
			t.Fatalf("setup signing claims=%v: %v", claims, err)
		}
		if _, err := ParseToken(signed, secret); !errors.Is(err, ErrMissingSubject) {
			t.Errorf("ParseToken(claims=%v) = %v; want ErrMissingSubject", claims, err)
		}
	}
}

// TestSignToken_DefaultTTLOnZero pins the godoc-promised behavior that
// `ttl == 0` falls back to DefaultJWTTTL (24h). Callers depend on this
// for the "no override" path: omitting JWT_TTL_HOURS in the calling
// environment must produce a usable token, not a zero-TTL token that
// fails its own exp check on the next millisecond.
func TestSignToken_DefaultTTLOnZero(t *testing.T) {
	secret := []byte("01234567890123456789012345678901abcdef")
	before := time.Now()
	tokStr, err := SignToken("u", secret, 0)
	if err != nil {
		t.Fatalf("SignToken(ttl=0): %v", err)
	}
	// Decode without verifying signature — we only need to inspect exp.
	parser := jwt.NewParser()
	tok, _, err := parser.ParseUnverified(tokStr, jwt.MapClaims{})
	if err != nil {
		t.Fatalf("ParseUnverified: %v", err)
	}
	claims, ok := tok.Claims.(jwt.MapClaims)
	if !ok {
		t.Fatalf("claims type: %T", tok.Claims)
	}
	expF, ok := claims["exp"].(float64)
	if !ok {
		t.Fatalf("exp claim missing or not numeric: %v", claims["exp"])
	}
	exp := time.Unix(int64(expF), 0)
	// exp should be ~24h ± 60s after `before` (allow 1m skew for slow CI).
	wantMin := before.Add(DefaultJWTTTL - time.Minute)
	wantMax := before.Add(DefaultJWTTTL + time.Minute)
	if exp.Before(wantMin) || exp.After(wantMax) {
		t.Errorf("exp = %v; want roughly %v (DefaultJWTTTL=%v from before=%v)", exp, before.Add(DefaultJWTTTL), DefaultJWTTTL, before)
	}
	// Round-trip: the token also parses back successfully.
	sub, err := ParseToken(tokStr, secret)
	if err != nil {
		t.Fatalf("ParseToken(default-ttl): %v", err)
	}
	if sub != "u" {
		t.Errorf("sub = %q; want u", sub)
	}
}

// TestVerifyPassword_RejectsCorruptedHashField pins the property that a
// PHC string with a structurally valid salt segment but a corrupted
// hash segment (parts[5]) returns ErrInvalidCredentials — the second
// base64-decode branch (auth.go:124-127) that the existing
// TestVerifyPassword_RejectsCorruptedPHCFields cases skip because they
// fail earlier on parts[4] (salt).
//
// The two decode branches are independent error sources; a regression
// that masked only the parts[5] branch (e.g. swallowing the err under a
// short-circuit) would slip past the salt-corrupt cases but be caught
// here. Same fail-closed contract as the sibling test: callers must
// never see a raw base64 parse error leak.
func TestVerifyPassword_RejectsCorruptedHashField(t *testing.T) {
	cases := []struct {
		name string
		phc  string
	}{
		{
			// Valid salt (16 base64-decoded bytes), invalid hash chars.
			name: "valid-salt-invalid-hash",
			phc:  "$argon2id$v=19$m=65536,t=3,p=2$YWJjZGVmZ2hpamtsbW5vcA$!!!notbase64@@@",
		},
		{
			// Valid salt, hash with padding char ('=') — RawStdEncoding
			// rejects padding.
			name: "valid-salt-padded-hash",
			phc:  "$argon2id$v=19$m=65536,t=3,p=2$YWJjZGVmZ2hpamtsbW5vcA$YWJj==",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := VerifyPassword("anything", c.phc)
			if !errors.Is(err, ErrInvalidCredentials) {
				t.Errorf("VerifyPassword(%q) = %v; want ErrInvalidCredentials", c.phc, err)
			}
		})
	}
}

// TestVerifyPassword_RejectsCorruptedPHCFields pins the property that
// every malformed-PHC code path returns ErrInvalidCredentials — never a
// raw parse error. The package doc is explicit: callers must NEVER see
// "couldn't parse" leak, because that distinguishes "wrong password"
// from "corrupt record" and gives an attacker a side-channel for
// account enumeration / DB tampering detection.
//
// This test exercises the `parts[2]` (version) and `parts[3]` (cost
// params) sscanf-failure branches that the existing test suite skips
// — those branches are the visible coverage gap.
func TestVerifyPassword_RejectsCorruptedPHCFields(t *testing.T) {
	cases := []struct {
		name string
		phc  string
	}{
		{
			// parts[2] sscanf fails — version field is non-numeric.
			name: "non-numeric-version",
			phc:  "$argon2id$v=abc$m=65536,t=3,p=2$YWJjZGVmZ2hpamtsbW5vcA$YWJj",
		},
		{
			// parts[2] sscanf fails — wrong key on the version field.
			name: "wrong-version-key",
			phc:  "$argon2id$z=19$m=65536,t=3,p=2$YWJjZGVmZ2hpamtsbW5vcA$YWJj",
		},
		{
			// parts[3] sscanf fails — cost-params field is structurally wrong.
			name: "garbled-cost-params",
			phc:  "$argon2id$v=19$not-cost-params$YWJjZGVmZ2hpamtsbW5vcA$YWJj",
		},
		{
			// parts[3] sscanf fails — cost-params field is missing keys.
			name: "missing-parallelism",
			phc:  "$argon2id$v=19$m=65536,t=3$YWJjZGVmZ2hpamtsbW5vcA$YWJj",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := VerifyPassword("anything", c.phc)
			if !errors.Is(err, ErrInvalidCredentials) {
				t.Errorf("VerifyPassword(%q) = %v; want ErrInvalidCredentials (no parse-error leak)", c.phc, err)
			}
			// Belt-and-suspenders: the error string MUST NOT contain a
			// "sscanf"/"parse" hint that would distinguish the corrupt-
			// record path from the wrong-password path in logs.
			if err != nil && (strings.Contains(err.Error(), "sscanf") || strings.Contains(err.Error(), "parse")) {
				t.Errorf("error string %q leaks parser internals", err.Error())
			}
		})
	}
}
