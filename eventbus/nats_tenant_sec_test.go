package eventbus

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// makeTestKey returns a 32-byte HMAC key for intersvcauth tests.
func makeTestKey(seed byte) []byte {
	key := make([]byte, 32)
	for i := range key {
		key[i] = seed
	}
	return key
}

// TestNATSBus_TenantVerified_HappyPath asserts tenant verification:
// when IntersvcSigner and IntersvcVerifier are configured, the signed
// JWT's tenant_id claim is extracted and stamped onto the consumer
// context — the plaintext TenantIDHeader is not needed.
func TestNATSBus_TenantVerified_HappyPath(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	key := makeTestKey(0x42)
	signer, err := intersvcauth.NewJWTSigner(key)
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	verifier, err := intersvcauth.NewJWTVerifier(key)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	pub, err := NewNATS(newSilentLogger(), NATSConfig{
		URL:            url,
		IntersvcSigner: signer,
		IntersvcCaller: "publisher-svc",
		IntersvcCallee: "subscriber-svc",
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS pub: %v", err)
	}
	defer pub.Close()

	sub, err := NewNATS(newSilentLogger(), NATSConfig{
		URL:              url,
		IntersvcVerifier: verifier,
		IntersvcCaller:   "publisher-svc",
		IntersvcCallee:   "subscriber-svc",
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS sub: %v", err)
	}
	defer sub.Close()

	gotTenant := make(chan string, 1)
	sub.Subscribe("user.registered", func(handlerCtx context.Context, _ DomainEvent) error {
		gotTenant <- intersvcauth.TenantFromContext(handlerCtx)
		return nil
	})
	if err := pub.Conn().Flush(); err != nil {
		t.Fatalf("pub flush: %v", err)
	}
	if err := sub.Conn().Flush(); err != nil {
		t.Fatalf("sub flush: %v", err)
	}

	wantTenant := "acme-corp"
	pubCtx := intersvcauth.WithTenantContext(context.Background(), wantTenant)
	if err := pub.Publish(pubCtx, natsRoundTripEvent{UserID: "u1", Email: "e@x"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	select {
	case got := <-gotTenant:
		if got != wantTenant {
			t.Errorf("handler-side tenant = %q, want %q", got, wantTenant)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not run within 3s")
	}
}

// TestNATSBus_TenantVerified_ForgedPlaintextIgnored asserts the tenant-verification
// fix: when a verifier is configured, a forged plaintext TenantIDHeader
// that was injected by a hostile publisher (without the signed JWT) is
// ignored — the handler receives no tenant claim.
func TestNATSBus_TenantVerified_ForgedPlaintextIgnored(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	key := makeTestKey(0x43)
	verifier, err := intersvcauth.NewJWTVerifier(key)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	// Publisher has NO signer — it only injects the plaintext header via
	// injectTenantID (existing behavior).
	pub, err := NewNATS(newSilentLogger(), NATSConfig{
		URL: url,
		// No IntersvcSigner configured — publisher sends plaintext header only.
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS pub: %v", err)
	}
	defer pub.Close()

	// Subscriber has a verifier configured — must ignore the plaintext header.
	sub, err := NewNATS(newSilentLogger(), NATSConfig{
		URL:              url,
		IntersvcVerifier: verifier,
		IntersvcCallee:   "subscriber-svc",
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS sub: %v", err)
	}
	defer sub.Close()

	gotTenant := make(chan string, 1)
	gotOK := make(chan bool, 1)
	sub.Subscribe("user.registered", func(handlerCtx context.Context, _ DomainEvent) error {
		tid, ok := intersvcauth.TenantFromContextOK(handlerCtx)
		gotTenant <- tid
		gotOK <- ok
		return nil
	})
	if err := pub.Conn().Flush(); err != nil {
		t.Fatalf("pub flush: %v", err)
	}
	if err := sub.Conn().Flush(); err != nil {
		t.Fatalf("sub flush: %v", err)
	}

	// Publish with a tenant in ctx — publisher will inject the plaintext
	// TenantIDHeader but not the signed TenantAuthHeader (no signer).
	pubCtx := intersvcauth.WithTenantContext(context.Background(), "forged-tenant")
	if err := pub.Publish(pubCtx, natsRoundTripEvent{UserID: "u1", Email: "e@x"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	select {
	case tid := <-gotTenant:
		ok := <-gotOK
		if ok || tid != "" {
			t.Errorf("handler received tenant claim %q (ok=%v) from forged plaintext header; want no claim", tid, ok)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not run within 3s")
	}
}

// TestNATSBus_TenantVerified_MissingSignedHeaderWarnsOnce guards #3898 /
// #4000: when IntersvcVerifier is configured but a delivered message
// carries no TenantAuthHeader at all — the realistic mixed-rollout
// misconfiguration where the publisher's IntersvcSigner isn't
// configured while it still writes the real tenant into the plaintext
// TenantIDHeader — extractVerifiedTenantID previously returned ctx
// unchanged with ZERO logging, so the tenant-context loss was
// permanently invisible. This asserts (a) the handler still receives no
// tenant claim (fail-closed is unchanged) and (b) a Warn fires,
// mirroring warnDegradedOnce's once-per-bus throttling: it fires for
// the FIRST missing-signed-header delivery and does NOT repeat for a
// second one.
func TestNATSBus_TenantVerified_MissingSignedHeaderWarnsOnce(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	key := makeTestKey(0x44)
	verifier, err := intersvcauth.NewJWTVerifier(key)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	// Publisher has NO signer — mirrors the mixed-rollout misconfiguration:
	// this hop writes the plaintext TenantIDHeader (existing injectTenantID
	// behavior) but never the signed TenantAuthHeader.
	pub, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS pub: %v", err)
	}
	defer pub.Close()

	logger, buf := captureLogger()
	sub, err := NewNATS(logger, NATSConfig{
		URL:              url,
		IntersvcVerifier: verifier,
		IntersvcCallee:   "subscriber-svc",
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS sub: %v", err)
	}
	defer sub.Close()

	delivered := make(chan struct{}, 4)
	sub.Subscribe("user.registered", func(handlerCtx context.Context, _ DomainEvent) error {
		if tid, ok := intersvcauth.TenantFromContextOK(handlerCtx); ok || tid != "" {
			t.Errorf("handler received tenant claim %q (ok=%v); want none (no signed header, verifier configured)", tid, ok)
		}
		delivered <- struct{}{}
		return nil
	})
	if err := pub.Conn().Flush(); err != nil {
		t.Fatalf("pub flush: %v", err)
	}
	if err := sub.Conn().Flush(); err != nil {
		t.Fatalf("sub flush: %v", err)
	}

	pubCtx := intersvcauth.WithTenantContext(context.Background(), "acme-corp")
	if err := pub.Publish(pubCtx, natsRoundTripEvent{UserID: "u1", Email: "e@x"}); err != nil {
		t.Fatalf("Publish (1st): %v", err)
	}
	if err := pub.Publish(pubCtx, natsRoundTripEvent{UserID: "u2", Email: "e2@x"}); err != nil {
		t.Fatalf("Publish (2nd): %v", err)
	}

	for i := range 2 {
		select {
		case <-delivered:
		case <-time.After(3 * time.Second):
			t.Fatalf("delivery %d did not reach the handler within 3s", i+1)
		}
	}

	const wantSubstr = "no signed tenant header"
	got := buf.String()
	if !strings.Contains(got, wantSubstr) {
		t.Fatalf("expected a Warn log containing %q; got: %s", wantSubstr, got)
	}
	if n := strings.Count(got, wantSubstr); n != 1 {
		t.Errorf("Warn fired %d times across 2 deliveries; want exactly 1 (once-per-bus throttle); log = %s", n, got)
	}
}

// TestNATSBus_TenantVerified_TamperedTokenRejected asserts that a tampered
// JWT (wrong signature) in TenantAuthHeader rejects the delivery: no
// handler runs. Before #5113 the claim was dropped with a Warn and the
// handler ran WITHOUT a tenant (and JetStream acked the message), which
// is exactly how tenant-scoped writes landed tenantless.
func TestNATSBus_TenantVerified_TamperedTokenRejected(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	signerKey := makeTestKey(0x10)
	verifierKey := makeTestKey(0x20) // different key — verification will fail

	signer, err := intersvcauth.NewJWTSigner(signerKey)
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	verifier, err := intersvcauth.NewJWTVerifier(verifierKey)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	pub, err := NewNATS(newSilentLogger(), NATSConfig{
		URL:            url,
		IntersvcSigner: signer,
		IntersvcCaller: "publisher-svc",
		IntersvcCallee: "subscriber-svc",
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS pub: %v", err)
	}
	defer pub.Close()

	sub, err := NewNATS(newSilentLogger(), NATSConfig{
		URL:              url,
		IntersvcVerifier: verifier,
		IntersvcCallee:   "subscriber-svc",
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS sub: %v", err)
	}
	defer sub.Close()

	gotTenant := make(chan string, 1)
	gotOK := make(chan bool, 1)
	sub.Subscribe("user.registered", func(handlerCtx context.Context, _ DomainEvent) error {
		tid, ok := intersvcauth.TenantFromContextOK(handlerCtx)
		gotTenant <- tid
		gotOK <- ok
		return nil
	})
	if err := pub.Conn().Flush(); err != nil {
		t.Fatalf("pub flush: %v", err)
	}
	if err := sub.Conn().Flush(); err != nil {
		t.Fatalf("sub flush: %v", err)
	}

	pubCtx := intersvcauth.WithTenantContext(context.Background(), "legit-tenant")
	if err := pub.Publish(pubCtx, natsRoundTripEvent{UserID: "u1", Email: "e@x"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	select {
	case tid := <-gotTenant:
		ok := <-gotOK
		t.Fatalf("handler ran (tenant %q, ok=%v) for a tampered tenant token; the delivery must be rejected", tid, ok)
	case <-time.After(1500 * time.Millisecond):
	}
}

// TestNATSBus_TenantVerified_DegradedMode_PlaintextAccepted asserts the
// backward-compatible degraded mode: when no verifier is configured, the
// plaintext TenantIDHeader is still accepted (existing behavior preserved).
// This tests the no-regression path for deployments that have not yet
// configured IntersvcSigner/Verifier.
func TestNATSBus_TenantVerified_DegradedMode_PlaintextAccepted(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	// Both sides unconfigured — existing plaintext behavior.
	pub, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS pub: %v", err)
	}
	defer pub.Close()

	sub, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS sub: %v", err)
	}
	defer sub.Close()

	gotTenant := make(chan string, 1)
	sub.Subscribe("user.registered", func(handlerCtx context.Context, _ DomainEvent) error {
		gotTenant <- intersvcauth.TenantFromContext(handlerCtx)
		return nil
	})
	if err := pub.Conn().Flush(); err != nil {
		t.Fatalf("pub flush: %v", err)
	}
	if err := sub.Conn().Flush(); err != nil {
		t.Fatalf("sub flush: %v", err)
	}

	pubCtx := intersvcauth.WithTenantContext(context.Background(), "existing-tenant")
	if err := pub.Publish(pubCtx, natsRoundTripEvent{UserID: "u1"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	select {
	case got := <-gotTenant:
		if got != "existing-tenant" {
			t.Errorf("degraded mode: handler tenant = %q, want %q", got, "existing-tenant")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not run within 3s")
	}
}
