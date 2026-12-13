package intersvcauth

import (
	"context"
	"errors"
	"testing"
	"time"
)

// isvc_01_regression_test.go — regression tests for the empty-string issuer list:
// WithAllowedIssuers("") creates a non-nil empty allow-list, silently
// rejecting ALL inbound inter-service tokens.

// TestWithAllowedIssuers_EmptyString_DoesNotRejectAllTokens is the
// primary regression test for the empty-string issuer list.
//
// Design property: WithAllowedIssuers("") (one or more empty strings)
// must NOT create a non-nil empty allow-list that causes VerifyFull to
// reject every valid token with ErrUnknownIssuer. An operator passing ""
// to "disable" the allow-list should get no-restriction behavior — the
// same as not calling WithAllowedIssuers at all.
//
// Before the fix: the len==0 early-return was skipped (len("") >= 1),
// the loop left a non-nil empty map, and VerifyFull's
// `allowedIssuers != nil` guard returned ErrUnknownIssuer for every
// valid token — "disable" silently became "reject everything".
func TestWithAllowedIssuers_EmptyString_DoesNotRejectAllTokens(t *testing.T) {
	signer, err := NewJWTSigner(validKey)
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}

	// Verifier with WithAllowedIssuers("") — the bug case.
	verifier, err := NewJWTVerifier(validKey, WithAllowedIssuers(""))
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	tok, err := signer.Sign(context.Background(), "orders", "billing")
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	// Must NOT return ErrUnknownIssuer — the empty-string "disable"
	// intent must leave the allow-list nil (no restriction).
	claims, err := verifier.VerifyFull(context.Background(), tok, "billing")
	if errors.Is(err, ErrUnknownIssuer) {
		t.Fatal("WithAllowedIssuers(\"\") caused ErrUnknownIssuer for a valid token; " +
			"empty-string must disable the allow-list, not create a reject-all guard")
	}
	if err != nil {
		t.Fatalf("VerifyFull: unexpected error %v", err)
	}
	if claims.Caller != "orders" {
		t.Errorf("Caller: got %q, want %q", claims.Caller, "orders")
	}
}

// TestWithAllowedIssuers_MultipleEmptyStrings_DoesNotRejectAllTokens
// asserts the same for multiple empty strings (e.g. WithAllowedIssuers("", "", "")).
func TestWithAllowedIssuers_MultipleEmptyStrings_DoesNotRejectAllTokens(t *testing.T) {
	signer, err := NewJWTSigner(validKey)
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}

	verifier, err := NewJWTVerifier(validKey, WithAllowedIssuers("", "", ""))
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	tok, err := signer.Sign(context.Background(), "orders", "billing")
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	_, err = verifier.VerifyFull(context.Background(), tok, "billing")
	if errors.Is(err, ErrUnknownIssuer) {
		t.Fatal("WithAllowedIssuers(\"\", \"\", \"\") caused ErrUnknownIssuer; all-empty must disable the allow-list")
	}
	if err != nil {
		t.Fatalf("VerifyFull: unexpected error %v", err)
	}
}

// TestWithAllowedIssuers_MixedEmptyAndValid_FiltersBlanks asserts that
// WithAllowedIssuers("", "orders", "") correctly filters the empty strings
// and installs an allow-list containing only "orders". A token from
// "orders" must pass; a token from "billing" must be rejected.
func TestWithAllowedIssuers_MixedEmptyAndValid_FiltersBlanks(t *testing.T) {
	signer, err := NewJWTSigner(validKey)
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}

	verifier, err := NewJWTVerifier(validKey, WithAllowedIssuers("", "orders", ""))
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	// Token from "orders" — must be accepted (orders is in the allow-list).
	ordTok, err := signer.Sign(context.Background(), "orders", "billing")
	if err != nil {
		t.Fatalf("Sign(orders): %v", err)
	}
	if _, err := verifier.VerifyFull(context.Background(), ordTok, "billing"); err != nil {
		t.Errorf("VerifyFull(orders): unexpected error %v; want nil (orders is allowed)", err)
	}

	// Token from "analytics" — must be rejected with ErrUnknownIssuer.
	analTok, err := signer.Sign(context.Background(), "analytics", "billing")
	if err != nil {
		t.Fatalf("Sign(analytics): %v", err)
	}
	if _, err := verifier.VerifyFull(context.Background(), analTok, "billing"); !errors.Is(err, ErrUnknownIssuer) {
		t.Errorf("VerifyFull(analytics): err=%v; want ErrUnknownIssuer (analytics not in allow-list)", err)
	}
}

// TestWithAllowedIssuers_ValidIssuers_StillEnforced asserts that the fix
// does not break the allow-list enforcement when non-empty issuers are
// passed — a token from an unknown issuer must still be rejected.
func TestWithAllowedIssuers_ValidIssuers_StillEnforced(t *testing.T) {
	now := time.Now()
	tok := buildRawJWT(t, validKey, map[string]any{
		"iss": "payments",
		"aud": "billing",
		"iat": now.Unix(),
		"exp": now.Add(5 * time.Minute).Unix(),
	})

	// Allow only "orders" — "payments" should be rejected.
	verifier, err := NewJWTVerifier(validKey, WithAllowedIssuers("orders"))
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}
	if _, err := verifier.VerifyFull(context.Background(), tok, "billing"); !errors.Is(err, ErrUnknownIssuer) {
		t.Errorf("VerifyFull(payments, allowed=[orders]): err=%v; want ErrUnknownIssuer", err)
	}
}
