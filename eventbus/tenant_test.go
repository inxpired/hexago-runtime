package eventbus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// plainVerifierStub implements intersvcauth.Verifier WITHOUT VerifyFull.
// Used to exercise the plain-Verifier branch of extractVerifiedTenantID.
type plainVerifierStub struct {
	returnErr error
}

func (s *plainVerifierStub) Verify(_ context.Context, _, _ string) (string, error) {
	return "stub-caller", s.returnErr
}

// TestInjectTenantID_WithTenantWritesHeader asserts the publish-side
// happy path: a ctx that carries a tenant ID (stamped via
// intersvcauth.WithTenantContext) causes injectTenantID to write
// TenantIDHeader with the tenant ID value.
func TestInjectTenantID_WithTenantWritesHeader(t *testing.T) {
	ctx := intersvcauth.WithTenantContext(context.Background(), "acme-corp")
	headers := nats.Header{}

	injectTenantID(ctx, headers)

	got := headers.Get(TenantIDHeader)
	if got != "acme-corp" {
		t.Errorf("TenantIDHeader = %q, want %q", got, "acme-corp")
	}
}

// TestInjectTenantID_NoTenantSkipsHeader asserts the no-tenant path:
// a ctx without a tenant claim does NOT write TenantIDHeader — the
// wire format is byte-identical to pre-tenant-propagation behavior.
func TestInjectTenantID_NoTenantSkipsHeader(t *testing.T) {
	headers := nats.Header{}
	injectTenantID(context.Background(), headers)
	if got := headers.Get(TenantIDHeader); got != "" {
		t.Errorf("TenantIDHeader = %q, want empty when ctx has no tenant claim", got)
	}
}

// TestNATSBus_TenantPropagation_RoundTrip is the primary regression
// backstop for issue #1117. A publisher whose ctx carries a tenant ID
// should deliver that same tenant ID to the consumer handler's ctx —
// mirroring the existing trace + deadline propagation over the same
// NATS envelope.
//
// This test FAILS on main before the fix (publisher injects no
// TenantIDHeader; consumer never receives the claim).
func TestNATSBus_TenantPropagation_RoundTrip(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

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

	// Capture the handler-side tenant ID.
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

	// Publisher-side: stamp the tenant into ctx before publishing.
	wantTenant := "acme-corp"
	pubCtx := intersvcauth.WithTenantContext(context.Background(), wantTenant)

	if err := pub.Publish(pubCtx, natsRoundTripEvent{UserID: "u1", Email: "e@x"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	select {
	case got := <-gotTenant:
		if got != wantTenant {
			t.Errorf("handler-side tenant ID = %q, want %q (publisher's tenant ID)", got, wantTenant)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not run within 2s")
	}
}

// TestNATSBus_TenantPropagation_NoTenant asserts the no-tenant path
// is byte-clean: a publish from a ctx with no tenant claim does not
// emit TenantIDHeader, and the consumer-side handler ctx has no
// tenant either. Pre-#1117 behavior (for tenant-unaware publishers)
// is fully preserved.
func TestNATSBus_TenantPropagation_NoTenant(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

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

	// Publish without a tenant in ctx.
	if err := pub.Publish(context.Background(), natsRoundTripEvent{UserID: "u1"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	select {
	case got := <-gotTenant:
		if got != "" {
			t.Errorf("handler-side tenant = %q, want empty when publisher had no tenant", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not run within 2s")
	}
}

// TestNATSBus_TenantLocalBusParity asserts that LocalBus and NATSBus
// now have equivalent tenant propagation behavior: when the publisher's
// ctx carries a tenant claim, both buses deliver that claim to the
// handler's ctx.
//
// LocalBus propagates tenant by passing ctx through directly (it was
// always correct); NATSBus now matches it via the TenantIDHeader
// envelope (the fix for issue #1117).
func TestNATSBus_TenantLocalBusParity(t *testing.T) {
	// ---- LocalBus path ----
	localBus := New(newSilentLogger())
	localGot := make(chan string, 1)
	localBus.Subscribe("parity.event", func(ctx context.Context, _ DomainEvent) error {
		localGot <- intersvcauth.TenantFromContext(ctx)
		return nil
	})

	wantTenant := "parity-tenant"
	localCtx := intersvcauth.WithTenantContext(context.Background(), wantTenant)
	if err := localBus.Publish(localCtx, localTracingEvent{name: "parity.event"}); err != nil {
		t.Fatalf("LocalBus.Publish: %v", err)
	}

	var localTenant string
	select {
	case localTenant = <-localGot:
	default:
		// LocalBus dispatches synchronously; the channel should be ready.
		t.Fatal("LocalBus handler did not run synchronously")
	}

	if localTenant != wantTenant {
		t.Errorf("LocalBus handler tenant = %q, want %q", localTenant, wantTenant)
	}

	// ---- NATSBus path ----
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("parity.event", func() DomainEvent { return localTracingEvent{name: "parity.event"} })

	pub, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS pub: %v", err)
	}
	defer pub.Close()

	natsSub, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS sub: %v", err)
	}
	defer natsSub.Close()

	natsGot := make(chan string, 1)
	natsSub.Subscribe("parity.event", func(ctx context.Context, _ DomainEvent) error {
		natsGot <- intersvcauth.TenantFromContext(ctx)
		return nil
	})
	if err := pub.Conn().Flush(); err != nil {
		t.Fatalf("pub flush: %v", err)
	}
	if err := natsSub.Conn().Flush(); err != nil {
		t.Fatalf("sub flush: %v", err)
	}

	natsCtx := intersvcauth.WithTenantContext(context.Background(), wantTenant)
	if err := pub.Publish(natsCtx, localTracingEvent{name: "parity.event"}); err != nil {
		t.Fatalf("NATSBus.Publish: %v", err)
	}

	select {
	case natsTenant := <-natsGot:
		if natsTenant != wantTenant {
			t.Errorf("NATSBus handler tenant = %q, want %q", natsTenant, wantTenant)
		}
		// Parity check: both buses see the same tenant.
		if natsTenant != localTenant {
			t.Errorf("LocalBus tenant %q != NATSBus tenant %q (parity violated)", localTenant, natsTenant)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("NATSBus handler did not run within 2s")
	}
}

// ---- Direct unit tests for extractVerifiedTenantID (#1997 coverage) ----

// TestExtractVerifiedTenantID_PlainVerifier_Valid covers the plain-Verifier
// branch (no VerifyFull) when the token is valid. The function verifies the
// token successfully but cannot extract a tenant_id from a plain Verifier,
// so it returns ctx unchanged (no tenant claim) and no error.
func TestExtractVerifiedTenantID_PlainVerifier_Valid(t *testing.T) {
	b := &NATSBus{
		logger:           newSilentLogger(),
		intersvcVerifier: &plainVerifierStub{returnErr: nil},
		intersvcCallee:   "svc",
	}

	headers := nats.Header{}
	headers.Set(TenantAuthHeader, "some-token")

	ctx, err := b.extractVerifiedTenantID(context.Background(), headers, "test.event", time.Time{})
	if err != nil {
		t.Fatalf("a valid token from a plain Verifier must not reject the delivery: %v", err)
	}

	// Plain verifier cannot extract tenant_id — ctx unchanged (no tenant claim).
	if _, ok := intersvcauth.TenantFromContextOK(ctx); ok {
		t.Error("expected no tenant claim from plain Verifier without VerifyFull, but got one")
	}
}

// TestExtractVerifiedTenantID_PlainVerifier_Invalid covers the plain-Verifier
// branch when the token fails verification. #5113: the delivery is
// REJECTED (errTenantAuthRejected) instead of continuing tenantless.
func TestExtractVerifiedTenantID_PlainVerifier_Invalid(t *testing.T) {
	b := &NATSBus{
		logger:           newSilentLogger(),
		intersvcVerifier: &plainVerifierStub{returnErr: errors.New("bad signature")},
		intersvcCallee:   "svc",
	}

	headers := nats.Header{}
	headers.Set(TenantAuthHeader, "tampered-token")

	ctx, err := b.extractVerifiedTenantID(context.Background(), headers, "test.event", time.Time{})
	if !errors.Is(err, errTenantAuthRejected) {
		t.Fatalf("a token that fails verification must reject the delivery, got err=%v", err)
	}
	if _, ok := intersvcauth.TenantFromContextOK(ctx); ok {
		t.Error("expected no tenant claim after failed verification, but got one")
	}
}

// TestExtractVerifiedTenantID_NoVerifier_NoHeader covers the no-verifier,
// no-header path: ctx is returned unchanged with no tenant claim.
func TestExtractVerifiedTenantID_NoVerifier_NoHeader(t *testing.T) {
	b := &NATSBus{logger: newSilentLogger()}

	ctx, err := b.extractVerifiedTenantID(context.Background(), nats.Header{}, "test.event", time.Time{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := intersvcauth.TenantFromContextOK(ctx); ok {
		t.Error("expected no tenant claim with no verifier and no header")
	}
}

// TestExtractVerifiedTenantID_VerifierSet_NoToken asserts that a configured
// verifier with no TenantAuthHeader present returns ctx unchanged — the
// absent-token path is not an error (publisher had no tenant).
func TestExtractVerifiedTenantID_VerifierSet_NoToken(t *testing.T) {
	key := makeTestKey(0x11)
	verifier, err := intersvcauth.NewJWTVerifier(key)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}

	b := &NATSBus{
		logger:           newSilentLogger(),
		intersvcVerifier: verifier,
		intersvcCallee:   "svc",
	}

	ctx, err := b.extractVerifiedTenantID(context.Background(), nats.Header{}, "test.event", time.Time{})
	if err != nil {
		t.Fatalf("an absent token is not an error: %v", err)
	}
	if _, ok := intersvcauth.TenantFromContextOK(ctx); ok {
		t.Error("expected no tenant claim when TenantAuthHeader is absent")
	}
}
