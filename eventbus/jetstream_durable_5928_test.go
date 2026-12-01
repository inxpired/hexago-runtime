package eventbus

// jetstream_durable_5928_test.go — durable-consumer ownership (#5928),
// against a real JetStream-enabled embedded NATS server. Two (queue group,
// event) pairs that derive one durable name must not share it: the first
// keeps it, the second is refused and fails the health check. A deployment
// without such a pair keeps its durable names and positions.

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	natstest "github.com/nats-io/nats-server/v2/test"
	"github.com/nats-io/nats.go/jetstream"
)

// durableBus builds a JetStream bus under group, declaring events.
func durableBus(t *testing.T, url, stream, group string, events ...string) *NATSBus {
	t.Helper()
	registry := NewLocalRegistry()
	for _, e := range events {
		registry.Register(e, func() DomainEvent { return natsRoundTripEvent{} })
	}
	bus, err := NewNATS(newSilentLogger(), NATSConfig{
		URL:        url,
		QueueGroup: group,
		JetStream:  &JetStreamConfig{Stream: stream, Subjects: events, reconcileEvery: noReconcileTick},
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS (group %q): %v", group, err)
	}
	t.Cleanup(func() { _ = bus.Close() })
	return bus
}

// receive subscribes bus to event and returns the user ids it handles.
func receive(bus *NATSBus, event string) <-chan string {
	got := make(chan string, 16)
	bus.Subscribe(event, func(_ context.Context, e DomainEvent) error {
		got <- e.(natsRoundTripEvent).UserID
		return nil
	})
	return got
}

func isBound(bus *NATSBus, event string) bool {
	bus.mu.RLock()
	defer bus.mu.RUnlock()
	_, ok := bus.jsConsumers[event]
	return ok
}

func probeNATS(bus *NATSBus) error {
	return bus.HealthCheck("nats").Probe(context.Background())
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func publishUser(t *testing.T, bus *NATSBus, subject, id string) {
	t.Helper()
	if err := bus.PublishRaw(context.Background(), subject, []byte(`{"user_id":"`+id+`"}`), nil); err != nil {
		t.Fatalf("PublishRaw %q: %v", subject, err)
	}
}

func wantReceived(t *testing.T, got <-chan string, want string) {
	t.Helper()
	select {
	case id := <-got:
		if id != want {
			t.Fatalf("received %q, want %q", id, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("%q not received within 10s", want)
	}
}

func wantSilent(t *testing.T, got <-chan string) {
	t.Helper()
	select {
	case id := <-got:
		t.Fatalf("unexpected delivery %q", id)
	case <-time.After(1500 * time.Millisecond):
	}
}

func assertOwner(t *testing.T, info *jetstream.ConsumerInfo, group, event string) {
	t.Helper()
	owner, labelled := jsOwnerOf(info)
	if want := (jsDurableOwner{group: group, event: event}); !labelled || owner != want {
		t.Fatalf("durable %q owner = %+v (labelled %v), want %+v", info.Name, owner, labelled, want)
	}
	if info.Config.FilterSubject != event {
		t.Fatalf("durable %q filters %q, want %q", info.Name, info.Config.FilterSubject, event)
	}
}

// legacyConsumer creates the durable as a runtime before #5928 did: the same
// name and settings, and no owner label.
func legacyConsumer(t *testing.T, js jetstream.JetStream, stream, group, event string) jetstream.Consumer {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cons, err := js.CreateOrUpdateConsumer(ctx, stream, jetstream.ConsumerConfig{
		Durable:       jsDurableName(group, event),
		FilterSubject: event,
		AckPolicy:     jetstream.AckExplicitPolicy,
		MaxDeliver:    DefaultJetStreamMaxDeliver,
		DeliverPolicy: jetstream.DeliverAllPolicy,
	})
	if err != nil {
		t.Fatalf("create legacy consumer: %v", err)
	}
	return cons
}

func TestNATSBus_JetStream_SecondClaimantOfADurableIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		group1, event1, group2, event2 string
		remedy                         string
	}{
		{"groups differing in punctuation", "billing.eu", "order.placed", "billing_eu", "order.placed", "NATS_QUEUE_GROUP"},
		{"ambiguous group and event boundary", "app-a", "b_c.created", "app-a_b", "c.created", "NATS_QUEUE_GROUP"},
		{"two events in one group", "svc", "order.placed", "svc", "order_placed", "rename one of the two events"},
		{"empty group", "", "billing_order.placed", "billing", "order.placed", "NATS_QUEUE_GROUP"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, shutdown := startTestNATSJetStream(t)
			defer shutdown()
			durable := jsDurableName(tc.group1, tc.event1)
			if other := jsDurableName(tc.group2, tc.event2); other != durable {
				t.Fatalf("fixture: names %q and %q do not collide", durable, other)
			}

			first := durableBus(t, url, "clash", tc.group1, tc.event1, tc.event2)
			got1 := receive(first, tc.event1)
			eventually(t, "the first claimant is bound", func() bool { return isBound(first, tc.event1) })

			second := durableBus(t, url, "clash", tc.group2, tc.event1, tc.event2)
			got2 := receive(second, tc.event2)
			eventually(t, "the second claimant fails its health check", func() bool { return probeNATS(second) != nil })

			msg := probeNATS(second).Error()
			for _, want := range []string{durable, `"` + tc.group1 + `"`, `"` + tc.group2 + `"`, `"` + tc.event2 + `"`, tc.remedy} {
				if !strings.Contains(msg, want) {
					t.Fatalf("health error %q does not name %q", msg, want)
				}
			}
			if isBound(second, tc.event2) {
				t.Fatal("the refused claimant is consuming")
			}
			if err := probeNATS(first); err != nil {
				t.Fatalf("the owner's health check = %v, want healthy", err)
			}

			publishUser(t, first, tc.event1, "mine")
			wantReceived(t, got1, "mine")
			if tc.event2 != tc.event1 {
				publishUser(t, first, tc.event2, "theirs")
				wantSilent(t, got1)
			}
			wantSilent(t, got2)
			assertOwner(t, consumerInfo(t, url, "clash", durable), tc.group1, tc.event1)
		})
	}
}

func TestNATSBus_JetStream_OneBusSubscribingBothEventsOfADurable(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	bus := durableBus(t, url, "samebus", "svc", "order.placed", "order_placed")
	receive(bus, "order.placed")
	receive(bus, "order_placed")
	eventually(t, "one event is bound and the other refused", func() bool {
		return probeNATS(bus) != nil && (isBound(bus, "order.placed") != isBound(bus, "order_placed"))
	})
}

func TestNATSBus_JetStream_ReplicasShareADurable(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	a := durableBus(t, url, "replicas", "billing.eu", "order.placed")
	b := durableBus(t, url, "replicas", "billing.eu", "order.placed")
	receive(a, "order.placed")
	receive(b, "order.placed")
	eventually(t, "both replicas are bound", func() bool {
		return isBound(a, "order.placed") && isBound(b, "order.placed")
	})
	if err := errorsOf(a, b); err != "" {
		t.Fatalf("replicas of one queue group are unhealthy: %s", err)
	}
}

func errorsOf(buses ...*NATSBus) string {
	var out []string
	for _, b := range buses {
		if err := probeNATS(b); err != nil {
			out = append(out, err.Error())
		}
	}
	return strings.Join(out, "; ")
}

// An upgraded deployment without a clash keeps its durable name and its
// position: nothing is renamed or replayed.
func TestNATSBus_JetStream_UnlabelledDurableKeepsNameAndPosition(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	pub := durableBus(t, url, "upgrade", "pub-only", "user.registered")
	for _, id := range []string{"one", "two", "three"} {
		publishUser(t, pub, "user.registered", id)
	}
	cons := legacyConsumer(t, jsAdmin(t, url), "upgrade", "billing.eu", "user.registered")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	batch, err := cons.Fetch(2)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	acked := 0
	for msg := range batch.Messages() {
		if err := msg.DoubleAck(ctx); err != nil {
			t.Fatalf("ack: %v", err)
		}
		acked++
	}
	if acked != 2 {
		t.Fatalf("the old runtime acked %d message(s), want 2 (batch error: %v)", acked, batch.Error())
	}

	bus := durableBus(t, url, "upgrade", "billing.eu", "user.registered")
	got := receive(bus, "user.registered")
	wantReceived(t, got, "three")
	wantSilent(t, got)
	if err := probeNATS(bus); err != nil {
		t.Fatalf("health check after the upgrade = %v", err)
	}
	assertOwner(t, consumerInfo(t, url, "upgrade", "billing_eu_user_registered"), "billing.eu", "user.registered")
}

// On a deployment that already had a clash, the first to start after the
// upgrade keeps the name, whatever the durable filtered before.
func TestNATSBus_JetStream_FirstClaimantKeepsAnUnlabelledDurable(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	seed := durableBus(t, url, "legacyclash", "pub-only", "b_c.created", "c.created")
	legacyConsumer(t, jsAdmin(t, url), "legacyclash", "app-a", "b_c.created")

	first := durableBus(t, url, "legacyclash", "app-a_b", "b_c.created", "c.created")
	got := receive(first, "c.created")
	eventually(t, "the first claimant is bound", func() bool { return isBound(first, "c.created") })
	assertOwner(t, consumerInfo(t, url, "legacyclash", "app-a_b_c_created"), "app-a_b", "c.created")

	second := durableBus(t, url, "legacyclash", "app-a", "b_c.created", "c.created")
	receive(second, "b_c.created")
	eventually(t, "the later claimant fails its health check", func() bool { return probeNATS(second) != nil })

	publishUser(t, seed, "c.created", "kept")
	wantReceived(t, got, "kept")
}

// lookupHookJS runs onLookup after a consumer lookup returns.
type lookupHookJS struct {
	jetstream.JetStream
	onLookup func()
}

func (h *lookupHookJS) Consumer(ctx context.Context, stream, name string) (jetstream.Consumer, error) {
	c, err := h.JetStream.Consumer(ctx, stream, name)
	h.onLookup()
	return c, err
}

// Both claimants read the durable before either writes it: exactly one may
// get it.
func TestNATSBus_JetStream_ConcurrentClaimsHaveOneWinner(t *testing.T) {
	for _, tc := range []struct {
		name       string
		unlabelled bool
	}{
		{name: "new durable"},
		{name: "unlabelled durable", unlabelled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, shutdown := startTestNATSJetStream(t)
			defer shutdown()

			buses := []*NATSBus{
				durableBus(t, url, "race", "billing.eu", "order.placed"),
				durableBus(t, url, "race", "billing_eu", "order.placed"),
			}
			if tc.unlabelled {
				legacyConsumer(t, jsAdmin(t, url), "race", "billing_eu", "order.placed")
			}
			var arrived sync.WaitGroup
			arrived.Add(len(buses))
			bothRead := make(chan struct{})
			go func() { arrived.Wait(); close(bothRead) }()
			for _, bus := range buses {
				var once sync.Once
				bus.js = &lookupHookJS{JetStream: bus.js, onLookup: func() {
					once.Do(func() {
						arrived.Done()
						select {
						case <-bothRead:
						case <-time.After(2 * time.Second):
						}
					})
				}}
			}
			for _, bus := range buses {
				receive(bus, "order.placed")
			}
			eventually(t, "one claimant is bound and the other refused", func() bool {
				a, b := isBound(buses[0], "order.placed"), isBound(buses[1], "order.placed")
				return a != b && (probeNATS(buses[0]) == nil) == a && (probeNATS(buses[1]) == nil) == b
			})
		})
	}
}

// claimWriteHookJS runs beforeWrite once, before the first consumer update is
// sent.
type claimWriteHookJS struct {
	jetstream.JetStream
	once        sync.Once
	beforeWrite func(ctx context.Context)
}

func (h *claimWriteHookJS) CreateOrUpdateConsumer(ctx context.Context, stream string, cfg jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	h.once.Do(func() { h.beforeWrite(ctx) })
	return h.JetStream.CreateOrUpdateConsumer(ctx, stream, cfg)
}

// A claimant has found an unlabelled durable free and is slow to label it.
// Reading the label back is not enough here: without the lease a second
// claimant labels it, reads its own label and binds, then the slow one does
// the same and both consume.
func TestNATSBus_JetStream_ClaimLeaseKeepsASecondClaimantOut(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	slow := durableBus(t, url, "claimlease", "billing.eu", "order.placed")
	quick := durableBus(t, url, "claimlease", "billing_eu", "order.placed")
	legacyConsumer(t, jsAdmin(t, url), "claimlease", "billing_eu", "order.placed")
	writing := make(chan struct{})
	slow.js = &claimWriteHookJS{JetStream: slow.js, beforeWrite: func(ctx context.Context) {
		close(writing)
		// Long enough for the quick claimant to bind if nothing keeps it
		// out, and well inside jsLeaseWorkTimeout when the lease does.
		giveUp := time.Now().Add(time.Second)
		for !isBound(quick, "order.placed") && time.Now().Before(giveUp) && ctx.Err() == nil {
			time.Sleep(10 * time.Millisecond)
		}
	}}

	receive(slow, "order.placed")
	select {
	case <-writing:
	case <-time.After(10 * time.Second):
		t.Fatal("the slow claimant never wrote the durable")
	}
	receive(quick, "order.placed")
	eventually(t, "one claimant is bound and the other refused", func() bool {
		a, b := isBound(slow, "order.placed"), isBound(quick, "order.placed")
		return a != b && (probeNATS(slow) == nil) == a && (probeNATS(quick) == nil) == b
	})
}

// Deleting the consumer of a retired owner lets the refused claimant bind,
// and its health check recovers.
func TestNATSBus_JetStream_ClashClearsOnceTheDurableIsFree(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	first := durableBus(t, url, "resolve", "billing.eu", "order.placed")
	receive(first, "order.placed")
	eventually(t, "the first claimant is bound", func() bool { return isBound(first, "order.placed") })
	second := durableBus(t, url, "resolve", "billing_eu", "order.placed")
	receive(second, "order.placed")
	eventually(t, "the second claimant fails its health check", func() bool { return probeNATS(second) != nil })

	if err := first.Close(); err != nil {
		t.Fatalf("close the owner: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := jsAdmin(t, url).DeleteConsumer(ctx, "resolve", "billing_eu_order_placed"); err != nil {
		t.Fatalf("delete consumer: %v", err)
	}
	eventually(t, "the second claimant binds and is healthy", func() bool {
		return isBound(second, "order.placed") && probeNATS(second) == nil
	})
}

func TestNATSBus_JetStream_ReconcileChecksDurableOwnership(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()

	bus := durableBus(t, url, "owned", "billing.eu", "order.placed")
	receive(bus, "order.placed")
	eventually(t, "the bus is bound", func() bool { return isBound(bus, "order.placed") })

	admin := jsAdmin(t, url)
	relabel := func(metadata map[string]string) {
		t.Helper()
		cfg := consumerInfo(t, url, "owned", "billing_eu_order_placed").Config
		cfg.Metadata = metadata
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.UpdateConsumer(ctx, "owned", cfg); err != nil {
			t.Fatalf("update consumer: %v", err)
		}
	}

	// A replica on an older runtime binds: the label is gone, and is put back.
	relabel(nil)
	bus.reconcileJetStream()
	assertOwner(t, consumerInfo(t, url, "owned", "billing_eu_order_placed"), "billing.eu", "order.placed")
	if err := probeNATS(bus); err != nil || !isBound(bus, "order.placed") {
		t.Fatalf("after restoring the label: bound %v, health %v", isBound(bus, "order.placed"), err)
	}

	// Another claimant holds the durable now: give it up and say so.
	relabel(map[string]string{jsGroupMetadataKey: "billing_eu", jsEventMetadataKey: "order.placed"})
	bus.reconcileJetStream()
	if probeNATS(bus) == nil || isBound(bus, "order.placed") {
		t.Fatalf("after losing the durable: bound %v, health %v; want unbound and unhealthy", isBound(bus, "order.placed"), probeNATS(bus))
	}
	assertOwner(t, consumerInfo(t, url, "owned", "billing_eu_order_placed"), "billing_eu", "order.placed")
}

// An account that may not look consumers up keeps consuming, as before the
// ownership check.
func TestNATSBus_JetStream_BindsWhenConsumerLookupIsDenied(t *testing.T) {
	opts := natstest.DefaultTestOptions
	opts.Port = -1
	opts.JetStream = true
	opts.StoreDir = t.TempDir()
	opts.Users = []*server.User{
		{Username: "app", Password: "app", Permissions: &server.Permissions{
			Publish: &server.SubjectPermission{Deny: []string{"$JS.API.CONSUMER.INFO.>"}},
		}},
		{Username: "admin", Password: "admin"},
	}
	srv := natstest.RunServer(&opts)
	defer func() { srv.Shutdown(); srv.WaitForShutdown() }()
	url := strings.Replace(srv.ClientURL(), "nats://", "nats://app:app@", 1)

	var logs lockedBuffer
	registry := NewLocalRegistry()
	registry.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })
	bus, err := NewNATS(slog.New(slog.NewTextHandler(&logs, nil)), NATSConfig{
		URL:        url,
		QueueGroup: "svc",
		JetStream:  &JetStreamConfig{Stream: "denied", Subjects: []string{"user.registered"}},
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	t.Cleanup(func() { _ = bus.Close() })

	got := receive(bus, "user.registered")
	publishUser(t, bus, "user.registered", "still")
	wantReceived(t, got, "still")
	if !strings.Contains(logs.String(), "consumer lookup denied") {
		t.Fatalf("no warning about the denied lookup; logs:\n%s", logs.String())
	}
	eventually(t, "the bus is bound", func() bool { return isBound(bus, "user.registered") })

	// Once refused, the lookup is not sent again: neither the periodic check
	// nor a later bind spends its budget on it or logs another violation.
	// The violation is reported asynchronously, so give it time to arrive.
	violations := func() int {
		if err := bus.nc.Flush(); err != nil {
			t.Fatalf("flush: %v", err)
		}
		time.Sleep(300 * time.Millisecond)
		return strings.Count(logs.String(), "NATS async error")
	}
	before := violations()
	start := time.Now()
	bus.reconcileJetStream()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := bus.claimJSConsumer(ctx, "user.registered", false); err != nil {
		t.Fatalf("a later bind of a denied account: %v", err)
	}
	if took := time.Since(start); took >= jsProvisionTimeout {
		t.Fatalf("the periodic check and a later bind took %v: a refused lookup was sent again", took)
	}
	if after := violations(); after != before {
		t.Fatalf("%d more permissions violation(s) after the first refusal; logs:\n%s", after-before, logs.String())
	}
	if !isBound(bus, "user.registered") {
		t.Fatal("the periodic check unbound the consumer")
	}

	// The periodic check cannot look the durable up here, but the broker's
	// reply to the pending pull request still reports its deletion.
	admin := jsAdmin(t, strings.Replace(srv.ClientURL(), "nats://", "nats://admin:admin@", 1))
	awaitPull(t, admin, "denied", "svc_user_registered")
	deleteDurable(t, admin, "denied", "svc_user_registered", false)
	eventually(t, "the health check fails", func() bool { return probeNATS(bus) != nil })
	wantLost(t, bus, "denied", "svc_user_registered", "user.registered")
	wantNoConsumer(t, admin, "denied", "svc_user_registered")
}

// stripLabel removes a durable's owner label, as an instance on an earlier
// runtime does when it binds.
func stripLabel(t *testing.T, url, stream, durable string) {
	t.Helper()
	cfg := consumerInfo(t, url, stream, durable).Config
	cfg.Metadata = nil
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := jsAdmin(t, url).UpdateConsumer(ctx, stream, cfg); err != nil {
		t.Fatalf("strip label: %v", err)
	}
}

// refusedPair returns an owner bound to the durable of order.placed and a
// second claimant that has been refused it, with reconcile interval every
// (zero is the default).
func refusedPair(t *testing.T, url, stream string, every time.Duration) (owner, refused *NATSBus) {
	t.Helper()
	owner = durableBus(t, url, stream, "billing.eu", "order.placed")
	receive(owner, "order.placed")
	eventually(t, "the owner is bound", func() bool { return isBound(owner, "order.placed") })
	registry := NewLocalRegistry()
	registry.Register("order.placed", func() DomainEvent { return natsRoundTripEvent{} })
	refused, err := NewNATS(newSilentLogger(), NATSConfig{
		URL:        url,
		QueueGroup: "billing_eu",
		JetStream:  &JetStreamConfig{Stream: stream, Subjects: []string{"order.placed"}, reconcileEvery: every},
	}, registry)
	if err != nil {
		t.Fatalf("NewNATS (second claimant): %v", err)
	}
	t.Cleanup(func() { _ = refused.Close() })
	receive(refused, "order.placed")
	eventually(t, "the second claimant fails its health check", func() bool { return probeNATS(refused) != nil })
	return owner, refused
}

// A replica on an earlier runtime removes the owner's label. The refused
// claimant retries far more often than the owner repairs it, and must not take
// the durable in that window.
func TestNATSBus_JetStream_RefusedClaimantLeavesAStrippedDurableToItsOwner(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()
	owner, refused := refusedPair(t, url, "holdoff", 0)

	stripLabel(t, url, "holdoff", "billing_eu_order_placed")
	var clash *jsClashError
	if err := refused.bindJSConsumer("order.placed"); !errors.As(err, &clash) {
		t.Fatalf("the refused claimant's bind of the stripped durable = %v, want the refusal again", err)
	}
	owner.reconcileJetStream()
	assertOwner(t, consumerInfo(t, url, "holdoff", "billing_eu_order_placed"), "billing.eu", "order.placed")
	if err := probeNATS(owner); err != nil || !isBound(owner, "order.placed") {
		t.Fatalf("the owner after the repair: bound %v, health %v", isBound(owner, "order.placed"), err)
	}
	if isBound(refused, "order.placed") {
		t.Fatal("the refused claimant is consuming")
	}
}

// A durable nobody labels again is free: the refused claimant takes it after
// two reconcile intervals.
func TestNATSBus_JetStream_RefusedClaimantTakesAnAbandonedDurable(t *testing.T) {
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()
	owner, refused := refusedPair(t, url, "abandoned", 100*time.Millisecond)

	if err := owner.Close(); err != nil {
		t.Fatalf("close the owner: %v", err)
	}
	stripLabel(t, url, "abandoned", "billing_eu_order_placed")
	eventually(t, "the second claimant binds and is healthy", func() bool {
		return isBound(refused, "order.placed") && probeNATS(refused) == nil
	})
	assertOwner(t, consumerInfo(t, url, "abandoned", "billing_eu_order_placed"), "billing_eu", "order.placed")
}

// deafJS hands out new consumers whose Consume drops the caller's options, so
// the bus never hears the broker report a deletion, as when that reply is lost
// (the durable was deleted while the bus was disconnected). Only the periodic
// check is left to find it.
type deafJS struct{ jetstream.JetStream }

func (d deafJS) CreateConsumer(ctx context.Context, stream string, cfg jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	c, err := d.JetStream.CreateConsumer(ctx, stream, cfg)
	if err != nil {
		return nil, err
	}
	return deafConsumer{c}, nil
}

type deafConsumer struct{ jetstream.Consumer }

func (c deafConsumer) Consume(h jetstream.MessageHandler, _ ...jetstream.PullConsumeOpt) (jetstream.ConsumeContext, error) {
	return c.Consumer.Consume(h)
}

// awaitPull waits until the broker holds a pull request for the durable: its
// deletion is reported in the reply to such a request.
func awaitPull(t *testing.T, admin jetstream.JetStream, stream, durable string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cons, err := admin.Consumer(ctx, stream, durable)
		cancel()
		if err == nil && cons.CachedInfo().NumWaiting > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("no pull request waiting on %q (lookup error: %v)", durable, err)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// deleteDurable deletes the durable, alone or with its stream.
func deleteDurable(t *testing.T, admin jetstream.JetStream, stream, durable string, withStream bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var err error
	if withStream {
		err = admin.DeleteStream(ctx, stream)
	} else {
		err = admin.DeleteConsumer(ctx, stream, durable)
	}
	if err != nil {
		t.Errorf("delete: %v", err)
	}
}

// wantLost fails unless bus has given event's durable up and its health check
// names the durable and asks for a restart.
func wantLost(t *testing.T, bus *NATSBus, stream, durable, event string) {
	t.Helper()
	err := probeNATS(bus)
	if err == nil {
		t.Fatal("the health check passes although the durable was deleted")
	}
	for _, want := range []string{`"` + durable + `"`, `"` + stream + `"`, `"` + event + `"`, "deleted", "restart the app"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("health error %q does not name %q", err, want)
		}
	}
	if isBound(bus, event) {
		t.Fatal("the bus still counts the deleted durable as bound")
	}
}

// wantNoConsumer fails if the broker holds the durable at any point in the next
// 1.5s: a bind loop makes its first attempt at once. The stream must exist.
func wantNoConsumer(t *testing.T, admin jetstream.JetStream, stream, durable string) {
	t.Helper()
	deadline := time.Now().Add(1500 * time.Millisecond)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := admin.Consumer(ctx, stream, durable)
		cancel()
		if !errors.Is(err, jetstream.ErrConsumerNotFound) {
			t.Fatalf("lookup of the deleted durable %q = %v, want consumer not found: it must not be created again", durable, err)
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A bound durable that is deleted, with its stream or alone, is not created
// again: the bus fails its health check until the app restarts, whether the
// broker's reply or only the periodic check tells it. The stream is still
// provisioned again. The broker does not guarantee the reply when the whole
// stream goes, so those cases run the check too.
func TestNATSBus_JetStream_DeletedDurableFailsHealthUntilRestart(t *testing.T) {
	for _, tc := range []struct {
		name         string
		deleteStream bool
		deaf         bool // the broker's reply is lost
		loop         bool // the running loop makes the periodic check
	}{
		{name: "the consumer, reported by the broker"},
		{name: "the stream", deleteStream: true},
		{name: "the consumer, found by the periodic check", deaf: true},
		{name: "the stream, found by the periodic check", deleteStream: true, deaf: true},
		{name: "the consumer, found by the running loop", deaf: true, loop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const stream, durable, event = "gone", "billing_order_placed", "order.placed"
			url, shutdown := startTestNATSJetStream(t)
			defer shutdown()
			bus := durableBus(t, url, stream, "billing", event)
			if tc.deaf {
				bus.js = deafJS{bus.js}
			}
			got := receive(bus, event)
			eventually(t, "the bus is bound", func() bool { return isBound(bus, event) })
			publishUser(t, bus, event, "before")
			wantReceived(t, got, "before")
			if tc.loop {
				// The bus's own loop does not tick during the test.
				go bus.reconcileJetStreamLoop(20 * time.Millisecond)
			}

			admin := jsAdmin(t, url)
			awaitPull(t, admin, stream, durable)
			deleteDurable(t, admin, stream, durable, tc.deleteStream)
			if tc.deaf && !tc.loop {
				if err := probeNATS(bus); err != nil {
					t.Fatalf("fixture: the bus heard of the deletion before the periodic check: %v", err)
				}
			}
			if !tc.loop && (tc.deaf || tc.deleteStream) {
				// The check gives the durable up at its second not-found.
				bus.reconcileJetStream()
				bus.reconcileJetStream()
			}
			eventually(t, "the health check fails", func() bool { return probeNATS(bus) != nil })
			wantLost(t, bus, stream, durable, event)

			// Neither the periodic check, another Subscribe nor a bind attempt
			// still under way creates it.
			bus.reconcileJetStream()
			receive(bus, event)
			if err := bus.bindJSConsumer(event); err != nil {
				t.Fatalf("a bind attempt for the lost event = %v, want it to do nothing", err)
			}
			bus.reconcileJetStream()
			if tc.deleteStream {
				_ = streamInfo(t, url, stream) // fails the test if the stream was not provisioned again
			}
			wantNoConsumer(t, admin, stream, durable)
			publishUser(t, bus, event, "while-lost")
			wantSilent(t, got)
			wantLost(t, bus, stream, durable, event)

			// A restart binds as any boot does and reads what the stream
			// holds. The instance that lost the durable stays unhealthy.
			restarted := durableBus(t, url, stream, "billing", event)
			again := receive(restarted, event)
			if !tc.deleteStream {
				wantReceived(t, again, "before")
			}
			wantReceived(t, again, "while-lost")
			if err := probeNATS(restarted); err != nil {
				t.Fatalf("health check after the restart = %v", err)
			}
			bus.reconcileJetStream()
			wantLost(t, bus, stream, durable, event)
			wantSilent(t, got)
		})
	}
}

// A stream that is gone and has not been provisioned again took the durable
// with it.
func TestNATSBus_JetStream_DurableOfAMissingStreamIsLost(t *testing.T) {
	const stream, durable, event = "nostream", "billing_order_placed", "order.placed"
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()
	bus := durableBus(t, url, stream, "billing", event)
	bus.js = deafJS{bus.js}
	receive(bus, event)
	eventually(t, "the bus is bound", func() bool { return isBound(bus, event) })

	admin := jsAdmin(t, url)
	deleteDurable(t, admin, stream, durable, true)
	bus.reconcileJetStreamConsumers()
	bus.reconcileJetStreamConsumers()
	wantLost(t, bus, stream, durable, event)

	bus.reconcileJetStream()
	_ = streamInfo(t, url, stream)
	wantNoConsumer(t, admin, stream, durable)
}

// The periodic check repairs a refiltered or unlabelled durable. Deleted
// between one of its reads and that write, the durable is not created by the
// repair.
func TestNATSBus_JetStream_RepairDoesNotCreateADeletedDurable(t *testing.T) {
	for _, tc := range []struct {
		name        string
		unlabelled  bool
		afterLookup int
	}{
		{name: "refiltered, deleted after the check's lookup", afterLookup: 1},
		{name: "refiltered, deleted after the claim's lookup", afterLookup: 2},
		{name: "unlabelled, deleted after the check's lookup", unlabelled: true, afterLookup: 1},
		{name: "unlabelled, deleted after the claim's lookup", unlabelled: true, afterLookup: 2},
		{name: "unlabelled, deleted after the leased lookup", unlabelled: true, afterLookup: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const stream, durable, event = "repair", "billing_order_placed", "order.placed"
			url, shutdown := startTestNATSJetStream(t)
			defer shutdown()
			bus := durableBus(t, url, stream, "billing", event, "order.other")
			bus.js = deafJS{bus.js}
			receive(bus, event)
			eventually(t, "the bus is bound", func() bool { return isBound(bus, event) })

			admin := jsAdmin(t, url)
			cfg := consumerInfo(t, url, stream, durable).Config
			if tc.unlabelled {
				cfg.Metadata = nil
			} else {
				cfg.FilterSubject = "order.other"
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := admin.UpdateConsumer(ctx, stream, cfg); err != nil {
				t.Fatalf("update consumer: %v", err)
			}
			lookups := 0
			bus.js = &lookupHookJS{JetStream: bus.js, onLookup: func() {
				if lookups++; lookups == tc.afterLookup {
					deleteDurable(t, admin, stream, durable, false)
				}
			}}

			bus.reconcileJetStream()
			if lookups < tc.afterLookup {
				t.Fatalf("fixture: %d lookup(s), so the durable was never deleted", lookups)
			}
			wantStillBound(t, bus, event)
			wantNoConsumer(t, admin, stream, durable)
			bus.reconcileJetStream()
			wantLost(t, bus, stream, durable, event)
			wantNoConsumer(t, admin, stream, durable)
		})
	}
}

// consumeHookJS runs afterConsume once a new consumer's consume has started,
// before Consume returns to the bind.
type consumeHookJS struct {
	jetstream.JetStream
	afterConsume func()
}

func (h *consumeHookJS) CreateConsumer(ctx context.Context, stream string, cfg jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	c, err := h.JetStream.CreateConsumer(ctx, stream, cfg)
	if err != nil {
		return nil, err
	}
	return hookedConsumer{Consumer: c, afterConsume: h.afterConsume}, nil
}

type hookedConsumer struct {
	jetstream.Consumer
	afterConsume func()
}

func (c hookedConsumer) Consume(h jetstream.MessageHandler, opts ...jetstream.PullConsumeOpt) (jetstream.ConsumeContext, error) {
	cc, err := c.Consumer.Consume(h, opts...)
	if err == nil {
		c.afterConsume()
	}
	return cc, err
}

// The broker can report a deletion before the bind has recorded the consumer:
// the bind must not record it afterwards.
func TestNATSBus_JetStream_DurableDeletedBeforeTheBindIsRecorded(t *testing.T) {
	const stream, durable, event = "early", "billing_order_placed", "order.placed"
	url, shutdown := startTestNATSJetStream(t)
	defer shutdown()
	bus := durableBus(t, url, stream, "billing", event)
	admin := jsAdmin(t, url)
	reported := make(chan struct{})
	bus.js = &consumeHookJS{JetStream: bus.js, afterConsume: func() {
		defer close(reported)
		awaitPull(t, admin, stream, durable)
		deleteDurable(t, admin, stream, durable, false)
		deadline := time.Now().Add(15 * time.Second)
		for probeNATS(bus) == nil {
			if time.Now().After(deadline) {
				t.Error("the deletion was not reported while the bind was in flight")
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}}

	receive(bus, event)
	select {
	case <-reported:
	case <-time.After(40 * time.Second):
		t.Fatal("the bind never started consuming")
	}
	wantNoConsumer(t, admin, stream, durable) // also leaves the bind time to return
	wantLost(t, bus, stream, durable, event)
}

// wantStillBound fails unless bus still counts event's durable as bound and its
// health check passes.
func wantStillBound(t *testing.T, bus *NATSBus, event string) {
	t.Helper()
	if !isBound(bus, event) {
		t.Fatal("the bus gave the durable up")
	}
	if err := probeNATS(bus); err != nil {
		t.Fatalf("health check = %v, want healthy", err)
	}
}

// One check that does not find a deleted durable leaves the bus bound and
// healthy and creates nothing; the second one gives the durable up.
func TestNATSBus_JetStream_DeletedDurableIsGivenUpAtTheSecondCheck(t *testing.T) {
	for _, tc := range []struct {
		name         string
		deleteStream bool
	}{
		{name: "the consumer"},
		{name: "the stream", deleteStream: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const stream, durable, event = "twice", "billing_order_placed", "order.placed"
			url, shutdown := startTestNATSJetStream(t)
			defer shutdown()
			bus := durableBus(t, url, stream, "billing", event)
			bus.js = deafJS{bus.js}
			receive(bus, event)
			eventually(t, "the bus is bound", func() bool { return isBound(bus, event) })

			admin := jsAdmin(t, url)
			deleteDurable(t, admin, stream, durable, tc.deleteStream)

			bus.reconcileJetStream()
			wantStillBound(t, bus, event)
			wantNoConsumer(t, admin, stream, durable)

			bus.reconcileJetStream()
			wantLost(t, bus, stream, durable, event)
			wantNoConsumer(t, admin, stream, durable)
		})
	}
}

// scriptedLookupJS answers consumer lookups from answers, one each: a nil
// entry asks the broker, any other is returned in its place. Once the script is
// used up every lookup asks the broker.
type scriptedLookupJS struct {
	jetstream.JetStream
	answers []error
}

func (s *scriptedLookupJS) Consumer(ctx context.Context, stream, name string) (jetstream.Consumer, error) {
	if len(s.answers) > 0 {
		err := s.answers[0]
		s.answers = s.answers[1:]
		if err != nil {
			return nil, err
		}
	}
	return s.JetStream.Consumer(ctx, stream, name)
}

// Only two not-found answers with no check in between that found the durable
// give it up. A check that gets no answer counts neither way.
func TestNATSBus_JetStream_NotFoundAnswersMustBeConsecutive(t *testing.T) {
	var (
		found    error
		missing  = jetstream.ErrConsumerNotFound
		noStream = jetstream.ErrStreamNotFound
		noAnswer = context.DeadlineExceeded
	)
	for _, tc := range []struct {
		name    string
		answers []error
		lost    bool
	}{
		{name: "one not-found", answers: []error{missing}},
		{name: "two in a row", answers: []error{missing, missing}, lost: true},
		{name: "found in between", answers: []error{missing, found, missing}},
		{name: "found in between, then two in a row", answers: []error{missing, found, missing, missing}, lost: true},
		{name: "no answer alone", answers: []error{noAnswer, noAnswer}},
		{name: "no answer in between", answers: []error{missing, noAnswer, missing}, lost: true},
		{name: "stream not found once", answers: []error{noStream}},
		{name: "stream not found twice", answers: []error{noStream, noStream}, lost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const stream, durable, event = "scripted", "billing_order_placed", "order.placed"
			url, shutdown := startTestNATSJetStream(t)
			defer shutdown()
			bus := durableBus(t, url, stream, "billing", event)
			got := receive(bus, event)
			eventually(t, "the bus is bound", func() bool { return isBound(bus, event) })
			script := &scriptedLookupJS{JetStream: bus.js, answers: tc.answers}
			bus.js = script

			for range tc.answers {
				bus.reconcileJetStreamConsumers()
			}
			if len(script.answers) != 0 {
				t.Fatalf("fixture: %d scripted answer(s) were never asked for", len(script.answers))
			}
			if tc.lost {
				wantLost(t, bus, stream, durable, event)
				return
			}
			wantStillBound(t, bus, event)
			publishUser(t, bus, event, "still-consuming")
			wantReceived(t, got, "still-consuming")
		})
	}
}
