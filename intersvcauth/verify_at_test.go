package intersvcauth

// verify_at_test.go — JWTVerifier.VerifyFullAt (#5113): the temporal
// claims are judged at a supplied instant (the broker's stored timestamp
// for a durable message), everything else exactly as VerifyFull.

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestVerifyFullAt_JudgesExpiryAtTheGivenInstant(t *testing.T) {
	minted := time.Unix(1_700_000_000, 0)
	consumeClock := minted.Add(10 * time.Minute) // consumed long after the 5m TTL
	signer, err := NewJWTSigner(validKey, WithSignerClock(func() time.Time { return minted }))
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := NewJWTVerifier(validKey, WithVerifierClockSkew(0), WithVerifierClock(func() time.Time { return consumeClock }))
	if err != nil {
		t.Fatal(err)
	}
	tok, err := signer.SignWithTenantID(context.Background(), "eventbus", "eventbus", "tenant-7")
	if err != nil {
		t.Fatal(err)
	}

	// Judged now (consume time): expired.
	if _, err := verifier.VerifyFull(context.Background(), tok, "eventbus"); !errors.Is(err, ErrExpired) {
		t.Fatalf("VerifyFull at consume time = %v, want ErrExpired", err)
	}
	if _, err := verifier.VerifyFullAt(context.Background(), tok, "eventbus", time.Time{}); !errors.Is(err, ErrExpired) {
		t.Fatalf("VerifyFullAt with a zero instant must behave like VerifyFull, got %v", err)
	}
	// Judged when the broker stored it (seconds after minting): valid,
	// with the full claim set.
	claims, err := verifier.VerifyFullAt(context.Background(), tok, "eventbus", minted.Add(2*time.Second))
	if err != nil {
		t.Fatalf("VerifyFullAt at store time: %v", err)
	}
	if claims.TenantID != "tenant-7" || claims.Caller != "eventbus" {
		t.Fatalf("claims = %+v, want tenant-7 from eventbus", claims)
	}
	// A token that had already expired when stored stays rejected — the
	// reuse window of a captured token is unchanged.
	if _, err := verifier.VerifyFullAt(context.Background(), tok, "eventbus", minted.Add(6*time.Minute)); !errors.Is(err, ErrExpired) {
		t.Fatalf("VerifyFullAt after expiry = %v, want ErrExpired", err)
	}
	// iat in the future relative to the instant is malformed, as in
	// VerifyFull.
	if _, err := verifier.VerifyFullAt(context.Background(), tok, "eventbus", minted.Add(-time.Hour)); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("VerifyFullAt before issue = %v, want ErrInvalidToken", err)
	}
}

func TestVerifyFullAt_KeepsSignatureAndAudienceChecks(t *testing.T) {
	minted := time.Unix(1_700_000_000, 0)
	signer, _ := NewJWTSigner(validKey, WithSignerClock(func() time.Time { return minted }))
	tok, err := signer.SignWithTenantID(context.Background(), "eventbus", "eventbus", "t")
	if err != nil {
		t.Fatal(err)
	}
	other, _ := NewJWTVerifier([]byte("abcdefghijabcdefghijabcdefghij12"))
	if _, err := other.VerifyFullAt(context.Background(), tok, "eventbus", minted); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("wrong key = %v, want ErrInvalidToken", err)
	}
	v, _ := NewJWTVerifier(validKey)
	if _, err := v.VerifyFullAt(context.Background(), tok, "billing", minted); !errors.Is(err, ErrWrongAudience) {
		t.Fatalf("wrong audience = %v, want ErrWrongAudience", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := v.VerifyFullAt(ctx, tok, "eventbus", minted); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ctx = %v, want context.Canceled", err)
	}
}
