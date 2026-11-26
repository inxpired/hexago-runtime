package eventbus

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// TestNATSBus_SubscribeBroadcast_EveryReplicaReceives pins the
// multi-replica contract behind `awaits.mode: sync`: two replicas sharing ONE
// queue group would normally split messages (exactly one receives), but a
// SubscribeBroadcast subscription is exempt from the queue group — EVERY
// replica sees every message, so whichever replica holds the in-process
// Barrier waiter can resolve it. The same test pins the queue-split
// control case so the contrast is asserted, not assumed.
func TestNATSBus_SubscribeBroadcast_EveryReplicaReceives(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	pub, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS pub: %v", err)
	}
	defer pub.Close()

	// Two "replicas": same queue group, independent connections.
	var replicas []*NATSBus
	var broadcastHits [2]atomic.Int32
	var queueHits [2]atomic.Int32
	for i := range 2 {
		rep, err := NewNATS(newSilentLogger(), NATSConfig{URL: url, QueueGroup: "payroll"}, registry)
		if err != nil {
			t.Fatalf("NewNATS replica %d: %v", i, err)
		}
		defer rep.Close()
		// Broadcast subject: both replicas must receive.
		rep.SubscribeBroadcast("user.registered", func(_ context.Context, _ DomainEvent) error {
			broadcastHits[i].Add(1)
			return nil
		})
		replicas = append(replicas, rep)
	}
	for i, rep := range replicas {
		if err := rep.Conn().Flush(); err != nil {
			t.Fatalf("replica %d flush: %v", i, err)
		}
	}
	if err := pub.Publish(context.Background(), natsRoundTripEvent{UserID: "u-1"}); err != nil {
		t.Fatalf("Publish broadcast subject: %v", err)
	}
	waitForHits(t, 2*time.Second, "broadcast subscription must reach EVERY replica in the queue group", func() bool {
		return broadcastHits[0].Load() == 1 && broadcastHits[1].Load() == 1
	})

	// Control: a QUEUE subject on the same two replicas splits — exactly
	// one replica receives each message.
	registry.Register("user.queue-control", func() DomainEvent { return queueControlEvent{} })
	for i, rep := range replicas {
		rep.Subscribe("user.queue-control", func(_ context.Context, _ DomainEvent) error {
			queueHits[i].Add(1)
			return nil
		})
		if err := rep.Conn().Flush(); err != nil {
			t.Fatalf("replica %d flush (control): %v", i, err)
		}
	}
	if err := pub.Publish(context.Background(), queueControlEvent{}); err != nil {
		t.Fatalf("Publish queue subject: %v", err)
	}
	waitForHits(t, 2*time.Second, "queue subscription must deliver to exactly one replica", func() bool {
		return queueHits[0].Load()+queueHits[1].Load() == 1
	})
	// Give a late double-delivery a beat to surface before asserting the
	// split stayed exact.
	time.Sleep(100 * time.Millisecond)
	if total := queueHits[0].Load() + queueHits[1].Load(); total != 1 {
		t.Errorf("queue-group control: total deliveries = %d, want exactly 1", total)
	}
	if b0, b1 := broadcastHits[0].Load(), broadcastHits[1].Load(); b0 != 1 || b1 != 1 {
		t.Errorf("broadcast deliveries = %d/%d, want exactly 1 on each replica", b0, b1)
	}
}

type queueControlEvent struct{}

func (queueControlEvent) EventName() string     { return "user.queue-control" }
func (queueControlEvent) OccurredAt() time.Time { return time.Time{} }

// waitForHits polls cond until it holds or the deadline expires.
func waitForHits(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out: %s", what)
}

// TestNATSBus_SubscribeBroadcast_UpgradesExistingQueueSubscription pins the
// documented subject-level precedence: when a plain (queue-group) Subscribe
// landed first, a later SubscribeBroadcast on the same subject drops the
// queue subscription and re-installs it broadcast — broadcast wins. Both
// registered handlers keep firing (handler fan-in is unchanged; only the
// wire subscription kind flips), and there is still exactly ONE NATS
// subscription for the subject, so no handler double-fires per message.
func TestNATSBus_SubscribeBroadcast_UpgradesExistingQueueSubscription(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })

	pub, err := NewNATS(newSilentLogger(), NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS pub: %v", err)
	}
	defer pub.Close()

	bus, err := NewNATS(newSilentLogger(), NATSConfig{URL: url, QueueGroup: "payroll"}, registry)
	if err != nil {
		t.Fatalf("NewNATS bus: %v", err)
	}
	defer bus.Close()

	var queueHandler, broadcastHandler atomic.Int32
	bus.Subscribe("user.registered", func(_ context.Context, _ DomainEvent) error {
		queueHandler.Add(1)
		return nil
	})
	bus.mu.RLock()
	kindBefore := bus.subs["user.registered"].Queue
	bus.mu.RUnlock()
	if kindBefore == "" {
		t.Fatal("precondition: the first Subscribe on a queue-group bus must install a queue subscription")
	}

	bus.SubscribeBroadcast("user.registered", func(_ context.Context, _ DomainEvent) error {
		broadcastHandler.Add(1)
		return nil
	})
	bus.mu.RLock()
	kindAfter := bus.subs["user.registered"].Queue
	bus.mu.RUnlock()
	if kindAfter != "" {
		t.Fatalf("SubscribeBroadcast must upgrade the existing queue subscription to broadcast; still in queue group %q", kindAfter)
	}

	if err := bus.Conn().Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if err := pub.Publish(context.Background(), natsRoundTripEvent{UserID: "u-2"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	waitForHits(t, 2*time.Second, "both fan-in handlers must run after the upgrade", func() bool {
		return queueHandler.Load() == 1 && broadcastHandler.Load() == 1
	})
	// One subscription per subject: no handler may double-fire.
	time.Sleep(100 * time.Millisecond)
	if q, b := queueHandler.Load(), broadcastHandler.Load(); q != 1 || b != 1 {
		t.Errorf("handler fires = queue %d / broadcast %d, want exactly 1 each (single subscription per subject)", q, b)
	}
}

// TestSubscribeBroadcast_HelperFallsBackForLocalBus pins the package-level
// helper's fallback contract: LocalBus offers no BroadcastSubscriber
// capability (its in-process dispatch is already fan-out), so
// SubscribeBroadcast(bus, …) must degrade to a plain Subscribe that still
// receives publishes.
func TestSubscribeBroadcast_HelperFallsBackForLocalBus(t *testing.T) {
	bus := New(newSilentLogger())
	var hits atomic.Int32
	SubscribeBroadcast(bus, "user.registered", func(_ context.Context, _ DomainEvent) error {
		hits.Add(1)
		return nil
	})
	if err := bus.Publish(context.Background(), natsRoundTripEvent{UserID: "u-3"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("fallback subscription fired %d times, want 1", got)
	}
}

// TestSubscribeBroadcast_HelperPrefersCapability pins the dispatch half of
// the helper: a Bus that implements BroadcastSubscriber gets its
// SubscribeBroadcast called — never the load-balanced Subscribe.
func TestSubscribeBroadcast_HelperPrefersCapability(t *testing.T) {
	spy := &broadcastSpyBus{}
	SubscribeBroadcast(spy, "user.registered", func(_ context.Context, _ DomainEvent) error { return nil })
	if spy.broadcastCalls != 1 || spy.subscribeCalls != 0 {
		t.Errorf("helper routed broadcast=%d subscribe=%d, want 1/0", spy.broadcastCalls, spy.subscribeCalls)
	}
}

type broadcastSpyBus struct {
	subscribeCalls int
	broadcastCalls int
}

func (b *broadcastSpyBus) Subscribe(string, Handler)          { b.subscribeCalls++ }
func (b *broadcastSpyBus) SubscribeBroadcast(string, Handler) { b.broadcastCalls++ }
func (b *broadcastSpyBus) Publish(context.Context, DomainEvent) error {
	return nil
}
