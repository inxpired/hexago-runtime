package eventbus

// tenant_verifier_instant_test.go — the bus, not each verifier, owns the
// "a zero instant means now" rule for VerifyFullAt (#5113 follow-up from
// the B14 security review).
//
// A live core-NATS delivery has no broker store time, so dispatchWire
// hands extractVerifiedTenantID a zero storedAt. Before this fix the bus
// passed that zero straight to ANY verifier offering VerifyFullAt; only
// intersvcauth.JWTVerifier maps zero to its own clock. A custom verifier
// that applies the instant literally then judged every core-NATS token
// at year 1, so a token expired long ago still verified and the
// handlers ran as its tenant.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// expOnlyVerifier is a plausible hand-rolled custom verifier written
// from the migration guide: it checks the signature (via a JWTVerifier
// pinned to the mint time, so its own temporal checks always pass) and
// then the exp claim against the instant it is given, taken literally.
// It records every instant VerifyFullAt sees.
type expOnlyVerifier struct {
	sig *intersvcauth.JWTVerifier

	mu     sync.Mutex
	seenAt []time.Time
	full   int
}

func newExpOnlyVerifier(t *testing.T, key []byte, minted time.Time) *expOnlyVerifier {
	t.Helper()
	sig, err := intersvcauth.NewJWTVerifier(key, intersvcauth.WithVerifierClock(func() time.Time { return minted }))
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}
	return &expOnlyVerifier{sig: sig}
}

func (v *expOnlyVerifier) Verify(ctx context.Context, tok, callee string) (string, error) {
	c, err := v.VerifyFull(ctx, tok, callee)
	return c.Caller, err
}

func (v *expOnlyVerifier) VerifyFull(ctx context.Context, tok, callee string) (intersvcauth.JWTClaims, error) {
	v.mu.Lock()
	v.full++
	v.mu.Unlock()
	return v.check(ctx, tok, callee, time.Now())
}

func (v *expOnlyVerifier) VerifyFullAt(ctx context.Context, tok, callee string, at time.Time) (intersvcauth.JWTClaims, error) {
	v.mu.Lock()
	v.seenAt = append(v.seenAt, at)
	v.mu.Unlock()
	return v.check(ctx, tok, callee, at)
}

func (v *expOnlyVerifier) check(ctx context.Context, tok, callee string, at time.Time) (intersvcauth.JWTClaims, error) {
	claims, err := v.sig.VerifyFull(ctx, tok, callee)
	if err != nil {
		return intersvcauth.JWTClaims{}, err
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return intersvcauth.JWTClaims{}, intersvcauth.ErrInvalidToken
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return intersvcauth.JWTClaims{}, intersvcauth.ErrInvalidToken
	}
	var body struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return intersvcauth.JWTClaims{}, intersvcauth.ErrInvalidToken
	}
	if at.After(time.Unix(body.Exp, 0)) {
		return intersvcauth.JWTClaims{}, errors.New("custom verifier: token expired")
	}
	return claims, nil
}

func (v *expOnlyVerifier) instants() ([]time.Time, int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]time.Time(nil), v.seenAt...), v.full
}

// mintedTenantToken signs a tenant token at minted, so it expired
// DefaultTokenTTL later — years before the wall clock this test runs at.
func mintedTenantToken(t *testing.T, key []byte, minted time.Time) string {
	t.Helper()
	signer, err := intersvcauth.NewJWTSigner(key, intersvcauth.WithSignerClock(func() time.Time { return minted }))
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	tok, err := signer.SignWithTenantID(context.Background(), "eventbus", "eventbus", "t-1")
	if err != nil {
		t.Fatalf("SignWithTenantID: %v", err)
	}
	return tok
}

// TestExtractVerifiedTenantID_CoreNATS_NeverPassesZeroInstant: a live
// core-NATS delivery (zero storedAt) must be judged at the verifier's
// own clock. A custom VerifyFullAt must never see a zero instant, and an
// expired token must be rejected there whatever the verifier does with
// a zero.
func TestExtractVerifiedTenantID_CoreNATS_NeverPassesZeroInstant(t *testing.T) {
	t.Parallel()
	minted := time.Unix(1_700_000_000, 0)
	key := makeTestKey(0x44)
	v := newExpOnlyVerifier(t, key, minted)
	b := &NATSBus{logger: newSilentLogger(), intersvcVerifier: v, intersvcCallee: "eventbus"}
	headers := nats.Header{}
	headers.Set(TenantAuthHeader, mintedTenantToken(t, key, minted))

	ctx, err := b.extractVerifiedTenantID(context.Background(), headers, "user.registered", time.Time{})

	seen, full := v.instants()
	for _, at := range seen {
		if at.IsZero() {
			t.Fatal("the bus passed a zero instant to a custom VerifyFullAt; the zero-means-now rule is private to JWTVerifier, so a custom verifier judged the token at year 1")
		}
	}
	if full != 1 {
		t.Errorf("VerifyFull calls = %d, want 1: a delivery with no broker store time is judged at the verifier's own clock", full)
	}
	if err == nil {
		t.Fatalf("a token that expired at %s verified on the core-NATS path (tenant %q stamped); it must be rejected", minted.Add(intersvcauth.DefaultTokenTTL), intersvcauth.TenantFromContext(ctx))
	}
	if !errors.Is(err, errTenantAuthRejected) {
		t.Fatalf("err = %v, want errTenantAuthRejected", err)
	}
}

// TestExtractVerifiedTenantID_StoredInstantStillUsesVerifyFullAt: the
// durable path keeps #5113's behaviour — a non-zero broker store time
// inside the redelivery horizon goes to VerifyFullAt unchanged, so a late
// redelivery keeps its tenant. The mint is an hour ago (expired, but
// stored while valid and well inside the horizon).
func TestExtractVerifiedTenantID_StoredInstantStillUsesVerifyFullAt(t *testing.T) {
	t.Parallel()
	minted := time.Now().Add(-time.Hour)
	key := makeTestKey(0x45)
	v := newExpOnlyVerifier(t, key, minted)
	b := &NATSBus{logger: newSilentLogger(), intersvcVerifier: v, intersvcCallee: "eventbus"}
	headers := nats.Header{}
	headers.Set(TenantAuthHeader, mintedTenantToken(t, key, minted))
	storedAt := minted.Add(time.Second)

	ctx, err := b.extractVerifiedTenantID(context.Background(), headers, "user.registered", storedAt)
	if err != nil {
		t.Fatalf("a token valid when the broker stored the message was rejected: %v", err)
	}
	if got := intersvcauth.TenantFromContext(ctx); got != "t-1" {
		t.Fatalf("tenant = %q, want t-1", got)
	}
	seen, full := v.instants()
	if len(seen) != 1 || !seen[0].Equal(storedAt) || full != 0 {
		t.Fatalf("VerifyFullAt instants = %v, VerifyFull calls = %d; want exactly [%s] and 0", seen, full, storedAt)
	}
}

// atOnlyVerifier offers VerifyFullAt but not VerifyFull. On the
// core-NATS path the bus must still hand it a real instant.
type atOnlyVerifier struct{ inner *expOnlyVerifier }

func (v atOnlyVerifier) Verify(ctx context.Context, tok, callee string) (string, error) {
	return v.inner.Verify(ctx, tok, callee)
}

func (v atOnlyVerifier) VerifyFullAt(ctx context.Context, tok, callee string, at time.Time) (intersvcauth.JWTClaims, error) {
	return v.inner.VerifyFullAt(ctx, tok, callee, at)
}

func TestExtractVerifiedTenantID_CoreNATS_AtOnlyVerifierGetsAClock(t *testing.T) {
	t.Parallel()
	minted := time.Unix(1_700_000_000, 0)
	key := makeTestKey(0x46)
	inner := newExpOnlyVerifier(t, key, minted)
	b := &NATSBus{logger: newSilentLogger(), intersvcVerifier: atOnlyVerifier{inner: inner}, intersvcCallee: "eventbus"}
	headers := nats.Header{}
	headers.Set(TenantAuthHeader, mintedTenantToken(t, key, minted))

	before := time.Now()
	_, err := b.extractVerifiedTenantID(context.Background(), headers, "user.registered", time.Time{})
	seen, _ := inner.instants()
	if len(seen) != 1 || seen[0].IsZero() || seen[0].Before(before) {
		t.Fatalf("VerifyFullAt instants = %v; want one instant at or after %s, never zero", seen, before)
	}
	if !errors.Is(err, errTenantAuthRejected) {
		t.Fatalf("err = %v, want the expired token rejected", err)
	}
}
