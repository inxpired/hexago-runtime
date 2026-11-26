package eventbus

// jetstream_heartbeat_test.go — #5553: a durable consumer whose handler
// legitimately runs longer than the consumer's AckWait used to be
// redelivered while still running. Each redelivery met the consumer
// idempotency lease and was deferred (a retry-later nak), so nothing was
// lost, but every one spent a delivery of MaxDeliver. The consumer now
// sends InProgress while a dispatch runs, which resets the broker's
// ack-wait timer.

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// slowHandlerBus is a JetStream subscriber bus with a short AckWait and the
// given HandlerTimeout (0 = the default).
func slowHandlerBus(t *testing.T, url, stream string, ackWait, handlerTimeout time.Duration) *NATSBus {
	t.Helper()
	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })
	bus, err := NewNATS(newSilentLogger(), NATSConfig{
		URL:            url,
		QueueGroup:     "svc",
		HandlerTimeout: handlerTimeout,
		JetStream: &JetStreamConfig{
			Stream:   stream,
			Subjects: []string{"user.registered"},
			AckWait:  ackWait,
		},
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS (jetstream): %v", err)
	}
	t.Cleanup(func() { _ = bus.Close() })
	return bus
}

// consumerInfo reads the durable's server-side state through an
// independent connection.
func consumerInfo(t *testing.T, url, stream, durable string) *jetstream.ConsumerInfo {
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
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cons, err := js.Consumer(ctx, stream, durable)
	if err != nil {
		t.Fatalf("consumer %q: %v", durable, err)
	}
	info, err := cons.Info(ctx)
	if err != nil {
		t.Fatalf("consumer info: %v", err)
	}
	return info
}

// runSlowHandlerOnce publishes one message to a bus whose handler sleeps
// for run, waits for it to finish and settle, and returns how many times
// the handler ran plus the durable's server-side state.
func runSlowHandlerOnce(t *testing.T, stream string, ackWait, handlerTimeout, run time.Duration) (int32, *jetstream.ConsumerInfo) {
	t.Helper()
	url, shutdown := startTestNATSJetStream(t)
	t.Cleanup(shutdown)
	bus := slowHandlerBus(t, url, stream, ackWait, handlerTimeout)

	var calls atomic.Int32
	finished := make(chan struct{}, 8)
	bus.Subscribe("user.registered", func(ctx context.Context, _ DomainEvent) error {
		calls.Add(1)
		select {
		case <-time.After(run):
		case <-ctx.Done():
			return ctx.Err()
		}
		finished <- struct{}{}
		return nil
	})
	if err := bus.PublishRaw(context.Background(), "user.registered", []byte(`{"user_id":"slow","email":"s@x.y"}`), nil); err != nil {
		t.Fatalf("PublishRaw: %v", err)
	}
	select {
	case <-finished:
	case <-time.After(15 * time.Second):
		t.Fatalf("slow handler never finished (calls=%d)", calls.Load())
	}
	// Leave the broker several AckWaits to (wrongly) redeliver.
	time.Sleep(3 * ackWait)
	return calls.Load(), consumerInfo(t, url, stream, jsDurableName("svc", "user.registered"))
}

// TestNATSBus_JetStream_SlowHandlerIsNotRedeliveredMidFlight is the
// acceptance test of #5553 (a handler running well past AckWait succeeds):
// exactly one dispatch and one ack, no redelivery. The issue sketched
// AckWait 300ms with a 1s handler; this runs the same shape at AckWait 1s
// with a 2.5s handler, so a heartbeat (every 500ms) delayed by a loaded
// -race CI runner still lands inside the ack wait. Before the fix the
// broker redelivered this handler twice.
func TestNATSBus_JetStream_SlowHandlerIsNotRedeliveredMidFlight(t *testing.T) {
	calls, info := runSlowHandlerOnce(t, "heartbeat_slow", time.Second, 0, 2500*time.Millisecond)
	if calls != 1 {
		t.Errorf("handler ran %d times, want 1: the broker redelivered a still-running handler", calls)
	}
	if info.Delivered.Consumer != 1 {
		t.Errorf("consumer delivered %d times, want exactly one delivery", info.Delivered.Consumer)
	}
	if info.NumAckPending != 0 || info.AckFloor.Consumer != 1 {
		t.Errorf("ack pending %d, ack floor %d: the one delivery was not acked", info.NumAckPending, info.AckFloor.Consumer)
	}
}

// TestNATSBus_JetStream_HandlerTimeoutAboveAckWaitIsSafe: a HandlerTimeout
// above AckWait no longer lets the broker redeliver a running handler, so
// a handler that runs past AckWait (within its own budget) is dispatched
// once.
func TestNATSBus_JetStream_HandlerTimeoutAboveAckWaitIsSafe(t *testing.T) {
	calls, info := runSlowHandlerOnce(t, "heartbeat_budget", time.Second, time.Minute, 2200*time.Millisecond)
	if calls != 1 || info.Delivered.Consumer != 1 {
		t.Errorf("handler ran %d times (%d deliveries), want once", calls, info.Delivered.Consumer)
	}
}

// TestJSHeartbeat_StopsAtTheHandlerTimeout: the heartbeat never outlives
// the handler budget — a handler that ignores its cancelled ctx stops
// being kept alive, so the broker can redeliver it — and with no budget it
// beats until stop(), after which no InProgress follows.
func TestJSHeartbeat_StopsAtTheHandlerTimeout(t *testing.T) {
	t.Parallel()
	const interval, budget = 20 * time.Millisecond, 200 * time.Millisecond
	logger := newSilentLogger()

	// Budgeted: the beats stop by themselves once the budget has passed.
	var beats atomic.Int32
	stop := startJSHeartbeat(func() error { beats.Add(1); return nil }, 2*interval, budget, logger, "e")
	defer stop()
	time.Sleep(budget + 300*time.Millisecond)
	settled := beats.Load()
	time.Sleep(200 * time.Millisecond)
	if beats.Load() != settled {
		t.Fatalf("heartbeat kept beating past its budget (%d, then %d)", settled, beats.Load())
	}
	// A timer never fires early, so the budget admits at most
	// budget/interval beats.
	if max := int32(budget / interval); settled > max {
		t.Fatalf("heartbeat sent %d InProgress within a %s budget at a %s interval; want at most %d", settled, budget, interval, max)
	}

	// Unbounded (HandlerTimeout disabled): beats past any budget, until
	// stop() — and none after it returns.
	var free atomic.Int32
	stopFree := startJSHeartbeat(func() error { free.Add(1); return nil }, 2*interval, 0, logger, "e")
	deadline := time.Now().Add(10 * time.Second)
	for free.Load() <= int32(budget/interval) {
		if time.Now().After(deadline) {
			stopFree()
			t.Fatalf("unbounded heartbeat sent only %d InProgress in 10s", free.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	stopFree()
	n := free.Load()
	time.Sleep(100 * time.Millisecond)
	if free.Load() != n {
		t.Fatal("heartbeat beat after stop() returned")
	}

	// No usable AckWait: no heartbeat, and stop() is still safe.
	var none atomic.Int32
	startJSHeartbeat(func() error { none.Add(1); return nil }, 0, time.Second, logger, "e")()
	if none.Load() != 0 {
		t.Fatal("heartbeat ran without an AckWait")
	}
}
