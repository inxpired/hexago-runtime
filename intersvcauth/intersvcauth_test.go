package intersvcauth

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/inxpired/hexago-runtime/errcat"
)

// validKey is a fixed 32-byte test key — meets the MinKeyBytes
// requirement so constructor tests succeed. Production deployments
// generate their own random key per `INTERSVC_AUTH_KEY` env var; we
// pin a constant here so test output is deterministic.
var validKey = []byte("01234567890123456789012345678901") // exactly 32 bytes

// TestNewJWTSigner_RejectsShortKey pins the constructor's MinKeyBytes
// guard. A short key is fail-loud rejected; we never silently accept
// an insecure key.
func TestNewJWTSigner_RejectsShortKey(t *testing.T) {
	cases := [][]byte{
		nil,
		{},
		[]byte("short"),
		bytes.Repeat([]byte("x"), MinKeyBytes-1),
	}
	for _, k := range cases {
		_, err := NewJWTSigner(k)
		if !errors.Is(err, ErrInsecureKey) {
			t.Errorf("NewJWTSigner(len=%d): err=%v; want ErrInsecureKey", len(k), err)
		}
	}
}

// TestNewJWTVerifier_RejectsShortKey mirrors the signer's guard on
// the verifier side.
func TestNewJWTVerifier_RejectsShortKey(t *testing.T) {
	_, err := NewJWTVerifier([]byte("nope"))
	if !errors.Is(err, ErrInsecureKey) {
		t.Errorf("NewJWTVerifier(short key): err=%v; want ErrInsecureKey", err)
	}
}

// TestSignVerify_RoundTrip is the bedrock contract: a signed token
// verified against the same key returns the caller identity.
func TestSignVerify_RoundTrip(t *testing.T) {
	signer, err := NewJWTSigner(validKey)
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	verifier, err := NewJWTVerifier(validKey)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	tok, err := signer.Sign(context.Background(), "orders", "billing")
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if strings.Count(tok, ".") != 2 {
		t.Fatalf("expected 3-segment JWT (2 dots), got %q", tok)
	}

	caller, err := verifier.Verify(context.Background(), tok, "billing")
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if caller != "orders" {
		t.Errorf("Verify caller: got %q, want %q", caller, "orders")
	}
}

// TestSign_RejectsEmptyCallerOrCallee asserts the Signer rejects
// missing iss / aud — empty claim values would be silently insecure.
func TestSign_RejectsEmptyCallerOrCallee(t *testing.T) {
	signer, err := NewJWTSigner(validKey)
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	if _, err := signer.Sign(context.Background(), "", "billing"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("Sign(empty caller): err=%v; want ErrInvalidToken", err)
	}
	if _, err := signer.Sign(context.Background(), "orders", ""); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("Sign(empty callee): err=%v; want ErrInvalidToken", err)
	}
}

// TestSign_HonorsCtxCancel asserts the Signer respects ctx
// cancellation. Tokens minted in cancelled ctxs should never leak
// onto the wire.
func TestSign_HonorsCtxCancel(t *testing.T) {
	signer, err := NewJWTSigner(validKey)
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := signer.Sign(ctx, "orders", "billing"); !errors.Is(err, context.Canceled) {
		t.Errorf("Sign(cancelled ctx): err=%v; want context.Canceled", err)
	}
}

// TestVerify_RejectsWrongAudience is the load-bearing token-replay
// protection. A token minted for service A used to call service B is
// rejected — this is what makes the audience-bound design work.
func TestVerify_RejectsWrongAudience(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	verifier, _ := NewJWTVerifier(validKey)

	// Token minted for "billing" — a different service should reject.
	tok, _ := signer.Sign(context.Background(), "orders", "billing")

	_, err := verifier.Verify(context.Background(), tok, "shipping")
	if !errors.Is(err, ErrWrongAudience) {
		t.Errorf("Verify(wrong aud): err=%v; want ErrWrongAudience", err)
	}
}

// TestVerify_RejectsExpiredToken uses an injected clock to advance
// simulated time past the token's TTL; verification then returns
// ErrExpired.
func TestVerify_RejectsExpiredToken(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return now }

	signer, err := NewJWTSigner(validKey,
		WithSignerTTL(1*time.Minute),
		WithSignerClock(clock),
	)
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	verifier, err := NewJWTVerifier(validKey,
		WithVerifierClockSkew(0), // zero skew so we don't have to advance further
		WithVerifierClock(clock),
	)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	tok, err := signer.Sign(context.Background(), "orders", "billing")
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	// Verify within TTL — fine.
	if _, err := verifier.Verify(context.Background(), tok, "billing"); err != nil {
		t.Fatalf("Verify within TTL: %v", err)
	}

	// Advance past TTL.
	now = now.Add(2 * time.Minute)

	if _, err := verifier.Verify(context.Background(), tok, "billing"); !errors.Is(err, ErrExpired) {
		t.Errorf("Verify after TTL: err=%v; want ErrExpired", err)
	}
}

// TestVerify_TolerateClockSkew asserts that a token whose `exp` just
// passed is still accepted within the configured clock-skew window.
// Real deployments have NTP-synced clocks but sub-second drift exists;
// without skew tolerance, edge-of-window verifications would flap.
func TestVerify_TolerateClockSkew(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return now }

	signer, _ := NewJWTSigner(validKey,
		WithSignerTTL(1*time.Minute),
		WithSignerClock(clock),
	)
	verifier, _ := NewJWTVerifier(validKey,
		WithVerifierClockSkew(30*time.Second),
		WithVerifierClock(clock),
	)

	tok, _ := signer.Sign(context.Background(), "orders", "billing")

	// Advance to 75s — past the 60s TTL but within the 30s skew tolerance.
	// 60 + 30 = 90; 75 < 90 → still valid.
	now = now.Add(75 * time.Second)

	if _, err := verifier.Verify(context.Background(), tok, "billing"); err != nil {
		t.Errorf("Verify within clock-skew tolerance: err=%v; want nil", err)
	}

	// Advance to 91s — past TTL+skew. Now expired.
	now = time.Unix(1_700_000_000, 0).Add(91 * time.Second)
	if _, err := verifier.Verify(context.Background(), tok, "billing"); !errors.Is(err, ErrExpired) {
		t.Errorf("Verify past TTL+skew: err=%v; want ErrExpired", err)
	}
}

// ── nbf / iat temporal-claim validation (issue #3309) ─────────────────────────
//
// JWTSigner.mint() never emits `nbf` and always sets `iat = now()`, so these
// gates only bite validly-signed tokens crafted by EXTERNAL issuers. The design
// property under test: VerifyFull re-implements RFC 7519 §4.1.5 (nbf) and a
// forward-dated §4.1.6 (iat) guard against the injected clock with the same
// clock-skew tolerance as `exp` — a future activation window (nbf) or a
// future-dated issue time (iat) is NOT silently accepted.

// TestVerifyFull_RejectsFutureNbf pins that an `nbf` beyond the clock-skew
// window is rejected with ErrNotYetValid — the token names an activation
// instant that has not arrived.
func TestVerifyFull_RejectsFutureNbf(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return base }
	tok := buildRawJWT(t, validKey, map[string]any{
		"iss": "orders",
		"aud": "billing",
		"iat": base.Unix(),
		"exp": base.Add(5 * time.Minute).Unix(),
		"nbf": base.Add(60 * time.Second).Unix(), // 60s in the future
	})

	v, _ := NewJWTVerifier(validKey, WithVerifierClockSkew(0), WithVerifierClock(clock))
	_, err := v.VerifyFull(context.Background(), tok, "billing")
	if !errors.Is(err, ErrNotYetValid) {
		t.Errorf("VerifyFull(future nbf): err=%v; want ErrNotYetValid", err)
	}
}

// TestVerifyFull_NbfWithinClockSkew asserts an nbf that is only slightly in the
// future — inside the configured skew window — is accepted, mirroring the exp
// tolerance so edge-of-window verifications don't flap on sub-second drift.
func TestVerifyFull_NbfWithinClockSkew(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return base }
	tok := buildRawJWT(t, validKey, map[string]any{
		"iss": "orders",
		"aud": "billing",
		"iat": base.Unix(),
		"exp": base.Add(5 * time.Minute).Unix(),
		"nbf": base.Add(20 * time.Second).Unix(), // 20s future, inside 30s skew
	})

	v, _ := NewJWTVerifier(validKey, WithVerifierClockSkew(30*time.Second), WithVerifierClock(clock))
	c, err := v.VerifyFull(context.Background(), tok, "billing")
	if err != nil {
		t.Fatalf("VerifyFull(nbf within skew): err=%v; want nil", err)
	}
	if c.Caller != "orders" {
		t.Errorf("Caller=%q; want orders", c.Caller)
	}
}

// TestVerifyFull_PastNbfAccepted asserts a token whose activation window has
// already opened (nbf in the past) verifies normally.
func TestVerifyFull_PastNbfAccepted(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return base }
	tok := buildRawJWT(t, validKey, map[string]any{
		"iss": "orders",
		"aud": "billing",
		"iat": base.Add(-60 * time.Second).Unix(),
		"exp": base.Add(5 * time.Minute).Unix(),
		"nbf": base.Add(-30 * time.Second).Unix(), // already active
	})

	v, _ := NewJWTVerifier(validKey, WithVerifierClockSkew(0), WithVerifierClock(clock))
	if _, err := v.VerifyFull(context.Background(), tok, "billing"); err != nil {
		t.Errorf("VerifyFull(past nbf): err=%v; want nil", err)
	}
}

// TestVerifyFull_AbsentNbfAccepted pins backward compatibility: mint() never
// emits nbf, so a token without the claim must NOT be gated (an absent nbf is
// not a not-yet-valid condition).
func TestVerifyFull_AbsentNbfAccepted(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return base }
	tok := buildRawJWT(t, validKey, map[string]any{
		"iss": "orders",
		"aud": "billing",
		"iat": base.Unix(),
		"exp": base.Add(5 * time.Minute).Unix(),
		// no nbf
	})

	v, _ := NewJWTVerifier(validKey, WithVerifierClockSkew(0), WithVerifierClock(clock))
	if _, err := v.VerifyFull(context.Background(), tok, "billing"); err != nil {
		t.Errorf("VerifyFull(absent nbf): err=%v; want nil", err)
	}
}

// TestVerifyFull_NonNumericNbf drives the malformed-claim path: a non-numeric
// nbf is rejected as ErrInvalidToken (consistent with the exp handling).
func TestVerifyFull_NonNumericNbf(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return base }
	tok := buildRawJWT(t, validKey, map[string]any{
		"iss": "orders",
		"aud": "billing",
		"iat": base.Unix(),
		"exp": base.Add(5 * time.Minute).Unix(),
		"nbf": "not-a-timestamp",
	})

	v, _ := NewJWTVerifier(validKey, WithVerifierClockSkew(0), WithVerifierClock(clock))
	if _, err := v.VerifyFull(context.Background(), tok, "billing"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("VerifyFull(non-numeric nbf): err=%v; want ErrInvalidToken", err)
	}
}

// TestVerifyFull_RejectsFutureIat pins that a token issued meaningfully in the
// future (iat beyond the skew window) is rejected as ErrInvalidToken — a
// forward-dated issue time signals a clock-skewed / manipulated signer.
func TestVerifyFull_RejectsFutureIat(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return base }
	tok := buildRawJWT(t, validKey, map[string]any{
		"iss": "orders",
		"aud": "billing",
		"iat": base.Add(1 * time.Hour).Unix(), // issued 1h in the future
		"exp": base.Add(5 * time.Minute).Unix(),
	})

	v, _ := NewJWTVerifier(validKey, WithVerifierClockSkew(0), WithVerifierClock(clock))
	if _, err := v.VerifyFull(context.Background(), tok, "billing"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("VerifyFull(future iat): err=%v; want ErrInvalidToken", err)
	}
}

// TestVerifyFull_IatWithinClockSkew asserts a marginally-future iat inside the
// skew window is tolerated (NTP sub-second drift, not manipulation).
func TestVerifyFull_IatWithinClockSkew(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return base }
	tok := buildRawJWT(t, validKey, map[string]any{
		"iss": "orders",
		"aud": "billing",
		"iat": base.Add(20 * time.Second).Unix(), // 20s future, inside 30s skew
		"exp": base.Add(5 * time.Minute).Unix(),
	})

	v, _ := NewJWTVerifier(validKey, WithVerifierClockSkew(30*time.Second), WithVerifierClock(clock))
	if _, err := v.VerifyFull(context.Background(), tok, "billing"); err != nil {
		t.Errorf("VerifyFull(iat within skew): err=%v; want nil", err)
	}
}

// TestVerifyFull_NonNumericIat drives the malformed-claim path for iat.
func TestVerifyFull_NonNumericIat(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return base }
	tok := buildRawJWT(t, validKey, map[string]any{
		"iss": "orders",
		"aud": "billing",
		"iat": "not-a-timestamp",
		"exp": base.Add(5 * time.Minute).Unix(),
	})

	v, _ := NewJWTVerifier(validKey, WithVerifierClockSkew(0), WithVerifierClock(clock))
	if _, err := v.VerifyFull(context.Background(), tok, "billing"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("VerifyFull(non-numeric iat): err=%v; want ErrInvalidToken", err)
	}
}

// TestVerify_RejectsTamperedSignature is the integrity guarantee.
// We replace the entire signature segment with a freshly-generated
// random base64url blob — guaranteed to mismatch the HMAC. This
// avoids the issue #342 trap (last-char-flip in unpadded base64url
// can be a no-op when the flipped char and its replacement decode to
// the same byte after the final padding bits).
func TestVerify_RejectsTamperedSignature(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	verifier, _ := NewJWTVerifier(validKey)

	tok, err := signer.Sign(context.Background(), "orders", "billing")
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	// JWT format: header.payload.signature. Replace the signature
	// segment wholesale with random bytes — guaranteed mismatch.
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("expected 3-segment JWT, got %d", len(parts))
	}

	garbage := make([]byte, 32)
	if _, err := rand.Read(garbage); err != nil {
		t.Fatalf("rand: %v", err)
	}
	parts[2] = base64.RawURLEncoding.EncodeToString(garbage)
	tampered := strings.Join(parts, ".")

	if _, err := verifier.Verify(context.Background(), tampered, "billing"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("Verify(tampered sig): err=%v; want ErrInvalidToken", err)
	}
}

// TestVerify_RejectsTamperedPayload uses middle-byte flip on the
// PAYLOAD segment (the part the HMAC covers along with the header).
// Any byte change there invalidates the signature deterministically.
// This is the issue-#342-safe alternative — middle-byte flips on
// JSON content always change the underlying byte, unlike unpadded
// base64url last-char flips.
func TestVerify_RejectsTamperedPayload(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	verifier, _ := NewJWTVerifier(validKey)

	tok, err := signer.Sign(context.Background(), "orders", "billing")
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("expected 3-segment JWT, got %d", len(parts))
	}

	// Flip a byte in the MIDDLE of the payload segment. Avoids any
	// last-char-flip aliasing in unpadded base64url.
	payload := []byte(parts[1])
	if len(payload) < 4 {
		t.Fatalf("payload too short to tamper: %d", len(payload))
	}
	mid := len(payload) / 2
	if payload[mid] == 'A' {
		payload[mid] = 'B'
	} else {
		payload[mid] = 'A'
	}
	parts[1] = string(payload)
	tampered := strings.Join(parts, ".")

	if _, err := verifier.Verify(context.Background(), tampered, "billing"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("Verify(tampered payload): err=%v; want ErrInvalidToken", err)
	}
}

// TestVerify_RejectsBadFormat covers the malformed-token paths: not
// three segments, garbage bytes, empty string. All collapse to
// ErrInvalidToken.
func TestVerify_RejectsBadFormat(t *testing.T) {
	verifier, _ := NewJWTVerifier(validKey)

	cases := []struct {
		name  string
		token string
	}{
		{"empty", ""},
		{"not-jwt", "not.a.token.at.all"},
		{"two-segments", "header.payload"},
		{"one-segment", "headeronly"},
		{"random-bytes", "asdfasdf"},
		{"only-dots", "..."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := verifier.Verify(context.Background(), tc.token, "billing")
			if !errors.Is(err, ErrInvalidToken) {
				t.Errorf("Verify(%q): err=%v; want ErrInvalidToken", tc.token, err)
			}
		})
	}
}

// TestVerify_RejectsEmptyCallee asserts the verifier guards against
// callers that don't know their own service name. Returning
// ErrInvalidToken (not silently accepting) prevents an aud-claim
// bypass.
func TestVerify_RejectsEmptyCallee(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	verifier, _ := NewJWTVerifier(validKey)
	tok, _ := signer.Sign(context.Background(), "orders", "billing")

	if _, err := verifier.Verify(context.Background(), tok, ""); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("Verify(empty callee): err=%v; want ErrInvalidToken", err)
	}
}

// TestVerify_HonorsCtxCancel mirrors the signer's ctx-cancel test on
// the verify side.
func TestVerify_HonorsCtxCancel(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	verifier, _ := NewJWTVerifier(validKey)
	tok, _ := signer.Sign(context.Background(), "orders", "billing")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := verifier.Verify(ctx, tok, "billing"); !errors.Is(err, context.Canceled) {
		t.Errorf("Verify(cancelled ctx): err=%v; want context.Canceled", err)
	}
}

// TestVerify_AllowedIssuers_Reject asserts the issuer allow-list
// rejects unlisted issuers with ErrUnknownIssuer.
func TestVerify_AllowedIssuers_Reject(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	verifier, _ := NewJWTVerifier(validKey,
		WithAllowedIssuers("orders", "shipping"),
	)
	tok, _ := signer.Sign(context.Background(), "billing", "audit")

	_, err := verifier.Verify(context.Background(), tok, "audit")
	if !errors.Is(err, ErrUnknownIssuer) {
		t.Errorf("Verify(unlisted iss): err=%v; want ErrUnknownIssuer", err)
	}
}

// TestVerify_AllowedIssuers_Accept asserts a listed issuer passes.
func TestVerify_AllowedIssuers_Accept(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	verifier, _ := NewJWTVerifier(validKey,
		WithAllowedIssuers("orders", "shipping"),
	)
	tok, _ := signer.Sign(context.Background(), "orders", "audit")

	caller, err := verifier.Verify(context.Background(), tok, "audit")
	if err != nil {
		t.Fatalf("Verify(listed iss): %v", err)
	}
	if caller != "orders" {
		t.Errorf("caller: got %q, want %q", caller, "orders")
	}
}

// TestVerify_AllowedIssuers_NoOpWhenEmpty asserts that calling
// WithAllowedIssuers() with no args (or all-empty strings) leaves the
// verifier in its default open-list mode (any non-empty iss passes).
func TestVerify_AllowedIssuers_NoOpWhenEmpty(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	verifier, _ := NewJWTVerifier(validKey, WithAllowedIssuers())
	tok, _ := signer.Sign(context.Background(), "any-service", "audit")
	if _, err := verifier.Verify(context.Background(), tok, "audit"); err != nil {
		t.Errorf("Verify with empty allow-list: %v; want nil (open-list)", err)
	}
}

// TestVerify_DifferentKeysRejected asserts the key-pinning property:
// signer and verifier must share the SAME HMAC key. A token signed
// with one key, verified with a different key, is ErrInvalidToken.
func TestVerify_DifferentKeysRejected(t *testing.T) {
	keyA := bytes.Repeat([]byte("A"), 32)
	keyB := bytes.Repeat([]byte("B"), 32)

	signer, _ := NewJWTSigner(keyA)
	verifier, _ := NewJWTVerifier(keyB)

	tok, _ := signer.Sign(context.Background(), "orders", "billing")
	if _, err := verifier.Verify(context.Background(), tok, "billing"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("Verify(different key): err=%v; want ErrInvalidToken", err)
	}
}

// TestSentinels_CategoryMapping pins the transport-mapping contract for
// all five sentinels. The four auth-failure sentinels carry
// errcat.Unauthorized so httperr / grpcerr translate them to 401 /
// codes.Unauthenticated. ErrInsecureKey carries errcat.Internal because
// it represents server-side misconfig, not a client-auth failure.
//
// Supersedes the previously incorrect TestSentinels_AreBadRequestCategorized
// which wrongly asserted errcat.BadRequest for all five (issues #2016, #2019).
func TestSentinels_CategoryMapping(t *testing.T) {
	type wantCase struct {
		name string
		err  error
		want errcat.Category
	}
	cases := []wantCase{
		{"ErrInvalidToken", ErrInvalidToken, errcat.Unauthorized},
		{"ErrExpired", ErrExpired, errcat.Unauthorized},
		{"ErrNotYetValid", ErrNotYetValid, errcat.Unauthorized},
		{"ErrWrongAudience", ErrWrongAudience, errcat.Unauthorized},
		{"ErrUnknownIssuer", ErrUnknownIssuer, errcat.Unauthorized},
		{"ErrInsecureKey", ErrInsecureKey, errcat.Internal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := errcat.CategoryOf(tc.err); got != tc.want {
				t.Errorf("%s category: got %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

// TestInterfaceContracts is the compile-time pin: JWTSigner satisfies
// Signer, JWTVerifier satisfies Verifier. Future API tweaks that
// silently break these contracts surface here.
var (
	_ Signer   = (*JWTSigner)(nil)
	_ Verifier = (*JWTVerifier)(nil)
)

// TestInterfaceContracts_TenantSigner pins that JWTSigner satisfies
// the internal tenantSigner interface so the transport adapters can
// use per-call tenant ID propagation without a public API change.
var _ tenantSigner = (*JWTSigner)(nil)

// TestWithSignerTTL_IgnoresNonPositive asserts the WithSignerTTL
// option only accepts positive durations. Zero / negative falls back
// to DefaultTokenTTL — the safer default.
func TestWithSignerTTL_IgnoresNonPositive(t *testing.T) {
	signer, err := NewJWTSigner(validKey, WithSignerTTL(0))
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	if signer.ttl != DefaultTokenTTL {
		t.Errorf("ttl after WithSignerTTL(0): got %v, want %v", signer.ttl, DefaultTokenTTL)
	}

	signer2, _ := NewJWTSigner(validKey, WithSignerTTL(-1*time.Hour))
	if signer2.ttl != DefaultTokenTTL {
		t.Errorf("ttl after WithSignerTTL(-1h): got %v, want %v", signer2.ttl, DefaultTokenTTL)
	}
}

// TestWithVerifierClockSkew_ClampsNegative asserts negative skew is
// clamped to zero.
func TestWithVerifierClockSkew_ClampsNegative(t *testing.T) {
	v, _ := NewJWTVerifier(validKey, WithVerifierClockSkew(-1*time.Hour))
	if v.clockSkew != 0 {
		t.Errorf("clockSkew after negative input: got %v, want 0", v.clockSkew)
	}
}

// TestSign_IssuesUniqueJTIs is the future-revocation hook: each
// minted token MUST carry a fresh `jti`. Without uniqueness, a
// future revocation list keyed on jti can't distinguish replays.
func TestSign_IssuesUniqueJTIs(t *testing.T) {
	signer, _ := NewJWTSigner(validKey)
	tok1, _ := signer.Sign(context.Background(), "orders", "billing")
	tok2, _ := signer.Sign(context.Background(), "orders", "billing")
	if tok1 == tok2 {
		t.Errorf("two consecutive Sign() calls produced identical tokens; jti uniqueness broken")
	}
}

// ── Key-rotation tests (issue #578) ─────────────────────────────

// oldKey and newKey are two distinct 32-byte HMAC keys used to exercise
// the zero-downtime key rotation path. They MUST differ to ensure we're
// actually testing fallback behaviour and not a no-op.
var (
	oldKey = bytes.Repeat([]byte("O"), 32) // "old" deployment key
	newKey = bytes.Repeat([]byte("N"), 32) // "new" deployment key after rotation
)

// TestB17_MultiKeyVerifier_AcceptsOldKey is the core rotation contract:
// during the transition window, a token signed with the OLD key should
// be accepted by a verifier whose primary key is the NEW key but whose
// fallback list includes the OLD key.
func TestB17_MultiKeyVerifier_AcceptsOldKey(t *testing.T) {
	// signer still using old key (not yet redeployed)
	signerOld, err := NewJWTSigner(oldKey)
	if err != nil {
		t.Fatalf("NewJWTSigner(oldKey): %v", err)
	}
	// verifier already upgraded to new primary + old fallback
	verifier, err := NewJWTVerifier(newKey, WithVerifierFallbackKeys(oldKey))
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	tok, err := signerOld.Sign(context.Background(), "auth", "billing")
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	caller, err := verifier.Verify(context.Background(), tok, "billing")
	if err != nil {
		t.Errorf("Verify(old-key token, fallback present): got %v, want nil", err)
	}
	if caller != "auth" {
		t.Errorf("caller: got %q, want %q", caller, "auth")
	}
}

// TestB17_MultiKeyVerifier_AcceptsNewKey asserts the primary key still
// works after adding a fallback (regression: fallback logic must not
// break the happy path).
func TestB17_MultiKeyVerifier_AcceptsNewKey(t *testing.T) {
	signerNew, err := NewJWTSigner(newKey)
	if err != nil {
		t.Fatalf("NewJWTSigner(newKey): %v", err)
	}
	verifier, err := NewJWTVerifier(newKey, WithVerifierFallbackKeys(oldKey))
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	tok, err := signerNew.Sign(context.Background(), "auth", "billing")
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	caller, err := verifier.Verify(context.Background(), tok, "billing")
	if err != nil {
		t.Errorf("Verify(new-key token): got %v, want nil", err)
	}
	if caller != "auth" {
		t.Errorf("caller: got %q, want %q", caller, "auth")
	}
}

// TestB17_MultiKeyVerifier_RejectsUnknownKey asserts that a token signed
// with a third key (neither primary nor any fallback) is still rejected.
// The fallback list must NOT become a bypass for arbitrary keys.
func TestB17_MultiKeyVerifier_RejectsUnknownKey(t *testing.T) {
	unknownKey := bytes.Repeat([]byte("X"), 32)
	signerUnknown, err := NewJWTSigner(unknownKey)
	if err != nil {
		t.Fatalf("NewJWTSigner(unknownKey): %v", err)
	}
	// verifier knows only newKey + oldKey — not unknownKey
	verifier, err := NewJWTVerifier(newKey, WithVerifierFallbackKeys(oldKey))
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	tok, err := signerUnknown.Sign(context.Background(), "auth", "billing")
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	if _, err := verifier.Verify(context.Background(), tok, "billing"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("Verify(unknown-key token): got %v, want ErrInvalidToken", err)
	}
}

// TestB17_MultiKeyVerifier_AudienceStillEnforced asserts that the
// audience check still runs even when the fallback key is the one that
// validates the signature. The fallback path must not bypass aud checks.
func TestB17_MultiKeyVerifier_AudienceStillEnforced(t *testing.T) {
	signerOld, err := NewJWTSigner(oldKey)
	if err != nil {
		t.Fatalf("NewJWTSigner(oldKey): %v", err)
	}
	verifier, err := NewJWTVerifier(newKey, WithVerifierFallbackKeys(oldKey))
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	// Token minted for "billing" — presenter claims to call "shipping"
	tok, err := signerOld.Sign(context.Background(), "auth", "billing")
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	if _, err := verifier.Verify(context.Background(), tok, "shipping"); !errors.Is(err, ErrWrongAudience) {
		t.Errorf("Verify(fallback key, wrong aud): got %v, want ErrWrongAudience", err)
	}
}

// TestB17_MultiKeyVerifier_ExpiryStillEnforced asserts that expiry
// checking still runs after fallback-key signature validation.
func TestB17_MultiKeyVerifier_ExpiryStillEnforced(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return now }

	signerOld, err := NewJWTSigner(oldKey,
		WithSignerTTL(1*time.Minute),
		WithSignerClock(clock),
	)
	if err != nil {
		t.Fatalf("NewJWTSigner(oldKey): %v", err)
	}
	verifier, err := NewJWTVerifier(newKey,
		WithVerifierFallbackKeys(oldKey),
		WithVerifierClockSkew(0),
		WithVerifierClock(clock),
	)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	tok, err := signerOld.Sign(context.Background(), "auth", "billing")
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	// Within TTL — should pass even via fallback key.
	if _, err := verifier.Verify(context.Background(), tok, "billing"); err != nil {
		t.Errorf("Verify(within TTL, fallback key): got %v, want nil", err)
	}

	// Advance past TTL — should now expire.
	now = now.Add(2 * time.Minute)
	if _, err := verifier.Verify(context.Background(), tok, "billing"); !errors.Is(err, ErrExpired) {
		t.Errorf("Verify(expired, fallback key): got %v, want ErrExpired", err)
	}
}

// TestB17_WithVerifierFallbackKeys_IgnoresShortKeys asserts the option
// silently drops fallback keys shorter than MinKeyBytes (they can't
// have been used to sign valid tokens anyway) rather than error-ing at
// construction time.
func TestB17_WithVerifierFallbackKeys_IgnoresShortKeys(t *testing.T) {
	shortKey := []byte("tooshort") // < MinKeyBytes
	// Should not panic or error — the short key is silently dropped.
	verifier, err := NewJWTVerifier(newKey, WithVerifierFallbackKeys(shortKey))
	if err != nil {
		t.Fatalf("NewJWTVerifier with short fallback: %v", err)
	}
	if len(verifier.fallbackKeys) != 0 {
		t.Errorf("fallbackKeys: got %d, want 0 (short key should be dropped)", len(verifier.fallbackKeys))
	}
}

// ── Tenant ID propagation tests (issue #588) ─────────────────────────────────

// TestSigner_WithTenantID_EmitsClaim verifies that a token minted
// with [WithTenantID] carries the `tenant_id` claim. We decode the
// token via [JWTVerifier.VerifyFull] and assert the field is present
// and matches what was passed to [WithTenantID].
func TestSigner_WithTenantID_EmitsClaim(t *testing.T) {
	signer, err := NewJWTSigner(validKey, WithTenantID("acme-corp"))
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	verifier, err := NewJWTVerifier(validKey)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	tok, err := signer.Sign(context.Background(), "orders", "billing")
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	claims, err := verifier.VerifyFull(context.Background(), tok, "billing")
	if err != nil {
		t.Fatalf("VerifyFull: %v", err)
	}
	if claims.TenantID != "acme-corp" {
		t.Errorf("TenantID: got %q, want %q", claims.TenantID, "acme-corp")
	}
	if claims.Caller != "orders" {
		t.Errorf("Caller: got %q, want %q", claims.Caller, "orders")
	}
}

// TestVerifier_ExposesTenantID checks that VerifyFull surfaces the
// tenant_id claim from a token while standard Verify still returns
// only the caller string. Also covers the empty-tenant-id (no
// WithTenantID) path: both methods succeed and TenantID is "".
func TestVerifier_ExposesTenantID(t *testing.T) {
	t.Run("with tenant id", func(t *testing.T) {
		signer, _ := NewJWTSigner(validKey, WithTenantID("tenant-42"))
		verifier, _ := NewJWTVerifier(validKey)

		tok, _ := signer.Sign(context.Background(), "svc-a", "svc-b")

		claims, err := verifier.VerifyFull(context.Background(), tok, "svc-b")
		if err != nil {
			t.Fatalf("VerifyFull: %v", err)
		}
		if claims.TenantID != "tenant-42" {
			t.Errorf("TenantID: got %q, want %q", claims.TenantID, "tenant-42")
		}

		// Verify (no claims) still works and returns the caller.
		caller, err := verifier.Verify(context.Background(), tok, "svc-b")
		if err != nil {
			t.Fatalf("Verify: %v", err)
		}
		if caller != "svc-a" {
			t.Errorf("caller: got %q, want %q", caller, "svc-a")
		}
	})

	t.Run("without tenant id", func(t *testing.T) {
		signer, _ := NewJWTSigner(validKey) // no WithTenantID
		verifier, _ := NewJWTVerifier(validKey)

		tok, _ := signer.Sign(context.Background(), "svc-a", "svc-b")

		claims, err := verifier.VerifyFull(context.Background(), tok, "svc-b")
		if err != nil {
			t.Fatalf("VerifyFull (no tenant): %v", err)
		}
		if claims.TenantID != "" {
			t.Errorf("TenantID (no claim): got %q, want empty string", claims.TenantID)
		}
	})
}

// TestTenantFromContext_ReturnsTenantWhenSet checks the full pipeline:
// token minted with tenant ID → HTTP middleware stamps ctx → handler
// reads it back via TenantFromContext. Exercises withClaims + context
// key path end-to-end.
func TestTenantFromContext_ReturnsTenantWhenSet(t *testing.T) {
	ctx := context.Background()
	c := JWTClaims{Caller: "orders", TenantID: "org-99"}
	ctx = withClaims(ctx, c)

	if got := TenantFromContext(ctx); got != "org-99" {
		t.Errorf("TenantFromContext: got %q, want %q", got, "org-99")
	}
	if got := CallerFromContext(ctx); got != "orders" {
		t.Errorf("CallerFromContext after withClaims: got %q, want %q", got, "orders")
	}
}

// TestTenantFromContext_EmptyWhenAbsent verifies that TenantFromContext
// returns "" and does NOT panic when no tenant ID is in the context.
// Covers three cases: fresh background ctx, a ctx that has a caller
// but no tenant (plain Verifier path), and a ctx populated by
// withClaims with an empty TenantID.
func TestTenantFromContext_EmptyWhenAbsent(t *testing.T) {
	t.Run("fresh context", func(t *testing.T) {
		if got := TenantFromContext(context.Background()); got != "" {
			t.Errorf("TenantFromContext(fresh): got %q, want empty string", got)
		}
	})

	t.Run("caller set but no tenant", func(t *testing.T) {
		ctx := context.WithValue(context.Background(), callerCtxKey{}, "orders")
		if got := TenantFromContext(ctx); got != "" {
			t.Errorf("TenantFromContext(caller only): got %q, want empty string", got)
		}
	})

	t.Run("withClaims empty tenant id", func(t *testing.T) {
		ctx := withClaims(context.Background(), JWTClaims{Caller: "orders", TenantID: ""})
		if got := TenantFromContext(ctx); got != "" {
			t.Errorf("TenantFromContext(empty TenantID): got %q, want empty string", got)
		}
	})
}

// TestB17_MultiKeyVerifier_MultipleOldKeys covers the multi-step
// rotation scenario: two successive old keys both accepted during an
// extended rotation window.
func TestB17_MultiKeyVerifier_MultipleOldKeys(t *testing.T) {
	olderKey := bytes.Repeat([]byte("A"), 32)
	olderSigner, err := NewJWTSigner(olderKey)
	if err != nil {
		t.Fatalf("NewJWTSigner(olderKey): %v", err)
	}
	oldSigner, err := NewJWTSigner(oldKey)
	if err != nil {
		t.Fatalf("NewJWTSigner(oldKey): %v", err)
	}

	// verifier: primary = newKey, fallbacks = [oldKey, olderKey]
	verifier, err := NewJWTVerifier(newKey,
		WithVerifierFallbackKeys(oldKey, olderKey),
	)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	for _, tc := range []struct {
		name   string
		signer Signer
	}{
		{"older-key-signed", olderSigner},
		{"old-key-signed", oldSigner},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tok, _ := tc.signer.Sign(context.Background(), "auth", "billing")
			caller, err := verifier.Verify(context.Background(), tok, "billing")
			if err != nil {
				t.Errorf("Verify(%s): got %v, want nil", tc.name, err)
			}
			if caller != "auth" {
				t.Errorf("caller: got %q, want auth", caller)
			}
		})
	}
}

// ── Per-call tenant ID tests ───────────────────────────

// TestSignWithTenantID_PerCallOverride verifies that SignWithTenantID
// embeds the per-call tenant ID into the minted token, overriding any
// signer-level WithTenantID value.
func TestSignWithTenantID_PerCallOverride(t *testing.T) {
	// Signer has a signer-level tenant "global-tenant"
	signer, err := NewJWTSigner(validKey, WithTenantID("global-tenant"))
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	verifier, err := NewJWTVerifier(validKey)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	// SignWithTenantID overrides signer-level with per-call value.
	tok, err := signer.SignWithTenantID(context.Background(), "auth", "billing", "request-tenant")
	if err != nil {
		t.Fatalf("SignWithTenantID: %v", err)
	}
	claims, err := verifier.VerifyFull(context.Background(), tok, "billing")
	if err != nil {
		t.Fatalf("VerifyFull: %v", err)
	}
	if claims.TenantID != "request-tenant" {
		t.Errorf("TenantID: got %q, want %q", claims.TenantID, "request-tenant")
	}
	if claims.Caller != "auth" {
		t.Errorf("Caller: got %q, want %q", claims.Caller, "auth")
	}
}

// TestSignWithTenantID_EmptyOmitsClaim verifies that passing "" as
// the per-call tenant ID omits the claim entirely — even when the
// signer has a non-empty signer-level WithTenantID.
func TestSignWithTenantID_EmptyOmitsClaim(t *testing.T) {
	signer, err := NewJWTSigner(validKey, WithTenantID("global-tenant"))
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	verifier, err := NewJWTVerifier(validKey)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	// Explicitly passing "" omits the claim.
	tok, err := signer.SignWithTenantID(context.Background(), "auth", "billing", "")
	if err != nil {
		t.Fatalf("SignWithTenantID(empty): %v", err)
	}
	claims, err := verifier.VerifyFull(context.Background(), tok, "billing")
	if err != nil {
		t.Fatalf("VerifyFull: %v", err)
	}
	if claims.TenantID != "" {
		t.Errorf("TenantID: got %q, want empty (claim should be omitted)", claims.TenantID)
	}
}

// TestSign_UnchangedWhenNoSignWithTenantID asserts backward compatibility:
// Sign() still uses the signer-level WithTenantID and is unaffected
// by the new SignWithTenantID method.
func TestSign_UnchangedWhenNoSignWithTenantID(t *testing.T) {
	signer, err := NewJWTSigner(validKey, WithTenantID("signer-level"))
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	verifier, err := NewJWTVerifier(validKey)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	// Plain Sign() still uses signer-level tenant ID.
	tok, err := signer.Sign(context.Background(), "auth", "billing")
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	claims, err := verifier.VerifyFull(context.Background(), tok, "billing")
	if err != nil {
		t.Fatalf("VerifyFull: %v", err)
	}
	if claims.TenantID != "signer-level" {
		t.Errorf("TenantID: got %q, want %q", claims.TenantID, "signer-level")
	}
}

// ── TenantFromContextOK tests (issue #656) ───────────────────────────────────

// TestTenantFromContextOK_AbsentReturnsFalse asserts that when no
// tenant claim has been stamped into the context (middleware didn't
// run, or the JWT had no tenant_id claim), TenantFromContextOK returns
// ("", false). This distinguishes "absent" from "present-but-empty".
func TestTenantFromContextOK_AbsentReturnsFalse(t *testing.T) {
	v, ok := TenantFromContextOK(context.Background())
	if ok {
		t.Errorf("TenantFromContextOK(fresh ctx): ok=%v, want false", ok)
	}
	if v != "" {
		t.Errorf("TenantFromContextOK(fresh ctx): value=%q, want empty string", v)
	}
}

// TestTenantFromContextOK_EmptyTenantIDInClaimsReturnsFalse asserts
// that withClaims with TenantID=="" does NOT stamp the tenant context
// key — and TenantFromContextOK therefore returns ("", false). This
// mirrors the signer-side behavior: JWTSigner omits the tenant_id claim
// from the JWT payload when the tenant ID is empty. The context key is
// analogously absent so that ok==false reliably means "no tenant claim
// was in the JWT". See the withClaims docstring for rationale.
func TestTenantFromContextOK_EmptyTenantIDInClaimsReturnsFalse(t *testing.T) {
	ctx := withClaims(context.Background(), JWTClaims{Caller: "orders", TenantID: ""})
	v, ok := TenantFromContextOK(ctx)
	if ok {
		t.Errorf("TenantFromContextOK(withClaims, empty TenantID): ok=%v, want false (key not stamped)", ok)
	}
	if v != "" {
		t.Errorf("TenantFromContextOK(withClaims, empty TenantID): value=%q, want empty string", v)
	}
}

// TestTenantFromContextOK_NonEmptyClaimReturnsTrueValue asserts the
// happy path: a non-empty tenant_id claim is returned with ok=true and
// the correct value.
func TestTenantFromContextOK_NonEmptyClaimReturnsTrueValue(t *testing.T) {
	ctx := withClaims(context.Background(), JWTClaims{Caller: "auth", TenantID: "acme-corp"})
	v, ok := TenantFromContextOK(ctx)
	if !ok {
		t.Errorf("TenantFromContextOK(non-empty TenantID): ok=%v, want true", ok)
	}
	if v != "acme-corp" {
		t.Errorf("TenantFromContextOK: value=%q, want %q", v, "acme-corp")
	}
}

// TestTenantFromContext_BackwardCompatWithOK verifies that the existing
// TenantFromContext wrapper still returns the correct value through the
// new TenantFromContextOK implementation. Regression pin for #656.
func TestTenantFromContext_BackwardCompatWithOK(t *testing.T) {
	t.Run("absent", func(t *testing.T) {
		if got := TenantFromContext(context.Background()); got != "" {
			t.Errorf("TenantFromContext(absent): got %q, want empty", got)
		}
	})
	t.Run("empty-claim", func(t *testing.T) {
		ctx := withClaims(context.Background(), JWTClaims{TenantID: ""})
		if got := TenantFromContext(ctx); got != "" {
			t.Errorf("TenantFromContext(empty claim): got %q, want empty", got)
		}
	})
	t.Run("non-empty-claim", func(t *testing.T) {
		ctx := withClaims(context.Background(), JWTClaims{TenantID: "org-77"})
		if got := TenantFromContext(ctx); got != "org-77" {
			t.Errorf("TenantFromContext(non-empty claim): got %q, want %q", got, "org-77")
		}
	})
}

// TestSignWithTenantID_RejectsEmptyCallerOrCallee asserts that the
// same caller/callee guards apply to SignWithTenantID as to Sign.
func TestSignWithTenantID_RejectsEmptyCallerOrCallee(t *testing.T) {
	signer, err := NewJWTSigner(validKey)
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	if _, err := signer.SignWithTenantID(context.Background(), "", "billing", "t1"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("SignWithTenantID(empty caller): err=%v; want ErrInvalidToken", err)
	}
	if _, err := signer.SignWithTenantID(context.Background(), "auth", "", "t1"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("SignWithTenantID(empty callee): err=%v; want ErrInvalidToken", err)
	}
}

// ── Algorithm-pinning tests (issue #2449) ────────────────────────────────────

// TestVerify_RejectsHS384Token_2449 is the regression test for issue #2449.
// The verifier must accept ONLY HS256 tokens. A token crafted with HS384
// (another HMAC variant sharing the same *jwt.SigningMethodHMAC concrete type)
// MUST be rejected even when signed with the correct key.
//
// Before the fix: t.Method.(*jwt.SigningMethodHMAC) is a family-type assertion
// that matches HS256, HS384, and HS512 alike — an HS384 token signed with the
// correct key would be accepted, violating the HS256-only contract.
//
// After the fix: the keyfunc checks t.Method == jwt.SigningMethodHS256, so only
// genuine HS256 tokens pass signature validation.
func TestVerify_RejectsHS384Token_2449(t *testing.T) {
	now := time.Now()
	claims := jwt.MapClaims{
		"iss": "caller-svc",
		"aud": jwt.ClaimStrings{"callee-svc"},
		"iat": now.Unix(),
		"exp": now.Add(5 * time.Minute).Unix(),
		"jti": "test-jti-hs384",
	}
	// Manually mint an HS384 token using the SAME key the verifier holds.
	// If the family-type assertion bug is present, this token is accepted.
	tok := jwt.NewWithClaims(jwt.SigningMethodHS384, claims)
	hs384Token, err := tok.SignedString(validKey)
	if err != nil {
		t.Fatalf("SignedString(HS384): %v", err)
	}

	verifier, err := NewJWTVerifier(validKey)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	_, verifyErr := verifier.Verify(context.Background(), hs384Token, "callee-svc")
	if !errors.Is(verifyErr, ErrInvalidToken) {
		t.Errorf("Verify(HS384 token): got %v, want ErrInvalidToken — verifier must accept only HS256 (issue #2449)", verifyErr)
	}
}

// TestVerify_RejectsHS512Token_2449 mirrors TestVerify_RejectsHS384Token_2449
// for HS512. All non-HS256 HMAC variants must be rejected.
func TestVerify_RejectsHS512Token_2449(t *testing.T) {
	now := time.Now()
	claims := jwt.MapClaims{
		"iss": "caller-svc",
		"aud": jwt.ClaimStrings{"callee-svc"},
		"iat": now.Unix(),
		"exp": now.Add(5 * time.Minute).Unix(),
		"jti": "test-jti-hs512",
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS512, claims)
	hs512Token, err := tok.SignedString(validKey)
	if err != nil {
		t.Fatalf("SignedString(HS512): %v", err)
	}

	verifier, err := NewJWTVerifier(validKey)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	_, verifyErr := verifier.Verify(context.Background(), hs512Token, "callee-svc")
	if !errors.Is(verifyErr, ErrInvalidToken) {
		t.Errorf("Verify(HS512 token): got %v, want ErrInvalidToken — verifier must accept only HS256 (issue #2449)", verifyErr)
	}
}

// TestVerify_AcceptsHS256Token_2449 is the positive counterpart: HS256 tokens
// must continue to be accepted after the algorithm-pinning fix.
func TestVerify_AcceptsHS256Token_2449(t *testing.T) {
	signer, err := NewJWTSigner(validKey)
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	verifier, err := NewJWTVerifier(validKey)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	tok, err := signer.Sign(context.Background(), "caller-svc", "callee-svc")
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	caller, err := verifier.Verify(context.Background(), tok, "callee-svc")
	if err != nil {
		t.Errorf("Verify(HS256 token): got %v, want nil — HS256 must still be accepted after pin (issue #2449)", err)
	}
	if caller != "caller-svc" {
		t.Errorf("Verify caller: got %q, want %q", caller, "caller-svc")
	}
}
