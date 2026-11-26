package eventbus

// nats_publishraw_test.go pins NATSBus.PublishRaw: the native
// transport-level raw-publish seam the transactional-outbox Relay
// drives (github.com/inxpired/hexago-runtime/outbox.RawPublisher).

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// TestNATSBus_PublishRaw_DeliversPayloadAndHeadersVerbatim pins the
// core promise of the raw seam: bytes and headers captured at enqueue
// time reach the wire UNCHANGED — no JSON re-encode, no header
// re-derivation. A raw nats.Conn subscription (bypassing the
// Registry-decoding NATSBus.Subscribe path entirely) observes the
// message directly.
func TestNATSBus_PublishRaw_DeliversPayloadAndHeadersVerbatim(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer func() { _ = bus.Close() }()

	rawConn, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("raw nats.Connect: %v", err)
	}
	defer rawConn.Close()

	got := make(chan *nats.Msg, 1)
	sub, err := rawConn.Subscribe("outbox.raw.test", func(m *nats.Msg) { got <- m })
	if err != nil {
		t.Fatalf("raw subscribe: %v", err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := rawConn.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	payload := []byte(`{"id":"r-1","not":"re-encoded"}`)
	headers := map[string]string{
		"X-Hexago-Tenant-ID": "tenant-9",
		"traceparent":        "00-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-bbbbbbbbbbbbbbbb-01",
	}
	if err := bus.PublishRaw(context.Background(), "outbox.raw.test", payload, headers); err != nil {
		t.Fatalf("PublishRaw: %v", err)
	}

	select {
	case msg := <-got:
		if string(msg.Data) != string(payload) {
			t.Errorf("payload = %q, want %q (must forward verbatim, no re-marshal)", msg.Data, payload)
		}
		for k, want := range headers {
			if got := msg.Header.Get(k); got != want {
				t.Errorf("header %q = %q, want %q", k, got, want)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("raw subscriber did not receive the message within 5s")
	}
}

// TestNATSBus_PublishRaw_NoHeadersOK pins the nil/empty-headers case —
// a record enqueued with no captured propagation context (the common
// fire-and-forget shape; see outbox.captureHeaders) must still publish
// cleanly with no headers attached.
func TestNATSBus_PublishRaw_NoHeadersOK(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer func() { _ = bus.Close() }()

	rawConn, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("raw nats.Connect: %v", err)
	}
	defer rawConn.Close()

	got := make(chan *nats.Msg, 1)
	sub, err := rawConn.Subscribe("outbox.raw.noheaders", func(m *nats.Msg) { got <- m })
	if err != nil {
		t.Fatalf("raw subscribe: %v", err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := rawConn.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	if err := bus.PublishRaw(context.Background(), "outbox.raw.noheaders", []byte(`{}`), nil); err != nil {
		t.Fatalf("PublishRaw(nil headers): %v", err)
	}
	select {
	case msg := <-got:
		if string(msg.Data) != "{}" {
			t.Errorf("payload = %q, want %q", msg.Data, "{}")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("raw subscriber did not receive the message within 5s")
	}
}

// TestNATSBus_PublishRaw_OnClosedConnectionErrors mirrors
// TestNATSBus_Publish_OnClosedConnection for the raw path — a closed
// nats.Conn must surface the connection error so the outbox Relay
// treats the attempt as failed (requeue) instead of silently marking
// the record delivered.
func TestNATSBus_PublishRaw_OnClosedConnectionErrors(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	bus.Conn().Close()

	if err := bus.PublishRaw(context.Background(), "outbox.raw.closed", []byte(`{}`), nil); err == nil {
		t.Fatal("expected PublishRaw error on closed NATS connection, got nil")
	}
}

// TestNATSBus_PublishRaw_ExpiredContextReturnsError is the deliberate
// DIVERGENCE from Publish's already-expired-context contract: Publish
// swallows the error (returns nil, logs a Warn) because it is called
// by request-scoped code where "silently skip" is correct; PublishRaw
// must return a non-nil error so the outbox Relay's retry.Do treats
// the attempt as failed and requeues the record rather than marking a
// never-sent message delivered.
func TestNATSBus_PublishRaw_ExpiredContextReturnsError(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer func() { _ = bus.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err = bus.PublishRaw(ctx, "outbox.raw.expired", []byte(`{}`), nil)
	if err == nil {
		t.Fatal("PublishRaw(cancelled ctx) = nil, want a non-nil error (must not be silently treated as delivered)")
	}
	if !strings.Contains(err.Error(), "context canceled") {
		t.Errorf("PublishRaw(cancelled ctx) error = %v, want it to surface ctx.Err()", err)
	}
}
