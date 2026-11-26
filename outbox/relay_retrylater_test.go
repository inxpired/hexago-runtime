package outbox

// relay_retrylater_test.go — #5587: an outbox record whose in-process
// dispatch was DEFERRED (a subscriber returned eventbus.RetryLater: the
// idempotency.ConsumerWrap answer for a duplicate that meets a live
// in-flight lease, e.g. a crashed first attempt's) must not be marked
// delivered. Before the fix the relay deleted the record; when the lease
// expired nothing re-served the event and its handler never ran.

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/eventbus"
)

func TestRelay_LocalRawBus_DeferredRecordIsRequeuedNotDelivered(t *testing.T) {
	local := eventbus.New(silentLogger())
	reg := eventbus.NewLocalRegistry()
	reg.Register("substrate.test", func() eventbus.DomainEvent { return substrateTestEvent{} })

	const lease = 5 * time.Minute // the in-flight holder's remaining lease
	var deferring atomic.Bool
	deferring.Store(true)
	var deferredCalls, laterCalls atomic.Int32
	local.Subscribe("substrate.test", func(_ context.Context, e eventbus.DomainEvent) error {
		if e.(substrateTestEvent).ID != "e-1" {
			laterCalls.Add(1)
			return nil
		}
		deferredCalls.Add(1)
		if deferring.Load() {
			return eventbus.RetryLater(lease)
		}
		return nil
	})

	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	ob := NewMemStore()
	ob.now = clk.now
	for _, r := range []struct{ id, event string }{{"rec-1", "e-1"}, {"rec-2", "e-2"}} {
		payload, err := json.Marshal(substrateTestEvent{ID: r.event})
		if err != nil {
			t.Fatal(err)
		}
		if err := ob.Enqueue(context.Background(), Record{ID: r.id, Subject: "substrate.test", Payload: payload}); err != nil {
			t.Fatal(err)
		}
	}
	relay := NewRelay(ob, eventbus.NewLocalRaw(local, reg), WithRetry(fastRetry(t, 3)), WithLogger(silentLogger()))
	relay.now = clk.now

	relay.drainAll(context.Background())

	row1, _ := ob.row("rec-1")
	if row1.delivered {
		t.Fatal("the deferred record was marked delivered: once the holder's lease expires nothing re-serves the event and its handler never runs")
	}
	if got := deferredCalls.Load(); got != 1 {
		t.Errorf("deferred event dispatched %d times in one drain; want 1 (a deferral is not retried in-pass)", got)
	}
	if want := clk.now().Add(lease); row1.leasedUntil.Before(want) || row1.rec.Attempts != 1 {
		t.Errorf("deferred record requeued until %s with %d attempt(s); want it hidden for the hinted %s (until >= %s), one attempt", row1.leasedUntil, row1.rec.Attempts, lease, want)
	}
	if row2, _ := ob.row("rec-2"); !row2.delivered || laterCalls.Load() != 1 {
		t.Errorf("the record after the deferred one: delivered=%v calls=%d; a deferral must not hold the queue for the whole lease", row2.delivered, laterCalls.Load())
	}

	// The holder's lease ends: the next drain delivers the event.
	deferring.Store(false)
	clk.advance(lease + time.Second)
	relay.drainAll(context.Background())
	if row1, _ = ob.row("rec-1"); !row1.delivered || deferredCalls.Load() != 2 {
		t.Fatalf("after the lease: delivered=%v dispatches=%d; want the event processed on the next drain", row1.delivered, deferredCalls.Load())
	}
}
