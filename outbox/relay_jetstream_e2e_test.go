package outbox

// relay_jetstream_e2e_test.go — the #4562 Phase 2 (PR-8) acceptance:
// the outbox relay drains to a JetStream-backed NATSBus, and a record is
// marked delivered ONLY on a broker PubAck — against a real
// JetStream-enabled embedded NATS server (the same in-process pattern as
// eventbus's tests; never an external broker or container job).
//
//   - Captured subject: relay publish → PubAck → MarkDelivered; the
//     stream durably stores the message with the enqueue-time headers +
//     the relay's Nats-Msg-Id stamp.
//   - Uncaptured subject: no PubAck → the record is REQUEUED, never
//     marked — the at-most-once "bytes accepted, broker dropped" window
//     core NATS leaves open is closed.
//   - Crash-before-mark duplicate: the re-publish is acked (so the relay
//     can finally mark) but the broker's Nats-Msg-Id dedup stores the
//     message exactly once.

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	natstest "github.com/nats-io/nats-server/v2/test"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/inxpired/hexago-runtime/eventbus"
)

// silentTestLogger discards all output — relay/bus diagnostics stay out
// of the test log.
func silentTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// startJetStreamServer runs an in-process JetStream-enabled NATS server
// on a random loopback port.
func startJetStreamServer(t *testing.T) (url string, shutdown func()) {
	t.Helper()
	opts := natstest.DefaultTestOptions
	opts.Port = -1
	opts.JetStream = true
	opts.StoreDir = t.TempDir()
	srv := natstest.RunServer(&opts)
	if !srv.ReadyForConnections(2 * time.Second) {
		srv.Shutdown()
		t.Fatal("JetStream NATS test server not ready in 2s")
	}
	return srv.ClientURL(), func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	}
}

// jetStreamBus wires a NATSBus exactly as the generated `--delivery
// jetstream` composition root does: JetStream stream over the project's
// event subjects, used by the relay as its RawPublisher.
func jetStreamBus(t *testing.T, url string, subjects []string) *eventbus.NATSBus {
	t.Helper()
	bus, err := eventbus.NewNATS(silentTestLogger(), eventbus.NATSConfig{
		URL: url,
		JetStream: &eventbus.JetStreamConfig{
			Stream:   "relay_e2e",
			Subjects: subjects,
		},
	}, eventbus.NewLocalRegistry())
	if err != nil {
		t.Fatalf("NewNATS (jetstream): %v", err)
	}
	t.Cleanup(func() { _ = bus.Close() })
	return bus
}

// jetStreamMsgs returns how many messages the stream currently stores.
func jetStreamMsgs(t *testing.T, url, stream string) uint64 {
	t.Helper()
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("connect (verifier): %v", err)
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := js.Stream(ctx, stream)
	if err != nil {
		t.Fatalf("lookup stream: %v", err)
	}
	info, err := s.Info(ctx)
	if err != nil {
		t.Fatalf("stream info: %v", err)
	}
	return info.State.Msgs
}

func TestRelay_JetStream_PubAckGatesMarkDelivered(t *testing.T) {
	url, shutdown := startJetStreamServer(t)
	defer shutdown()
	bus := jetStreamBus(t, url, []string{"payment.posted"})

	store := NewMemStore()
	if err := store.Enqueue(context.Background(), Record{
		ID:      "01E2EULID",
		Subject: "payment.posted",
		Payload: []byte(`{"amount":10}`),
		Headers: map[string]string{"traceparent": "00-e2e-e2e-01"},
	}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	relay := NewRelay(store, bus, WithRetry(fastRetry(t, 1)))
	relay.drainAll(context.Background())

	// PubAck received → the record is terminally delivered.
	if p := store.pending(); len(p) != 0 {
		t.Fatalf("%d record(s) still pending after PubAck'd drain, want 0", len(p))
	}
	if n := jetStreamMsgs(t, url, "relay_e2e"); n != 1 {
		t.Fatalf("stream stores %d message(s), want 1 (durably persisted before mark)", n)
	}

	// The stored message must carry the enqueue headers AND the relay's
	// per-record Nats-Msg-Id dedup stamp.
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := js.Stream(ctx, "relay_e2e")
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	raw, err := s.GetMsg(ctx, 1)
	if err != nil {
		t.Fatalf("GetMsg: %v", err)
	}
	if got := raw.Header.Get(MsgIDHeader); got != "01E2EULID" {
		t.Fatalf("stored %s = %q, want the record ULID", MsgIDHeader, got)
	}
	if got := raw.Header.Get("traceparent"); got != "00-e2e-e2e-01" {
		t.Fatalf("stored traceparent = %q, want the enqueue-time value", got)
	}
}

func TestRelay_JetStream_NoPubAckRequeuesNeverMarks(t *testing.T) {
	url, shutdown := startJetStreamServer(t)
	defer shutdown()
	// Stream captures a DIFFERENT subject than the record publishes to —
	// the broker will never ack, modeling a misconfigured/foreign stream.
	bus := jetStreamBus(t, url, []string{"captured.only"})

	store := NewMemStore()
	if err := store.Enqueue(context.Background(), Record{
		ID:      "01LOSTULID",
		Subject: "never.captured",
		Payload: []byte("x"),
	}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	relay := NewRelay(store, bus, WithRetry(fastRetry(t, 1)), WithLogger(silentTestLogger()))
	relay.drainAll(context.Background())

	row, ok := store.row("01LOSTULID")
	if !ok {
		t.Fatal("record vanished from the store")
	}
	if row.delivered {
		t.Fatal("record marked delivered without a PubAck — the durability gate is broken")
	}
	if row.rec.Attempts != 1 {
		t.Fatalf("Attempts = %d after one failed drain, want 1 (requeued)", row.rec.Attempts)
	}
}

func TestRelay_JetStream_CrashBeforeMarkDuplicateCollapsesAtBroker(t *testing.T) {
	url, shutdown := startJetStreamServer(t)
	defer shutdown()
	bus := jetStreamBus(t, url, []string{"order.placed"})

	// MarkDelivered fails once — publish succeeded, mark "crashed", the
	// record is re-served and re-published on the next drain. The
	// nanosecond lease TTL makes the crashed drain's lease expire
	// immediately, so the recovery drain re-claims without waiting.
	store := &flakyMarkStore{MemStore: NewMemStore(WithLeaseTTL(time.Nanosecond)), failMarks: 1}
	if err := store.Enqueue(context.Background(), Record{
		ID:      "01DUPULID",
		Subject: "order.placed",
		Payload: []byte("{}"),
	}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	relay := NewRelay(store, bus, WithRetry(fastRetry(t, 1)), WithLogger(silentTestLogger()))
	relay.drainAll(context.Background()) // publish OK, mark fails
	time.Sleep(time.Millisecond)         // nanosecond lease is now expired
	relay.drainAll(context.Background()) // re-publish (broker dedup) + mark OK

	if p := store.pending(); len(p) != 0 {
		t.Fatalf("%d record(s) still pending after recovery drain, want 0", len(p))
	}
	if n := jetStreamMsgs(t, url, "relay_e2e"); n != 1 {
		t.Fatalf("stream stores %d message(s) for one record, want 1 (Nats-Msg-Id dedup collapses the crash duplicate)", n)
	}
}
