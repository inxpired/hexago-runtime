package eventbus

// jetstream_tenant_test.go — #5113: on a durable JetStream consumer the
// signed tenant token is verified long after it was minted (a consumer
// that was down, a retry-later deferral, a nak backoff), while it lives
// only intersvcauth.DefaultTokenTTL (5m). Before, an expired token was
// dropped with a Warn, every handler ran WITHOUT a tenant, and the message
// was acked for good. Now the token's expiry is judged at the instant the
// broker stored the message, and a token that fails verification rejects
// the delivery (Term) instead of running tenantless.

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// signedJSBus is a JetStream bus that signs with mintAt's clock and
// verifies with consumeAt's clock (both relative to the real now).
func signedJSBus(t *testing.T, url, stream string, mintOffset, consumeOffset time.Duration) *NATSBus {
	t.Helper()
	signer, err := intersvcauth.NewJWTSigner(makeTestKey(0x42),
		intersvcauth.WithSignerClock(func() time.Time { return time.Now().Add(mintOffset) }))
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := intersvcauth.NewJWTVerifier(makeTestKey(0x42),
		intersvcauth.WithVerifierClock(func() time.Time { return time.Now().Add(consumeOffset) }))
	if err != nil {
		t.Fatal(err)
	}
	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })
	bus, err := NewNATS(newSilentLogger(), NATSConfig{
		URL:              url,
		QueueGroup:       "svc",
		IntersvcSigner:   signer,
		IntersvcVerifier: verifier,
		IntersvcCaller:   "eventbus",
		IntersvcCallee:   "eventbus",
		JetStream:        &JetStreamConfig{Stream: stream, Subjects: []string{"user.registered"}},
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	t.Cleanup(func() { _ = bus.Close() })
	return bus
}

// TestNATSBus_JetStream_LateDeliveryKeepsItsTenant: the consumer's clock
// is 10 minutes past the token's mint time (a replay after an outage).
// The token was valid when the broker stored the message, so the handler
// runs WITH its tenant.
func TestNATSBus_JetStream_LateDeliveryKeepsItsTenant(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()
	bus := signedJSBus(t, url, "tenant_late", 0, 10*time.Minute)

	got := make(chan string, 4)
	bus.Subscribe("user.registered", func(ctx context.Context, _ DomainEvent) error {
		tid, _ := intersvcauth.TenantFromContextOK(ctx)
		got <- tid
		return nil
	})
	if err := bus.PublishRaw(context.Background(), "user.registered", []byte(`{"user_id":"u1","email":"a@b.c"}`),
		map[string]string{TenantIDHeader: "tenant-late"}); err != nil {
		t.Fatalf("PublishRaw: %v", err)
	}
	select {
	case tid := <-got:
		if tid != "tenant-late" {
			t.Fatalf("late delivery ran with tenant %q; want tenant-late (its token was valid when the broker stored it)", tid)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("late delivery never dispatched")
	}
}

// TestNATSBus_JetStream_TokenExpiredWhenStoredIsRejected: a token that
// had already expired when the broker accepted the message (minted 10
// minutes earlier — a replayed capture) never reaches a handler, and the
// rejection is terminal (no redelivery loop).
func TestNATSBus_JetStream_TokenExpiredWhenStoredIsRejected(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()
	bus := signedJSBus(t, url, "tenant_stale", -10*time.Minute, 0)

	var calls atomic.Int32
	bus.Subscribe("user.registered", func(context.Context, DomainEvent) error {
		calls.Add(1)
		return nil
	})
	if err := bus.PublishRaw(context.Background(), "user.registered", []byte(`{"user_id":"u1","email":"a@b.c"}`),
		map[string]string{TenantIDHeader: "tenant-stale"}); err != nil {
		t.Fatalf("PublishRaw: %v", err)
	}
	// Prove the consumer is live: a follow-up message from a fresh
	// signer is delivered, so the silence above is a rejection, not a
	// consumer that never bound.
	fresh := signedJSBus(t, url, "tenant_stale", 0, 0)
	if err := fresh.PublishRaw(context.Background(), "user.registered", []byte(`{"user_id":"u2","email":"a@b.c"}`),
		map[string]string{TenantIDHeader: "tenant-fresh"}); err != nil {
		t.Fatalf("PublishRaw (fresh): %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for calls.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(2 * time.Second) // well past a nak redelivery, had the stale one been nak'd
	if got := calls.Load(); got != 1 {
		t.Fatalf("handler ran %d times; want exactly 1 (the fresh message) — the expired-when-stored token must be rejected, not run tenantless", got)
	}
}

// TestExtractVerifiedTenantID_JudgesExpiryAtStoredAt is the unit view of
// the same rule: storedAt decides, and a zero storedAt (live core NATS)
// keeps the consume-time check. The mint is an hour ago so the store time
// lies inside the redelivery horizon (an older one is judged at consume
// time — jetstream_tenant_horizon_test.go).
func TestExtractVerifiedTenantID_JudgesExpiryAtStoredAt(t *testing.T) {
	minted := time.Now().Add(-time.Hour)
	signer, _ := intersvcauth.NewJWTSigner(makeTestKey(0x43), intersvcauth.WithSignerClock(func() time.Time { return minted }))
	verifier, _ := intersvcauth.NewJWTVerifier(makeTestKey(0x43),
		intersvcauth.WithVerifierClock(func() time.Time { return minted.Add(time.Hour) }))
	tok, err := signer.SignWithTenantID(context.Background(), "eventbus", "eventbus", "t-9")
	if err != nil {
		t.Fatal(err)
	}
	b := &NATSBus{logger: newSilentLogger(), intersvcVerifier: verifier, intersvcCallee: "eventbus"}
	headers := map[string][]string{TenantAuthHeader: {tok}}

	ctx, err := b.extractVerifiedTenantID(context.Background(), headers, "e", minted.Add(time.Second))
	if err != nil {
		t.Fatalf("stored while valid: %v", err)
	}
	if tid, _ := intersvcauth.TenantFromContextOK(ctx); tid != "t-9" {
		t.Fatalf("tenant = %q, want t-9", tid)
	}
	if _, err := b.extractVerifiedTenantID(context.Background(), headers, "e", time.Time{}); err == nil {
		t.Fatal("a live (zero storedAt) delivery of an expired token must be rejected")
	}
}
