package intersvcauth

// p2_regression_test.go — failing-first regression tests for four P2 backend-discovery issues:
//
//   #2016 — auth-failure sentinels must be errcat.Unauthorized (not BadRequest).
//   #2017 — gRPC transient verifier error must yield codes.Unavailable (not Unauthenticated).
//   #2018 — array-form `aud` claim must be accepted (RFC 7519 §4.1.3).
//   #2019 — ErrInsecureKey (operator misconfig) must be errcat.Internal (not BadRequest).

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/inxpired/hexago-runtime/errcat"
)

// ── #2016: auth-failure sentinels are errcat.Unauthorized ────────────────────

// TestSentinels_AuthFailures_AreUnauthorized pins that the four token-validation
// sentinels carry errcat.Unauthorized so httperr.Write / grpcerr.Status translate
// them to HTTP 401 / codes.Unauthenticated on ANY codepath — not just the manual
// writes inside the middleware / interceptor.
func TestSentinels_AuthFailures_AreUnauthorized(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"ErrInvalidToken", ErrInvalidToken},
		{"ErrExpired", ErrExpired},
		{"ErrWrongAudience", ErrWrongAudience},
		{"ErrUnknownIssuer", ErrUnknownIssuer},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := errcat.CategoryOf(tc.err); got != errcat.Unauthorized {
				t.Errorf("%s category: got %v, want errcat.Unauthorized", tc.name, got)
			}
		})
	}
}

// ── #2019: ErrInsecureKey is errcat.Internal ──────────────────────────────────

// TestErrInsecureKey_IsInternal pins that ErrInsecureKey carries errcat.Internal
// so that if it ever escapes a constructor into a transport adapter it maps to
// HTTP 500 / codes.Internal (server misconfig, not client error).
func TestErrInsecureKey_IsInternal(t *testing.T) {
	if got := errcat.CategoryOf(ErrInsecureKey); got != errcat.Internal {
		t.Errorf("ErrInsecureKey category: got %v, want errcat.Internal", got)
	}
}

// ── #2017: gRPC transient verifier error → codes.Unavailable ─────────────────

// stubTransientVerifier is a plain Verifier (not claimsVerifier) that returns
// a non-sentinel error simulating a transient network-backed-verifier blip.
type stubTransientVerifier struct {
	err error
}

func (s *stubTransientVerifier) Verify(_ context.Context, _, _ string) (string, error) {
	return "", s.err
}

// TestAuthenticateRPC_TransientVerifierError_ReturnsUnavailable asserts that a
// non-sentinel verifier error (e.g. context timeout, network blip) maps to
// codes.Unavailable (retry-friendly) and NOT codes.Unauthenticated (deny).
// Mirrors the HTTP middleware's 503 path for the same input.
func TestAuthenticateRPC_TransientVerifierError_ReturnsUnavailable(t *testing.T) {
	transientErr := errors.New("key-fetch: connection refused")
	pv := &stubTransientVerifier{err: transientErr}

	tok := "some-token"
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		authMetadataKey, "Bearer "+tok,
	))

	_, err := authenticateRPC(ctx, pv, "billing")
	if err == nil {
		t.Fatal("authenticateRPC(transient error): expected error, got nil")
	}
	if got := status.Code(err); got != codes.Unavailable {
		t.Errorf("authenticateRPC(transient error): code=%v, want codes.Unavailable", got)
	}
}

// TestAuthenticateRPC_ClaimsVerifier_TransientError_ReturnsUnavailable asserts
// the same for the claimsVerifier (VerifyFull) path.
type stubTransientClaimsVerifier struct {
	err error
}

func (s *stubTransientClaimsVerifier) Verify(_ context.Context, _, _ string) (string, error) {
	return "", s.err
}

func (s *stubTransientClaimsVerifier) VerifyFull(_ context.Context, _, _ string) (JWTClaims, error) {
	return JWTClaims{}, s.err
}

func TestAuthenticateRPC_ClaimsVerifier_TransientError_ReturnsUnavailable(t *testing.T) {
	transientErr := errors.New("key-fetch: dial tcp timeout")
	cv := &stubTransientClaimsVerifier{err: transientErr}

	tok := "some-token"
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		authMetadataKey, "Bearer "+tok,
	))

	_, err := authenticateRPC(ctx, cv, "billing")
	if err == nil {
		t.Fatal("authenticateRPC(claimsVerifier transient error): expected error, got nil")
	}
	if got := status.Code(err); got != codes.Unavailable {
		t.Errorf("authenticateRPC(claimsVerifier transient): code=%v, want codes.Unavailable", got)
	}
}

// TestAuthenticateRPC_SentinelError_StillUnauthenticated ensures that sentinel
// auth errors (genuine bad tokens) still yield codes.Unauthenticated after the
// transient-vs-auth split — regression guard so we don't over-correct.
func TestAuthenticateRPC_SentinelError_StillUnauthenticated(t *testing.T) {
	pv := &stubTransientVerifier{err: ErrInvalidToken}

	tok := "some-token"
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		authMetadataKey, "Bearer "+tok,
	))

	_, err := authenticateRPC(ctx, pv, "billing")
	if err == nil {
		t.Fatal("authenticateRPC(sentinel error): expected error, got nil")
	}
	if got := status.Code(err); got != codes.Unauthenticated {
		t.Errorf("authenticateRPC(sentinel error): code=%v, want codes.Unauthenticated", got)
	}
}

// ── #2018: array-form `aud` claim is accepted ─────────────────────────────────

// TestVerifyFull_ArrayAud_SingleElementMatch verifies that a JWT whose `aud`
// claim is a single-element JSON array (e.g. ["billing"]) is accepted when the
// element matches expectedCallee.  RFC 7519 §4.1.3 permits both string and
// StringOrURI array forms.
func TestVerifyFull_ArrayAud_SingleElementMatch(t *testing.T) {
	now := time.Now()
	tok := buildRawJWT(t, validKey, map[string]any{
		"iss": "orders",
		"aud": []any{"billing"}, // single-element array form
		"iat": now.Unix(),
		"exp": now.Add(5 * time.Minute).Unix(),
	})

	verifier, _ := NewJWTVerifier(validKey, WithVerifierClockSkew(0))
	claims, err := verifier.VerifyFull(context.Background(), tok, "billing")
	if err != nil {
		t.Fatalf("VerifyFull(array aud single-match): unexpected error %v", err)
	}
	if claims.Caller != "orders" {
		t.Errorf("Caller: got %q, want %q", claims.Caller, "orders")
	}
}

// TestVerifyFull_ArrayAud_WrongAudience verifies that a JWT with an array `aud`
// is rejected with ErrWrongAudience when none of the array elements match.
func TestVerifyFull_ArrayAud_WrongAudience(t *testing.T) {
	now := time.Now()
	tok := buildRawJWT(t, validKey, map[string]any{
		"iss": "orders",
		"aud": []any{"notbilling", "alsowrong"}, // multi-element, none match
		"iat": now.Unix(),
		"exp": now.Add(5 * time.Minute).Unix(),
	})

	verifier, _ := NewJWTVerifier(validKey, WithVerifierClockSkew(0))
	_, err := verifier.VerifyFull(context.Background(), tok, "billing")
	if !errors.Is(err, ErrWrongAudience) {
		t.Errorf("VerifyFull(array aud wrong): err=%v; want ErrWrongAudience", err)
	}
}

// TestVerifyFull_ArrayAud_MultiElementWithMatch verifies that a JWT with a
// multi-element array `aud` is accepted when the expectedCallee is present
// (common when a token is issued for multiple intended audiences).
func TestVerifyFull_ArrayAud_MultiElementWithMatch(t *testing.T) {
	now := time.Now()
	tok := buildRawJWT(t, validKey, map[string]any{
		"iss": "orders",
		"aud": []any{"analytics", "billing", "audit"}, // multi-element, billing present
		"iat": now.Unix(),
		"exp": now.Add(5 * time.Minute).Unix(),
	})

	verifier, _ := NewJWTVerifier(validKey, WithVerifierClockSkew(0))
	claims, err := verifier.VerifyFull(context.Background(), tok, "billing")
	if err != nil {
		t.Fatalf("VerifyFull(array aud multi-match): unexpected error %v", err)
	}
	if claims.Caller != "orders" {
		t.Errorf("Caller: got %q, want %q", claims.Caller, "orders")
	}
}

// TestVerifyFull_ArrayAud_EmptyArray verifies that a JWT with an empty array
// `aud` is rejected with ErrInvalidToken (empty audience is insecure).
func TestVerifyFull_ArrayAud_EmptyArray(t *testing.T) {
	now := time.Now()
	tok := buildRawJWT(t, validKey, map[string]any{
		"iss": "orders",
		"aud": []any{}, // empty array — no audience binding
		"iat": now.Unix(),
		"exp": now.Add(5 * time.Minute).Unix(),
	})

	verifier, _ := NewJWTVerifier(validKey, WithVerifierClockSkew(0))
	_, err := verifier.VerifyFull(context.Background(), tok, "billing")
	if !errors.Is(err, ErrInvalidToken) {
		t.Errorf("VerifyFull(empty array aud): err=%v; want ErrInvalidToken", err)
	}
}

// TestVerifyFull_ArrayAud_MixedNonStringRejectedRegardlessOfOrder pins that a
// non-string element makes the aud array malformed REGARDLESS of its position
// relative to the matching callee — the verifier scans all elements (no early
// break on match), so ["billing", 42] and [42, "billing"] are BOTH rejected
// with ErrInvalidToken (order-independent; #2018 review follow-up).
func TestVerifyFull_ArrayAud_MixedNonStringRejectedRegardlessOfOrder(t *testing.T) {
	now := time.Now()
	for name, aud := range map[string][]any{
		"match-before-nonstring": {"billing", 42},
		"nonstring-before-match": {42, "billing"},
	} {
		t.Run(name, func(t *testing.T) {
			tok := buildRawJWT(t, validKey, map[string]any{
				"iss": "orders",
				"aud": aud,
				"iat": now.Unix(),
				"exp": now.Add(5 * time.Minute).Unix(),
			})
			verifier, _ := NewJWTVerifier(validKey, WithVerifierClockSkew(0))
			if _, err := verifier.VerifyFull(context.Background(), tok, "billing"); !errors.Is(err, ErrInvalidToken) {
				t.Errorf("VerifyFull(%s): err=%v; want ErrInvalidToken (non-string element)", name, err)
			}
		})
	}
}
