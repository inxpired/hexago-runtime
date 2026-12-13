package eventbus

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/inxpired/hexago-runtime/i18n"
)

// TestInjectLocale_ExplicitLocaleWritesHeader asserts the publish-side
// happy path: a ctx that carries a locale explicitly attached via
// i18n.WithLocale causes injectLocale to write LocaleHeader with that
// locale value — mirroring the tenant/deadline propagation over the
// same NATS envelope.
func TestInjectLocale_ExplicitLocaleWritesHeader(t *testing.T) {
	ctx := i18n.WithLocale(context.Background(), i18n.Locale("id-ID"))
	headers := nats.Header{}

	injectLocale(ctx, headers)

	if got := headers.Get(LocaleHeader); got != "id-ID" {
		t.Errorf("LocaleHeader = %q, want %q", got, "id-ID")
	}
}

// TestInjectLocale_NoExplicitLocaleSkipsHeader asserts the no-locale
// path: a ctx with no explicitly-attached locale does NOT write
// LocaleHeader even though i18n.FromContext would return the process
// default. The process default must not cross the hop — a consumer
// with a different default must keep resolving its own (LocalBus
// parity). The wire format is byte-identical to the earlier behavior.
func TestInjectLocale_NoExplicitLocaleSkipsHeader(t *testing.T) {
	headers := nats.Header{}
	injectLocale(context.Background(), headers)
	if got := headers.Get(LocaleHeader); got != "" {
		t.Errorf("LocaleHeader = %q, want empty when ctx has no explicit locale", got)
	}
}

// TestExtractLocale_HeaderPresentStampsContext asserts the consumer
// side: a LocaleHeader on the envelope is stamped back into the
// handler context so i18n.FromContext / i18n.TC resolve the propagated
// locale.
func TestExtractLocale_HeaderPresentStampsContext(t *testing.T) {
	headers := nats.Header{}
	headers.Set(LocaleHeader, "fr-CA")

	ctx := extractLocale(context.Background(), headers)

	if got := i18n.FromContext(ctx); got != i18n.Locale("fr-CA") {
		t.Errorf("FromContext after extract = %q, want %q", got, "fr-CA")
	}
}

// TestExtractLocale_HeaderAbsentReturnsParent asserts the no-header
// path is a no-op: the parent ctx is returned unchanged so the
// consumer falls back to its own process default via i18n.FromContext
// (LocalBus parity for locale-unaware publishers).
func TestExtractLocale_HeaderAbsentReturnsParent(t *testing.T) {
	parent := context.Background()
	ctx := extractLocale(parent, nats.Header{})
	if _, ok := i18n.FromContextOK(ctx); ok {
		t.Errorf("extractLocale stamped a locale when header absent; want ctx unchanged")
	}
}

// TestExtractLocale_MalformedHeaderReturnsParent guards a validation rule:
// extractLocale is a second, independent context-locale producer
// (crossing a service boundary via a wire header) that previously
// passed headers.Get(LocaleHeader) straight into i18n.WithLocale with
// no validation — unlike every locale-setting path in middleware
// (LocaleResolver), which validates through isBCP47Tag first. A
// publisher (or a non-Hexago / compromised producer) writing an
// arbitrary string must not propagate it unvalidated into the
// consumer's rendering and <html lang>.
func TestExtractLocale_MalformedHeaderReturnsParent(t *testing.T) {
	cases := []string{
		"en_US.UTF-8",                            // POSIX locale, not BCP-47
		"<script>alert(1)</script>",              // injection attempt
		"en US",                                  // space, not a valid subtag separator
		"日本語",                                    // non-ASCII
		strings.Repeat("a", maxLocaleTagBytes+1), // over the length cap
	}
	for _, raw := range cases {
		t.Run(raw, func(t *testing.T) {
			headers := nats.Header{}
			headers.Set(LocaleHeader, raw)

			parent := context.Background()
			ctx := extractLocale(parent, headers)

			if _, ok := i18n.FromContextOK(ctx); ok {
				t.Errorf("extractLocale(%q) stamped a locale; want ctx unchanged (malformed BCP-47 tag rejected)", raw)
			}
		})
	}
}

// TestExtractLocale_ValidBCP47TagsAccepted is the negative-space guard
// for the malformed-tag check: the new validation must not reject well-formed BCP-47 tags
// — including region subtags and case variance, both of which
// [isBCP47Tag] must accept (only grammar is checked here, not a
// supported-locale allowlist; extractLocale has never filtered against
// one).
func TestExtractLocale_ValidBCP47TagsAccepted(t *testing.T) {
	cases := []string{"en", "id-ID", "fr-CA", "EN-us", "zh-Hans-CN"}
	for _, raw := range cases {
		t.Run(raw, func(t *testing.T) {
			headers := nats.Header{}
			headers.Set(LocaleHeader, raw)

			ctx := extractLocale(context.Background(), headers)

			got, ok := i18n.FromContextOK(ctx)
			if !ok {
				t.Fatalf("extractLocale(%q) did not stamp a locale; want it accepted", raw)
			}
			if got != i18n.Locale(raw) {
				t.Errorf("stamped locale = %q, want %q", got, raw)
			}
		})
	}
}

// TestNATSBus_LocalePropagation_RoundTrip is the primary regression
// backstop for locale propagation. A publisher whose ctx carries an explicit
// locale should deliver that same locale to the consumer handler's ctx —
// mirroring the existing trace + deadline + tenant propagation over
// the same NATS envelope.
//
// This test FAILS on main before the fix (publisher injects no
// LocaleHeader; makeMsgHandler rebuilds ctx from context.Background so
// i18n.FromContext resolves the process default, not the request
// locale).
func TestNATSBus_LocalePropagation_RoundTrip(t *testing.T) {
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

	gotLocale := make(chan i18n.Locale, 1)
	sub.Subscribe("user.registered", func(handlerCtx context.Context, _ DomainEvent) error {
		gotLocale <- i18n.FromContext(handlerCtx)
		return nil
	})

	if err := pub.Conn().Flush(); err != nil {
		t.Fatalf("pub flush: %v", err)
	}
	if err := sub.Conn().Flush(); err != nil {
		t.Fatalf("sub flush: %v", err)
	}

	wantLocale := i18n.Locale("id-ID")
	pubCtx := i18n.WithLocale(context.Background(), wantLocale)

	if err := pub.Publish(pubCtx, natsRoundTripEvent{UserID: "u1", Email: "e@x"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	select {
	case got := <-gotLocale:
		if got != wantLocale {
			t.Errorf("handler-side locale = %q, want %q (publisher's request locale)", got, wantLocale)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not run within 2s")
	}
}

// TestNATSBus_LocalePropagation_NoLocale asserts the no-locale path is
// byte-clean: a publish from a ctx with no explicit locale does not
// emit LocaleHeader, and the consumer-side handler resolves its own
// process default. Behavior for locale-unaware publishers is preserved.
func TestNATSBus_LocalePropagation_NoLocale(t *testing.T) {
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

	// The handler reports whether a locale was EXPLICITLY propagated
	// (ok), independent of whatever the process default happens to be.
	gotOK := make(chan bool, 1)
	sub.Subscribe("user.registered", func(handlerCtx context.Context, _ DomainEvent) error {
		_, ok := i18n.FromContextOK(handlerCtx)
		gotOK <- ok
		return nil
	})
	if err := pub.Conn().Flush(); err != nil {
		t.Fatalf("pub flush: %v", err)
	}
	if err := sub.Conn().Flush(); err != nil {
		t.Fatalf("sub flush: %v", err)
	}

	if err := pub.Publish(context.Background(), natsRoundTripEvent{UserID: "u1"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	select {
	case ok := <-gotOK:
		if ok {
			t.Errorf("handler-side locale was explicitly set = %v, want false when publisher had no explicit locale", ok)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not run within 2s")
	}
}

// TestNATSBus_LocaleLocalBusParity asserts that LocalBus and NATSBus
// now have equivalent locale propagation behavior: when the publisher's
// ctx carries an explicit locale, both buses deliver that locale to the
// handler's ctx.
//
// LocalBus propagates locale by passing ctx through directly (it was
// always correct); NATSBus now matches it via the LocaleHeader
// envelope (the fix for that gap).
func TestNATSBus_LocaleLocalBusParity(t *testing.T) {
	wantLocale := i18n.Locale("id-ID")

	// ---- LocalBus path ----
	// Dispatch is keyed on event.EventName() (natsRoundTripEvent →
	// "user.registered"), so both buses subscribe under that name.
	localBus := New(newSilentLogger())
	localGot := make(chan i18n.Locale, 1)
	localBus.Subscribe("user.registered", func(ctx context.Context, _ DomainEvent) error {
		localGot <- i18n.FromContext(ctx)
		return nil
	})
	if err := localBus.Publish(i18n.WithLocale(context.Background(), wantLocale), natsRoundTripEvent{UserID: "u1"}); err != nil {
		t.Fatalf("LocalBus Publish: %v", err)
	}
	var localLocale i18n.Locale
	select {
	case localLocale = <-localGot:
	case <-time.After(2 * time.Second):
		t.Fatal("LocalBus handler did not run within 2s")
	}

	// ---- NATSBus path ----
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

	natsGot := make(chan i18n.Locale, 1)
	sub.Subscribe("user.registered", func(ctx context.Context, _ DomainEvent) error {
		natsGot <- i18n.FromContext(ctx)
		return nil
	})
	if err := sub.Conn().Flush(); err != nil {
		t.Fatalf("sub flush: %v", err)
	}
	if err := pub.Publish(i18n.WithLocale(context.Background(), wantLocale), natsRoundTripEvent{UserID: "u1"}); err != nil {
		t.Fatalf("NATSBus Publish: %v", err)
	}
	var natsLocale i18n.Locale
	select {
	case natsLocale = <-natsGot:
	case <-time.After(2 * time.Second):
		t.Fatal("NATSBus handler did not run within 2s")
	}

	if localLocale != wantLocale {
		t.Errorf("LocalBus handler locale = %q, want %q", localLocale, wantLocale)
	}
	if natsLocale != wantLocale {
		t.Errorf("NATSBus handler locale = %q, want %q", natsLocale, wantLocale)
	}
	if localLocale != natsLocale {
		t.Errorf("locale parity broken: LocalBus=%q NATSBus=%q", localLocale, natsLocale)
	}
}

// TestWithLocaleHeader_RestoresAValidLocaleOnly: the map-header
// helper the generated relay shim's interim path uses validates exactly
// like the NATS consumer — a BCP-47 tag is stamped, a missing or
// malformed one leaves ctx untouched.
func TestWithLocaleHeader_RestoresAValidLocaleOnly(t *testing.T) {
	t.Parallel()
	ctx := WithLocaleHeader(context.Background(), map[string]string{LocaleHeader: "id-ID"})
	if loc, ok := i18n.FromContextOK(ctx); !ok || loc != "id-ID" {
		t.Fatalf("locale = %q (set %v), want id-ID", loc, ok)
	}
	for _, headers := range []map[string]string{
		nil,
		{},
		{LocaleHeader: ""},
		{LocaleHeader: "en_US.UTF-8"},
		{LocaleHeader: "<script>"},
	} {
		parent := context.Background()
		if got := WithLocaleHeader(parent, headers); got != parent {
			t.Errorf("WithLocaleHeader(%v) changed ctx; want it untouched", headers)
		}
	}
}
