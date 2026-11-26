package idempotency

// jetstream_redelivery_test.go — the #4562 idempotency-posture
// acceptance: broker-level redelivery (now real, via the JetStream
// durable-consumer subscribe path) is collapsed by [ConsumerWrap] to a
// single inner-handler invocation, exactly as it collapses
// application-level re-publishes. The redelivery is forced honestly: a
// tiny consumer AckWait plus a first dispatch that outlives both it and
// the bus HandlerTimeout (ignoring its cancelled ctx, so the in-progress
// heartbeat stops at the timeout, #5553) makes the broker redeliver a
// message whose handler DID succeed — the
// crash-between-processing-and-ack shape — and the wrap's marked key
// suppresses the duplicate dispatch.

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	natstest "github.com/nats-io/nats-server/v2/test"

	"github.com/inxpired/hexago-runtime/eventbus"
)

type jsRedeliveryEvent struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}

func (jsRedeliveryEvent) EventName() string       { return "payment.settled" }
func (e jsRedeliveryEvent) OccurredAt() time.Time { return e.At }

func TestConsumerWrap_CollapsesJetStreamRedelivery(t *testing.T) {
	opts := natstest.DefaultTestOptions
	opts.Port = -1
	opts.JetStream = true
	opts.StoreDir = t.TempDir()
	srv := natstest.RunServer(&opts)
	defer func() { srv.Shutdown(); srv.WaitForShutdown() }()
	if !srv.ReadyForConnections(2 * time.Second) {
		t.Fatal("JetStream NATS test server not ready in 2s")
	}

	registry := eventbus.NewLocalRegistry()
	registry.Register("payment.settled", func() eventbus.DomainEvent { return jsRedeliveryEvent{} })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	bus, err := eventbus.NewNATS(logger, eventbus.NATSConfig{
		URL:        srv.ClientURL(),
		QueueGroup: "settler",
		// The in-progress heartbeat keeps a running handler's message
		// only up to HandlerTimeout (#5553); the first dispatch below
		// ignores its ctx and outlives it, so the heartbeat stops.
		HandlerTimeout: 100 * time.Millisecond,
		JetStream: &eventbus.JetStreamConfig{
			Stream:   "wrap_redelivery",
			Subjects: []string{"payment.settled"},
			// AckWait far below the first dispatch's duration, so the
			// broker redelivers while (or right after) the first
			// handler run succeeds — the genuine redelivery window.
			AckWait: 300 * time.Millisecond,
		},
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS (jetstream): %v", err)
	}
	defer func() { _ = bus.Close() }()

	var (
		inner      atomic.Int32
		dispatches atomic.Int32
	)
	firstDone := make(chan struct{})
	wrapped := ConsumerWrap(NewMemoryStore(),
		func(_ context.Context, e eventbus.DomainEvent) string {
			return "settle:" + e.(jsRedeliveryEvent).ID
		},
		time.Minute,
		func(_ context.Context, _ eventbus.DomainEvent) error {
			if inner.Add(1) == 1 {
				// Outlive AckWait and HandlerTimeout (ignoring ctx) so
				// the broker redelivers despite the handler ultimately
				// succeeding.
				time.Sleep(900 * time.Millisecond)
				close(firstDone)
			}
			return nil
		},
	)
	bus.Subscribe("payment.settled", func(ctx context.Context, e eventbus.DomainEvent) error {
		dispatches.Add(1)
		return wrapped(ctx, e)
	})

	if err := bus.PublishRaw(context.Background(), "payment.settled", []byte(`{"id":"p-1"}`), nil); err != nil {
		t.Fatalf("PublishRaw: %v", err)
	}

	select {
	case <-firstDone:
	case <-time.After(15 * time.Second):
		t.Fatal("first dispatch never ran")
	}
	// Give the broker time to redeliver (AckWait long expired) and the
	// wrap to swallow it.
	time.Sleep(2 * time.Second)

	if got := dispatches.Load(); got < 2 {
		t.Fatalf("broker dispatched %d time(s); want >= 2 — the ack-wait expiry should have REDELIVERED (the premise of this test)", got)
	}
	if got := inner.Load(); got != 1 {
		t.Fatalf("inner handler ran %d time(s); want exactly 1 — ConsumerWrap must collapse the broker redelivery", got)
	}
}

// TestConsumerWrap_JetStream_CrashedHolderLeaseIsRetriedNotAcked is the
// #5116 acceptance on a real durable consumer: a previous attempt died
// mid-handler and left its in-flight lease in the shared store. Before
// #5116 the wrap answered every redelivery with nil — the bus Acked it
// and the event was lost for good. Now the redelivery is deferred with
// eventbus.RetryLater (a delayed nak), and once the dead holder's lease
// expires the next redelivery runs the handler exactly once.
func TestConsumerWrap_JetStream_CrashedHolderLeaseIsRetriedNotAcked(t *testing.T) {
	opts := natstest.DefaultTestOptions
	opts.Port = -1
	opts.JetStream = true
	opts.StoreDir = t.TempDir()
	srv := natstest.RunServer(&opts)
	defer func() { srv.Shutdown(); srv.WaitForShutdown() }()
	if !srv.ReadyForConnections(2 * time.Second) {
		t.Fatal("JetStream NATS test server not ready in 2s")
	}

	registry := eventbus.NewLocalRegistry()
	registry.Register("payment.settled", func() eventbus.DomainEvent { return jsRedeliveryEvent{} })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	bus, err := eventbus.NewNATS(logger, eventbus.NATSConfig{
		URL:        srv.ClientURL(),
		QueueGroup: "settler",
		JetStream: &eventbus.JetStreamConfig{
			Stream:   "wrap_crashed_holder",
			Subjects: []string{"payment.settled"},
			// A short AckWait: the retry-later nak carries the remaining
			// lease (#5419), so the wait costs one delivery regardless.
			AckWait: 300 * time.Millisecond,
		},
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS (jetstream): %v", err)
	}
	defer func() { _ = bus.Close() }()

	const lease = 2 * time.Second
	store := NewMemoryStore()
	keyFn := func(_ context.Context, e eventbus.DomainEvent) string {
		return "settle:" + e.(jsRedeliveryEvent).ID
	}
	// The crashed first attempt: a lease taken and never completed.
	if _, err := store.Begin(context.Background(), "settle:p-9", lease); err != nil {
		t.Fatalf("plant lease: %v", err)
	}

	var (
		inner      atomic.Int32
		dispatches atomic.Int32
	)
	ran := make(chan struct{})
	wrapped := ConsumerWrap(store, keyFn, time.Minute, func(context.Context, eventbus.DomainEvent) error {
		if inner.Add(1) == 1 {
			close(ran)
		}
		return nil
	}, WithInFlightLease(lease))
	bus.Subscribe("payment.settled", func(ctx context.Context, e eventbus.DomainEvent) error {
		dispatches.Add(1)
		return wrapped(ctx, e)
	})

	if err := bus.PublishRaw(context.Background(), "payment.settled", []byte(`{"id":"p-9"}`), nil); err != nil {
		t.Fatalf("PublishRaw: %v", err)
	}
	select {
	case <-ran:
	case <-time.After(20 * time.Second):
		t.Fatalf("handler never ran (dispatches=%d) — the redelivery seen during the dead holder's lease was acked as done and the event lost", dispatches.Load())
	}
	time.Sleep(1500 * time.Millisecond) // let any stray redelivery land
	if got := dispatches.Load(); got < 2 {
		t.Fatalf("broker dispatched %d time(s); want >= 2 (deferred, then run)", got)
	}
	if got := inner.Load(); got != 1 {
		t.Fatalf("inner handler ran %d time(s); want exactly 1", got)
	}
}

// TestConsumerWrap_JetStream_CrashedHolderOutlastsASmallDeliveryBudget is
// the #5419 follow-up from the B14 security review: a retry-later nak used
// to be clamped to AckWait, so waiting out a crashed holder's lease cost
// lease/AckWait deliveries. With a short AckWait those naks exhausted
// MaxDeliver before the lease expired; the broker then stopped
// redelivering and the handler never ran. The nak now carries the
// remaining lease, so the wait costs about one delivery whatever AckWait
// and MaxDeliver are.
func TestConsumerWrap_JetStream_CrashedHolderOutlastsASmallDeliveryBudget(t *testing.T) {
	opts := natstest.DefaultTestOptions
	opts.Port = -1
	opts.JetStream = true
	opts.StoreDir = t.TempDir()
	srv := natstest.RunServer(&opts)
	defer func() { srv.Shutdown(); srv.WaitForShutdown() }()
	if !srv.ReadyForConnections(2 * time.Second) {
		t.Fatal("JetStream NATS test server not ready in 2s")
	}

	registry := eventbus.NewLocalRegistry()
	registry.Register("payment.settled", func() eventbus.DomainEvent { return jsRedeliveryEvent{} })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	bus, err := eventbus.NewNATS(logger, eventbus.NATSConfig{
		URL:        srv.ClientURL(),
		QueueGroup: "settler",
		JetStream: &eventbus.JetStreamConfig{
			Stream:   "wrap_small_budget",
			Subjects: []string{"payment.settled"},
			// A short AckWait and a small budget: under the old AckWait
			// clamp the in-flight wait re-checked every second and spent
			// all three deliveries in ~2s, long before the 5s lease below
			// expired.
			AckWait:    300 * time.Millisecond,
			MaxDeliver: 3,
		},
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS (jetstream): %v", err)
	}
	defer func() { _ = bus.Close() }()

	const lease = 5 * time.Second
	store := NewMemoryStore()
	keyFn := func(_ context.Context, e eventbus.DomainEvent) string {
		return "settle:" + e.(jsRedeliveryEvent).ID
	}
	// The crashed first attempt: a lease taken and never completed.
	if _, err := store.Begin(context.Background(), "settle:p-7", lease); err != nil {
		t.Fatalf("plant lease: %v", err)
	}

	var (
		inner      atomic.Int32
		dispatches atomic.Int32
	)
	ran := make(chan struct{})
	wrapped := ConsumerWrap(store, keyFn, time.Minute, func(context.Context, eventbus.DomainEvent) error {
		if inner.Add(1) == 1 {
			close(ran)
		}
		return nil
	}, WithInFlightLease(lease))
	bus.Subscribe("payment.settled", func(ctx context.Context, e eventbus.DomainEvent) error {
		dispatches.Add(1)
		return wrapped(ctx, e)
	})

	if err := bus.PublishRaw(context.Background(), "payment.settled", []byte(`{"id":"p-7"}`), nil); err != nil {
		t.Fatalf("PublishRaw: %v", err)
	}
	select {
	case <-ran:
	case <-time.After(20 * time.Second):
		t.Fatalf("handler never ran (dispatches=%d): the in-flight wait spent the MaxDeliver=3 budget before the crashed holder's %s lease expired, so the broker stopped redelivering", dispatches.Load(), lease)
	}
	if got := inner.Load(); got != 1 {
		t.Fatalf("inner handler ran %d time(s); want exactly 1", got)
	}
}
