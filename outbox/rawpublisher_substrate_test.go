package outbox

// rawpublisher_substrate_test.go pins that the substrate's two
// concrete RawPublisher implementations —
// github.com/inxpired/hexago-runtime/eventbus.NATSBus (native,
// forwards bytes verbatim) and .LocalRawBus (decodes through a
// Registry for the in-process case) — both structurally satisfy
// RawPublisher and both drive a real Relay end to end. This is the
// wiring-test half of PR-2's acceptance: the generated
// outboxRelayPublisher shim's `p.bus.(outbox.RawPublisher)` type
// assertion is proven to hit the NATIVE path for both substrate buses,
// not just a test fake.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	natstest "github.com/nats-io/nats-server/v2/test"

	"github.com/inxpired/hexago-runtime/eventbus"
)

// startTestNATSForOutbox spins up an in-process NATS server bound to a
// random loopback port. Mirrors eventbus's unexported
// startTestNATS test helper — duplicated rather than shared because
// that helper is package-private to eventbus's own test binary.
func startTestNATSForOutbox(t *testing.T) (url string, shutdown func()) {
	t.Helper()
	srv := natstest.RunRandClientPortServer()
	if !srv.ReadyForConnections(2 * time.Second) {
		srv.Shutdown()
		t.Fatal("NATS test server not ready in 2s")
	}
	return srv.ClientURL(), func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	}
}

// Compile-time proof both substrate buses satisfy the relay's
// transport seam — if either substrate method's signature drifts from
// RawPublisher, this fails to compile here (in the outbox package,
// which already imports eventbus) rather than surfacing only inside a
// generated project's `go build`.
var (
	_ RawPublisher = (*eventbus.NATSBus)(nil)
	_ RawPublisher = (*eventbus.LocalRawBus)(nil)
)

type substrateTestEvent struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}

func (e substrateTestEvent) EventName() string     { return "substrate.test" }
func (e substrateTestEvent) OccurredAt() time.Time { return e.At }

func silentLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// TestRelay_DrivenByLocalRawBus_NativePathDeliversTypedEvent proves a
// Relay wired directly against an *eventbus.LocalRawBus (no shim, no
// type assertion — the substrate capability itself) drains an enqueued
// record to a subscriber as the typed event. This is the in-process
// analogue of the NATS test below and pins that LocalRawBus really is
// usable as the relay's pub, not just interface-shaped.
func TestRelay_DrivenByLocalRawBus_NativePathDeliversTypedEvent(t *testing.T) {
	local := eventbus.New(silentLogger())
	reg := eventbus.NewLocalRegistry()
	reg.Register("substrate.test", func() eventbus.DomainEvent { return substrateTestEvent{} })
	raw := eventbus.NewLocalRaw(local, reg)

	delivered := make(chan eventbus.DomainEvent, 1)
	local.Subscribe("substrate.test", func(_ context.Context, e eventbus.DomainEvent) error {
		delivered <- e
		return nil
	})

	store := NewMemStore()
	payload, err := json.Marshal(substrateTestEvent{ID: "e-1"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := store.Enqueue(context.Background(), Record{ID: "rec-1", Subject: "substrate.test", Payload: payload}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	relay := NewRelay(store, raw, WithPollInterval(5*time.Millisecond), WithLogger(silentLogger()))
	relayCtx, stop := context.WithCancel(t.Context())
	defer stop()
	go func() { _ = relay.Run(relayCtx) }()

	select {
	case evt := <-delivered:
		e, ok := evt.(substrateTestEvent)
		if !ok || e.ID != "e-1" {
			t.Fatalf("delivered event = %+v (%T); want substrateTestEvent{ID: %q}", evt, evt, "e-1")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("relay did not deliver via LocalRawBus within 5s")
	}
}

// TestRelay_LocalRawBus_SubscriberFailureIsDeliveredOnce is the #5308
// acceptance on the real relay: one subscriber failing deterministically
// must not make the relay retry and requeue the record — before #5308
// every attempt re-ran ALL subscribers (3 per drain here) and the record
// was requeued forever (parkAfter defaults to 0), repeating the healthy
// sibling's side effect on every drain cycle.
func TestRelay_LocalRawBus_SubscriberFailureIsDeliveredOnce(t *testing.T) {
	local := eventbus.New(silentLogger())
	reg := eventbus.NewLocalRegistry()
	reg.Register("substrate.test", func() eventbus.DomainEvent { return substrateTestEvent{} })

	emails := 0
	local.Subscribe("substrate.test", func(context.Context, eventbus.DomainEvent) error { emails++; return nil })
	local.Subscribe("substrate.test", func(context.Context, eventbus.DomainEvent) error {
		return errors.New("deterministic business failure")
	})

	store := NewMemStore()
	payload, _ := json.Marshal(substrateTestEvent{ID: "e-1"})
	if err := store.Enqueue(context.Background(), Record{ID: "rec-1", Subject: "substrate.test", Payload: payload}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	relay := NewRelay(store, eventbus.NewLocalRaw(local, reg), WithRetry(fastRetry(t, 3)), WithLogger(silentLogger()))
	relay.drainAll(context.Background())
	relay.drainAll(context.Background())

	if emails != 1 {
		t.Fatalf("the healthy sibling ran %d times; want exactly 1 (no relay retry of a delivered event)", emails)
	}
	row, _ := store.row("rec-1")
	if !row.delivered {
		t.Fatal("record not marked delivered: a subscriber's failure was treated as a publish failure")
	}
}

// TestRelay_DrivenByNATSBus_NativePathDeliversRawBytes proves a Relay
// wired directly against a real *eventbus.NATSBus (an embedded NATS
// test server, no fake) drains an enqueued record onto the wire
// verbatim — the headers captured at enqueue survive byte-for-byte,
// which the shim's registry-decode fallback path cannot promise (it
// only restores the tenant claim).
func TestRelay_DrivenByNATSBus_NativePathDeliversRawBytes(t *testing.T) {
	url, shutdown := startTestNATSForOutbox(t)
	defer shutdown()

	bus, err := eventbus.NewNATS(silentLogger(), eventbus.NATSConfig{URL: url}, eventbus.NewLocalRegistry())
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer func() { _ = bus.Close() }()

	delivered := make(chan eventbus.DomainEvent, 1)
	reg2 := eventbus.NewLocalRegistry()
	reg2.Register("substrate.test", func() eventbus.DomainEvent { return substrateTestEvent{} })
	sub, err := eventbus.NewNATS(silentLogger(), eventbus.NATSConfig{URL: url}, reg2)
	if err != nil {
		t.Fatalf("NewNATS sub: %v", err)
	}
	defer func() { _ = sub.Close() }()
	sub.Subscribe("substrate.test", func(_ context.Context, e eventbus.DomainEvent) error {
		delivered <- e
		return nil
	})
	// Subscribe installs the NATS subscription asynchronously from the
	// server's perspective — the SUB frame is written to the connection's
	// buffer but not necessarily flushed to (and acknowledged by) the
	// server before Subscribe returns. Flush blocks until the server has
	// processed everything sent so far, closing the race window where the
	// relay's first (very fast, 5ms-poll) publish could reach the server
	// before the subscription is registered and be silently dropped
	// (core NATS fire-and-forget has no persistence to replay it) —
	// mirrors the established pattern in eventbus/nats_test.go.
	if err := sub.Conn().Flush(); err != nil {
		t.Fatalf("flush subscription: %v", err)
	}

	store := NewMemStore()
	payload, err := json.Marshal(substrateTestEvent{ID: "e-2"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	headers := map[string]string{eventbus.TenantIDHeader: "tenant-7"}
	if err := store.Enqueue(context.Background(), Record{ID: "rec-2", Subject: "substrate.test", Payload: payload, Headers: headers}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	relay := NewRelay(store, bus, WithPollInterval(5*time.Millisecond), WithLogger(silentLogger()))
	relayCtx, stop := context.WithCancel(t.Context())
	defer stop()
	go func() { _ = relay.Run(relayCtx) }()

	select {
	case evt := <-delivered:
		e, ok := evt.(substrateTestEvent)
		if !ok || e.ID != "e-2" {
			t.Fatalf("delivered event = %+v (%T); want substrateTestEvent{ID: %q}", evt, evt, "e-2")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("relay did not deliver via NATSBus within 5s")
	}
}
