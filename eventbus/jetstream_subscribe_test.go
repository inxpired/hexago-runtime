package eventbus

// jetstream_subscribe_test.go — the durable-consumer subscribe side of
// #4562 Phase 2 (design §5, §8 PR-9), against a JetStream-enabled
// embedded NATS server:
//
//   - Subscribe under a JetStream config binds a durable consumer:
//     handler success acks (no redelivery), a handler-down window
//     REPLAYS on recovery (the end-to-end at-most-once residual), a
//     transient handler error naks and redelivers, and a permanent
//     failure (undecodable payload) terms without poisoning the stream.
//   - The durable name derivation keeps queue-group semantics (distinct
//     groups → each gets every message; shared group → load-balanced).

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// jsSubBus builds a JetStream NATSBus with the given queue group and a
// registry that decodes "user.registered" as natsRoundTripEvent.
func jsSubBus(t *testing.T, url, stream, queueGroup string) *NATSBus {
	t.Helper()
	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })
	bus, err := NewNATS(newSilentLogger(), NATSConfig{
		URL:        url,
		QueueGroup: queueGroup,
		JetStream: &JetStreamConfig{
			Stream:   stream,
			Subjects: []string{"user.registered"},
		},
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS (jetstream): %v", err)
	}
	t.Cleanup(func() { _ = bus.Close() })
	return bus
}

func TestNATSBus_JetStream_SubscribeDeliversAndAcks(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()
	bus := jsSubBus(t, url, "sub_ack", "svc")

	got := make(chan DomainEvent, 4)
	bus.Subscribe("user.registered", func(_ context.Context, e DomainEvent) error {
		got <- e
		return nil
	})

	if err := bus.PublishRaw(context.Background(), "user.registered", []byte(`{"user_id":"u1","email":"a@b.c"}`), nil); err != nil {
		t.Fatalf("PublishRaw: %v", err)
	}

	select {
	case e := <-got:
		if e.(natsRoundTripEvent).UserID != "u1" {
			t.Fatalf("delivered UserID = %q, want u1", e.(natsRoundTripEvent).UserID)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("durable consumer did not deliver within 10s")
	}
	// Acked → no redelivery.
	select {
	case e := <-got:
		t.Fatalf("unexpected redelivery of an acked message: %+v", e)
	case <-time.After(1500 * time.Millisecond):
	}
}

// TestNATSBus_JetStream_HandlerDownWindowReplaysOnRecovery is THE PR-9
// acceptance: a message published while NO consumer is online replays
// when a consumer binds — the end-to-end closure of the at-most-once
// residual (core NATS silently dropped it; the outbox alone only made
// the PUBLISH durable).
func TestNATSBus_JetStream_HandlerDownWindowReplaysOnRecovery(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	// Publisher-only bus: stores the event in the stream while no
	// consumer exists anywhere.
	pub := jsSubBus(t, url, "replay", "svc")
	if err := pub.PublishRaw(context.Background(), "user.registered", []byte(`{"user_id":"missed","email":"m@b.c"}`), nil); err != nil {
		t.Fatalf("PublishRaw while consumer down: %v", err)
	}

	// The "recovered" consumer binds AFTER the publish — DeliverAll on
	// first durable creation replays from the stream start.
	sub := jsSubBus(t, url, "replay", "svc")
	got := make(chan DomainEvent, 4)
	sub.Subscribe("user.registered", func(_ context.Context, e DomainEvent) error {
		got <- e
		return nil
	})

	select {
	case e := <-got:
		if e.(natsRoundTripEvent).UserID != "missed" {
			t.Fatalf("replayed UserID = %q, want the missed message", e.(natsRoundTripEvent).UserID)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("missed delivery did not replay to the recovered consumer within 10s")
	}
}

// TestNATSBus_JetStream_DurableProgressSurvivesConsumerRestart pins the
// second half of replay: an EXISTING durable resumes from its ack
// floor, so a restart neither re-processes acked messages nor skips
// ones that arrived during the downtime window.
func TestNATSBus_JetStream_DurableProgressSurvivesConsumerRestart(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	// Generation 1: consume + ack message 1, then go down.
	gen1 := jsSubBus(t, url, "progress", "svc")
	got1 := make(chan DomainEvent, 4)
	gen1.Subscribe("user.registered", func(_ context.Context, e DomainEvent) error {
		got1 <- e
		return nil
	})
	if err := gen1.PublishRaw(context.Background(), "user.registered", []byte(`{"user_id":"one","email":"1@b.c"}`), nil); err != nil {
		t.Fatalf("PublishRaw #1: %v", err)
	}
	select {
	case <-got1:
	case <-time.After(10 * time.Second):
		t.Fatal("gen1 did not receive message 1")
	}
	if err := gen1.Close(); err != nil {
		t.Fatalf("close gen1: %v", err)
	}

	// Message 2 lands while the consumer is down.
	pub := jsSubBus(t, url, "progress", "pub-only")
	if err := pub.PublishRaw(context.Background(), "user.registered", []byte(`{"user_id":"two","email":"2@b.c"}`), nil); err != nil {
		t.Fatalf("PublishRaw #2: %v", err)
	}

	// Generation 2 (same queue group → same durable): must receive
	// EXACTLY message 2 — 1 is acked history, 2 is the missed window.
	gen2 := jsSubBus(t, url, "progress", "svc")
	got2 := make(chan DomainEvent, 4)
	gen2.Subscribe("user.registered", func(_ context.Context, e DomainEvent) error {
		got2 <- e
		return nil
	})
	select {
	case e := <-got2:
		if id := e.(natsRoundTripEvent).UserID; id != "two" {
			t.Fatalf("restarted durable delivered %q, want the missed message \"two\" (ack floor violated)", id)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("missed message did not deliver to the restarted durable within 10s")
	}
	select {
	case e := <-got2:
		t.Fatalf("unexpected extra delivery after restart: %+v (acked message re-served?)", e)
	case <-time.After(1500 * time.Millisecond):
	}
}

func TestNATSBus_JetStream_NakRedeliversTransientHandlerFailure(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()
	bus := jsSubBus(t, url, "nakcase", "svc")

	var calls atomic.Int32
	done := make(chan struct{}, 1)
	bus.Subscribe("user.registered", func(_ context.Context, _ DomainEvent) error {
		if calls.Add(1) == 1 {
			return context.DeadlineExceeded // transient failure on first delivery
		}
		done <- struct{}{}
		return nil
	})

	if err := bus.PublishRaw(context.Background(), "user.registered", []byte(`{"user_id":"retry","email":"r@b.c"}`), nil); err != nil {
		t.Fatalf("PublishRaw: %v", err)
	}

	// The nak (with jsNakDelay pacing) must redeliver and succeed.
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatalf("nak'd message not redelivered within 15s (calls=%d)", calls.Load())
	}
	if got := calls.Load(); got < 2 {
		t.Fatalf("handler called %d time(s), want >= 2 (initial + redelivery)", got)
	}
}

// TestNATSBus_JetStream_TermOnUndecodablePayload pins the
// permanent-failure branch: bytes that can never decode are Term'd —
// no handler dispatch, no redelivery loop — and the stream keeps
// flowing (a subsequent good message still delivers).
func TestNATSBus_JetStream_TermOnUndecodablePayload(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()
	bus := jsSubBus(t, url, "termcase", "svc")

	got := make(chan DomainEvent, 4)
	bus.Subscribe("user.registered", func(_ context.Context, e DomainEvent) error {
		got <- e
		return nil
	})

	if err := bus.PublishRaw(context.Background(), "user.registered", []byte(`{{{not json`), nil); err != nil {
		t.Fatalf("PublishRaw (garbage): %v", err)
	}
	if err := bus.PublishRaw(context.Background(), "user.registered", []byte(`{"user_id":"good","email":"g@b.c"}`), nil); err != nil {
		t.Fatalf("PublishRaw (good): %v", err)
	}

	select {
	case e := <-got:
		if id := e.(natsRoundTripEvent).UserID; id != "good" {
			t.Fatalf("delivered %q, want only the decodable message", id)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("good message did not deliver — undecodable predecessor blocked the stream?")
	}
	// The garbage message must not keep redelivering (Term is terminal).
	select {
	case e := <-got:
		t.Fatalf("unexpected delivery after term: %+v", e)
	case <-time.After(1500 * time.Millisecond):
	}
}

// TestNATSBus_JetStream_DistinctQueueGroupsEachReceive pins the #3451
// cross-context fan-in mapping onto durables: two buses with DIFFERENT
// queue groups (distinct durables) each receive every message.
func TestNATSBus_JetStream_DistinctQueueGroupsEachReceive(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	busA := jsSubBus(t, url, "fanin", "ctx-a")
	busB := jsSubBus(t, url, "fanin", "ctx-b")

	gotA := make(chan DomainEvent, 4)
	gotB := make(chan DomainEvent, 4)
	busA.Subscribe("user.registered", func(_ context.Context, e DomainEvent) error { gotA <- e; return nil })
	busB.Subscribe("user.registered", func(_ context.Context, e DomainEvent) error { gotB <- e; return nil })

	if err := busA.PublishRaw(context.Background(), "user.registered", []byte(`{"user_id":"both","email":"b@b.c"}`), nil); err != nil {
		t.Fatalf("PublishRaw: %v", err)
	}

	for name, ch := range map[string]chan DomainEvent{"ctx-a": gotA, "ctx-b": gotB} {
		select {
		case <-ch:
		case <-time.After(10 * time.Second):
			t.Fatalf("queue group %s did not receive the message (durable identity collision?)", name)
		}
	}
}

func TestJSDurableName_SanitizesAndScopesByGroup(t *testing.T) {
	t.Parallel()
	if got := jsDurableName("billing-svc", "payment.posted"); got != "billing-svc_payment_posted" {
		t.Fatalf("jsDurableName = %q", got)
	}
	if got := jsDurableName("", "user.registered"); got != "user_registered" {
		t.Fatalf("jsDurableName (no group) = %q", got)
	}
	if a, b := jsDurableName("ctx-a", "e.v"), jsDurableName("ctx-b", "e.v"); a == b {
		t.Fatalf("distinct groups produced the same durable %q — cross-context stealing", a)
	}
}
