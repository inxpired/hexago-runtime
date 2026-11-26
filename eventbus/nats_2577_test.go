package eventbus

// Regression tests for #2577: NATSBus.Subscribe must use QueueSubscribe
// when NATSConfig.QueueGroup is set so that multi-replica deployments
// process each message exactly once (not N times).

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// queueTestEvent is a minimal domain event used exclusively in the
// queue-subscription regression tests.
type queueTestEvent struct {
	ID string `json:"id"`

	occurredAt time.Time
}

func (e queueTestEvent) EventName() string     { return "queue.test.event" }
func (e queueTestEvent) OccurredAt() time.Time { return e.occurredAt }

// TestNATSBus_QueueSubscribe_OnlyOneReplicaHandlesEachMessage asserts the
// core requirement of issue #2577: when two NATSBus instances share the
// same QueueGroup, each published message is delivered to exactly one of
// them (not both). The test confirms that across N publishes the combined
// handler invocation count equals N (not 2N).
//
// Before the fix NATSBus used nc.Subscribe for ALL subscriptions,
// regardless of QueueGroup. Both instances received every message, so
// the total call count was 2N.
func TestNATSBus_QueueSubscribe_OnlyOneReplicaHandlesEachMessage(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("queue.test.event", func() DomainEvent { return queueTestEvent{} })

	const queueGroup = "test-service"
	const numMessages = 5

	// Two "replicas" — two independent NATSBus instances with the same
	// QueueGroup simulating two running copies of the same service.
	replica1, err := NewNATS(newSilentLogger(), NATSConfig{URL: url, QueueGroup: queueGroup, FailFast: true}, registry)
	if err != nil {
		t.Fatalf("NewNATS replica1: %v", err)
	}
	defer replica1.Close()

	replica2, err := NewNATS(newSilentLogger(), NATSConfig{URL: url, QueueGroup: queueGroup, FailFast: true}, registry)
	if err != nil {
		t.Fatalf("NewNATS replica2: %v", err)
	}
	defer replica2.Close()

	// Separate publisher — no queue group on publish side.
	pub, err := NewNATS(newSilentLogger(), NATSConfig{URL: url, FailFast: true}, registry)
	if err != nil {
		t.Fatalf("NewNATS pub: %v", err)
	}
	defer pub.Close()

	var totalCalls atomic.Int64
	handler := func(_ context.Context, _ DomainEvent) error {
		totalCalls.Add(1)
		return nil
	}
	replica1.Subscribe("queue.test.event", handler)
	replica2.Subscribe("queue.test.event", handler)

	// Give NATS time to register both subscriptions on the server.
	time.Sleep(100 * time.Millisecond)

	ctx := context.Background()
	for i := range numMessages {
		ev := queueTestEvent{ID: "msg-" + string(rune('A'+i)), occurredAt: time.Now()}
		if err := pub.Publish(ctx, ev); err != nil {
			t.Fatalf("Publish %d: %v", i, err)
		}
	}

	// Allow delivery time.
	deadline := time.Now().Add(3 * time.Second)
	for totalCalls.Load() < numMessages && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}

	got := totalCalls.Load()
	// With QueueSubscribe exactly one replica handles each message → total == numMessages.
	// Without the fix (plain Subscribe) both replicas fire → total == 2*numMessages.
	if got != numMessages {
		t.Errorf("total handler calls: got %d, want %d (queue semantics: exactly one replica per message)", got, numMessages)
	}
}

// TestNATSBus_Subscribe_BothReplicasReceiveWithoutQueueGroup asserts the
// backward-compatible behavior: when QueueGroup is empty, both subscribers
// receive every message (fan-out / broadcast semantics). This documents
// and pins the pre-existing single-replica / plain-Subscribe path.
func TestNATSBus_Subscribe_BothReplicasReceiveWithoutQueueGroup(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("queue.test.event", func() DomainEvent { return queueTestEvent{} })

	const numMessages = 3

	// Two subscribers — no QueueGroup → fan-out.
	sub1, err := NewNATS(newSilentLogger(), NATSConfig{URL: url, FailFast: true}, registry)
	if err != nil {
		t.Fatalf("NewNATS sub1: %v", err)
	}
	defer sub1.Close()

	sub2, err := NewNATS(newSilentLogger(), NATSConfig{URL: url, FailFast: true}, registry)
	if err != nil {
		t.Fatalf("NewNATS sub2: %v", err)
	}
	defer sub2.Close()

	pub, err := NewNATS(newSilentLogger(), NATSConfig{URL: url, FailFast: true}, registry)
	if err != nil {
		t.Fatalf("NewNATS pub: %v", err)
	}
	defer pub.Close()

	var totalCalls atomic.Int64
	handler := func(_ context.Context, _ DomainEvent) error {
		totalCalls.Add(1)
		return nil
	}
	sub1.Subscribe("queue.test.event", handler)
	sub2.Subscribe("queue.test.event", handler)

	time.Sleep(100 * time.Millisecond)

	ctx := context.Background()
	for i := range numMessages {
		ev := queueTestEvent{ID: "bcast-" + string(rune('A'+i)), occurredAt: time.Now()}
		if err := pub.Publish(ctx, ev); err != nil {
			t.Fatalf("Publish %d: %v", i, err)
		}
	}

	// Allow delivery.
	deadline := time.Now().Add(3 * time.Second)
	for totalCalls.Load() < int64(2*numMessages) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}

	got := totalCalls.Load()
	// Fan-out: both subscribers receive each message → total == 2*numMessages.
	if got != int64(2*numMessages) {
		t.Errorf("total handler calls (fan-out): got %d, want %d", got, 2*numMessages)
	}
}
