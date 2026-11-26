package eventbus

// Tests for #2437 (obs-eventbus-01) and #2451 (sec-eventbus-01).
//
// #2437: degraded-mode WarnContext must be emitted at most once per bus
//   instance regardless of how many messages carry a plaintext TenantIDHeader.
//   The log-flood is observable via a counting slog handler.
//
// #2451: when IntersvcSigner is configured, the plaintext TenantIDHeader
//   must NOT appear on the wire because the consumer ignores it in signed mode.
//   A raw NATS subscriber inspects the actual message headers to verify absence.

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// secTestEvent is a minimal DomainEvent for #2451 wire-header tests.
// EventName returns "sec.test.event" so it doesn't conflict with
// natsRoundTripEvent ("user.registered") used in other tests.
type secTestEvent struct {
	Payload string `json:"payload"`
}

func (e secTestEvent) EventName() string     { return "sec.test.event" }
func (e secTestEvent) OccurredAt() time.Time { return time.Time{} }

// countingHandler is a slog.Handler that counts how many times a log
// record containing needle in its message is emitted.
type countingHandler struct {
	needle string
	count  atomic.Int64
	inner  slog.Handler
}

func newCountingHandler(needle string, w *bytes.Buffer) *countingHandler {
	return &countingHandler{
		needle: needle,
		inner:  slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}),
	}
}

func (h *countingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(ctx, level)
}

func (h *countingHandler) Handle(ctx context.Context, r slog.Record) error {
	if strings.Contains(r.Message, h.needle) {
		h.count.Add(1)
	}
	return h.inner.Handle(ctx, r)
}

func (h *countingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &countingHandler{needle: h.needle, inner: h.inner.WithAttrs(attrs)}
}

func (h *countingHandler) WithGroup(name string) slog.Handler {
	return &countingHandler{needle: h.needle, inner: h.inner.WithGroup(name)}
}

// TestExtractVerifiedTenantID_DegradedMode_WarnOnce asserts #2437:
// when N messages arrive carrying a plaintext TenantIDHeader and no
// IntersvcVerifier is configured, the warn log is emitted AT MOST ONCE
// per NATSBus instance — not N times — regardless of how many messages
// are processed.
//
// FAILS before fix: each message emits its own WarnContext → count > 1.
func TestExtractVerifiedTenantID_DegradedMode_WarnOnce(t *testing.T) {
	const needle = "NATS tenant ID accepted from plaintext header"
	const messageCount = 5

	var logBuf bytes.Buffer
	counter := newCountingHandler(needle, &logBuf)
	logger := slog.New(counter)

	b := &NATSBus{logger: logger}

	headers := nats.Header{}
	headers.Set(TenantIDHeader, "test-tenant")

	for range messageCount {
		_, _ = b.extractVerifiedTenantID(context.Background(), headers, "test.event", time.Time{})
	}

	got := counter.count.Load()
	if got > 1 {
		t.Errorf("degraded-mode warn emitted %d times for %d messages; want ≤1 (log-flood #2437)", got, messageCount)
	}
	if got == 0 {
		t.Error("degraded-mode warn was never emitted; want exactly 1 on the first message")
	}
}

// TestNATSBus_SignedMode_PlaintextHeaderAbsentOnWire asserts #2451:
// when IntersvcSigner is configured, the plaintext TenantIDHeader must
// NOT be present on the NATS message wire payload. The consumer ignores
// it in signed mode anyway, but its presence leaks tenant claims in
// cleartext to anyone with '>' subscribe rights on the cluster.
//
// FAILS before fix: injectTenantID runs unconditionally, so the raw
// message always carries X-Hexago-Tenant-ID even in signed mode.
func TestNATSBus_SignedMode_PlaintextHeaderAbsentOnWire(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	key := makeTestKey(0x55)
	signer, err := intersvcauth.NewJWTSigner(key)
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}

	registry := NewLocalRegistry()
	registry.Register("sec.test.event", func() DomainEvent { return secTestEvent{} })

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

	// Use a raw NATS subscriber (not NATSBus) so we see the actual
	// wire message headers without any consumer-side processing.
	rawConn, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("raw connect: %v", err)
	}
	defer rawConn.Drain() //nolint:errcheck

	rawMsgCh := make(chan *nats.Msg, 1)
	sub, err := rawConn.Subscribe("sec.test.event", func(msg *nats.Msg) {
		rawMsgCh <- msg
	})
	if err != nil {
		t.Fatalf("raw subscribe: %v", err)
	}
	defer sub.Unsubscribe() //nolint:errcheck

	if err := pub.Conn().Flush(); err != nil {
		t.Fatalf("pub flush: %v", err)
	}
	if err := rawConn.Flush(); err != nil {
		t.Fatalf("raw flush: %v", err)
	}

	pubCtx := intersvcauth.WithTenantContext(context.Background(), "secret-tenant")
	if err := pub.Publish(pubCtx, secTestEvent{Payload: "p1"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	var rawMsg *nats.Msg
	select {
	case rawMsg = <-rawMsgCh:
	case <-time.After(3 * time.Second):
		t.Fatal("raw subscriber did not receive message within 3s")
	}

	// The signed auth header must be present (signer is configured).
	if rawMsg.Header.Get(TenantAuthHeader) == "" {
		t.Error("TenantAuthHeader (signed JWT) absent on wire; expected it to be present in signed mode")
	}

	// The PLAINTEXT tenant header must be ABSENT when a signer is configured.
	if got := rawMsg.Header.Get(TenantIDHeader); got != "" {
		t.Errorf("TenantIDHeader (plaintext) = %q on wire; want absent in signed mode (#2451)", got)
	}

	// Sanity: the payload decodes to the published event.
	var ev secTestEvent
	if err := json.Unmarshal(rawMsg.Data, &ev); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if ev.Payload != "p1" {
		t.Errorf("payload Payload = %q, want %q", ev.Payload, "p1")
	}
}
