package outbox

// relay_deadline_5117_test.go — an outbox record must not carry the
// producing request's deadline (#5117). The deadline is absolute: a record
// relayed after it passed (a relay backoff, a broker outage, a consumer
// that was down) arrived with an already-expired context, the consumer
// treated it as a permanent failure, and JetStream Term'd it — the event
// was lost while the business write it described stayed committed.

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/eventbus"
	"github.com/inxpired/hexago-runtime/intersvcauth"
)

func TestEnqueueBus_PublishDoesNotPersistTheRequestDeadline(t *testing.T) {
	store := NewMemStore()
	bus := NewEnqueueBus(&fakeBus{}, store)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ctx = intersvcauth.WithTenantContext(ctx, "tenant-42")
	if err := bus.Publish(ctx, testEvent{Name: "e", When: time.Unix(1, 0)}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	h := store.pending()[0].Headers
	if _, ok := h[eventbus.DeadlineHeader]; ok {
		t.Fatalf("the request deadline was persisted with the record: %v (#5117)", h)
	}
	if h[eventbus.TenantIDHeader] != "tenant-42" {
		t.Fatalf("tenant header = %q, want tenant-42 (the other propagation headers are still captured)", h[eventbus.TenantIDHeader])
	}
}

// A record persisted before #5117 still carries the header; the relay
// strips it on the way out, without mutating the stored record.
func TestPublishHeaders_StripsAStoredDeadline(t *testing.T) {
	rec := Record{ID: "01LEGACY", Headers: map[string]string{
		eventbus.DeadlineHeader: "1",
		eventbus.TenantIDHeader: "t",
	}}
	h := publishHeaders(rec)
	if _, ok := h[eventbus.DeadlineHeader]; ok {
		t.Fatalf("publishHeaders forwarded a stored deadline: %v", h)
	}
	if h[eventbus.TenantIDHeader] != "t" || h[MsgIDHeader] != "01LEGACY" {
		t.Fatalf("publishHeaders = %v; want the tenant and the Nats-Msg-Id kept", h)
	}
	if rec.Headers[eventbus.DeadlineHeader] != "1" {
		t.Fatal("publishHeaders mutated the stored record")
	}
}

// jsDeadlineSubscriber binds a durable JetStream consumer for
// substrate.test on the relay_e2e stream and reports each delivery.
func jsDeadlineSubscriber(t *testing.T, url string) <-chan struct{} {
	t.Helper()
	reg := eventbus.NewLocalRegistry()
	reg.Register("substrate.test", func() eventbus.DomainEvent { return substrateTestEvent{} })
	sub, err := eventbus.NewNATS(silentTestLogger(), eventbus.NATSConfig{
		URL:        url,
		QueueGroup: "consumer",
		JetStream:  &eventbus.JetStreamConfig{Stream: "relay_e2e", Subjects: []string{"substrate.test"}},
	}, reg)
	if err != nil {
		t.Fatalf("NewNATS (subscriber): %v", err)
	}
	t.Cleanup(func() { _ = sub.Close() })
	got := make(chan struct{}, 4)
	sub.Subscribe("substrate.test", func(context.Context, eventbus.DomainEvent) error {
		got <- struct{}{}
		return nil
	})
	return got
}

func TestRelay_JetStream_RecordRelayedAfterTheRequestDeadlineIsDelivered(t *testing.T) {
	url, shutdown := startJetStreamServer(t)
	defer shutdown()
	got := jsDeadlineSubscriber(t, url)
	pub := jetStreamBus(t, url, []string{"substrate.test"})

	// The producing request had a short budget, and the relay drains
	// only after it passed.
	store := NewMemStore()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	if err := NewEnqueueBus(&fakeBus{}, store).Publish(ctx, substrateTestEvent{ID: "e-1"}); err != nil {
		cancel()
		t.Fatalf("enqueue: %v", err)
	}
	<-ctx.Done()
	cancel()

	NewRelay(store, pub, WithRetry(fastRetry(t, 1)), WithLogger(silentTestLogger())).drainAll(context.Background())

	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the handler never ran: the relayed event carried the producer's expired deadline and was Term'd (#5117)")
	}
}

func TestRelay_JetStream_LegacyRecordWithAStoredDeadlineIsDelivered(t *testing.T) {
	url, shutdown := startJetStreamServer(t)
	defer shutdown()
	got := jsDeadlineSubscriber(t, url)
	pub := jetStreamBus(t, url, []string{"substrate.test"})

	// A row written before #5117: its stored deadline passed long ago.
	payload, _ := json.Marshal(substrateTestEvent{ID: "e-1"})
	store := NewMemStore()
	if err := store.Enqueue(context.Background(), Record{
		ID:      "01LEGACYROW",
		Subject: "substrate.test",
		Payload: payload,
		Headers: map[string]string{eventbus.DeadlineHeader: strconv.FormatInt(time.Now().Add(-time.Hour).UnixNano(), 10)},
	}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	NewRelay(store, pub, WithRetry(fastRetry(t, 1)), WithLogger(silentTestLogger())).drainAll(context.Background())

	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("a pre-#5117 record with a stored, expired deadline was never handled (#5117: the relay must strip it)")
	}
}
