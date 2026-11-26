package outbox

// enqueuebus_headers_test.go — the propagation headers an outbox record
// carries must match what a direct publish would have put on the wire
// (#5438): switching a project to --delivery outbox|jetstream must not
// silently change what its consumers observe. Before #5438 the request
// locale was dropped at enqueue, so consumers rendered in the process
// default locale.

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/inxpired/hexago-runtime/eventbus"
	"github.com/inxpired/hexago-runtime/i18n"
	"github.com/inxpired/hexago-runtime/intersvcauth"
)

func TestEnqueueBus_PublishCapturesExplicitLocale(t *testing.T) {
	store := NewMemStore()
	bus := NewEnqueueBus(&fakeBus{}, store)

	ctx := i18n.WithLocale(context.Background(), "id")
	if err := bus.Publish(ctx, testEvent{Name: "e", When: time.Unix(1, 0)}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if got := store.pending()[0].Headers[eventbus.LocaleHeader]; got != "id" {
		t.Fatalf("stored %s = %q, want %q (#5438: the request locale must survive the outbox)", eventbus.LocaleHeader, got, "id")
	}
}

// Only an explicitly resolved request locale crosses the hop — the
// process default never does, matching NATSBus.Publish.
func TestEnqueueBus_PublishDoesNotCaptureTheDefaultLocale(t *testing.T) {
	store := NewMemStore()
	bus := NewEnqueueBus(&fakeBus{}, store)
	if err := bus.Publish(context.Background(), testEvent{Name: "e", When: time.Unix(1, 0)}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if _, ok := store.pending()[0].Headers[eventbus.LocaleHeader]; ok {
		t.Fatalf("the process default locale was captured: %v", store.pending()[0].Headers)
	}
}

// TestEnqueueBus_HeaderParityWithNATSPublish: every propagation header a
// direct NATSBus.Publish writes for a request context is also captured at
// enqueue, with the same value. (The request deadline is the one
// deliberate exception — see #5117 — and this context carries none.)
func TestEnqueueBus_HeaderParityWithNATSPublish(t *testing.T) {
	url, shutdown := startTestNATSForOutbox(t)
	defer shutdown()

	reg := eventbus.NewLocalRegistry()
	reg.Register("parity.event", func() eventbus.DomainEvent { return parityEvent{} })
	pub, err := eventbus.NewNATS(silentLogger(), eventbus.NATSConfig{URL: url}, reg)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer func() { _ = pub.Close() }()

	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer nc.Close()
	sub, err := nc.SubscribeSync("parity.event")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	ctx := intersvcauth.WithTenantContext(context.Background(), "tenant-7")
	ctx = i18n.WithLocale(ctx, "id-ID")

	if err := pub.Publish(ctx, parityEvent{}); err != nil {
		t.Fatalf("NATSBus.Publish: %v", err)
	}
	msg, err := sub.NextMsg(5 * time.Second)
	if err != nil {
		t.Fatalf("no message on the wire: %v", err)
	}

	store := NewMemStore()
	if err := NewEnqueueBus(&fakeBus{}, store).Publish(ctx, parityEvent{}); err != nil {
		t.Fatalf("EnqueueBus.Publish: %v", err)
	}
	captured := store.pending()[0].Headers

	for key := range msg.Header {
		if key == eventbus.DeadlineHeader {
			continue
		}
		if got, want := captured[key], msg.Header.Get(key); got != want {
			t.Errorf("header %s: captured at enqueue = %q, direct publish = %q (#5438: the outbox must carry what a direct publish carries)", key, got, want)
		}
	}
	if len(msg.Header) == 0 {
		t.Fatal("positive control: the direct publish carried no headers, so the parity check compared nothing")
	}
}

type parityEvent struct{}

func (parityEvent) EventName() string     { return "parity.event" }
func (parityEvent) OccurredAt() time.Time { return time.Unix(1, 0) }

// TestRelay_LocalRawBus_RestoresTheEnqueueTimeLocale is the in-process
// path end to end: enqueue under a request locale, drain through the relay
// into a LocalRawBus, and the subscriber resolves that locale.
func TestRelay_LocalRawBus_RestoresTheEnqueueTimeLocale(t *testing.T) {
	local := eventbus.New(silentLogger())
	reg := eventbus.NewLocalRegistry()
	reg.Register("substrate.test", func() eventbus.DomainEvent { return substrateTestEvent{} })

	var seen i18n.Locale
	var ok bool
	local.Subscribe("substrate.test", func(ctx context.Context, _ eventbus.DomainEvent) error {
		seen, ok = i18n.FromContextOK(ctx)
		return nil
	})

	store := NewMemStore()
	ebus := NewEnqueueBus(local, store)
	if err := ebus.Publish(i18n.WithLocale(context.Background(), "id"), substrateTestEvent{ID: "e-1"}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	relay := NewRelay(store, eventbus.NewLocalRaw(local, reg), WithRetry(fastRetry(t, 1)), WithLogger(silentLogger()))
	relay.drainAll(context.Background())

	if !ok || seen != "id" {
		t.Fatalf("subscriber locale = (%q, %v); want (\"id\", true) — #5438: the relayed event lost the request locale", seen, ok)
	}
}
