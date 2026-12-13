package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/eventbus"
	"github.com/inxpired/hexago-runtime/intersvcauth"
	"github.com/inxpired/hexago-runtime/resilience"
	natstest "github.com/nats-io/nats-server/v2/test"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// claimBudgetStore stops serving claims after budget calls, so a drain
// that would otherwise re-claim the same failing batch forever ends —
// and the test can count how many claims it took.
type claimBudgetStore struct {
	*MemStore
	budget, claims int
}

func (s *claimBudgetStore) Claim(ctx context.Context, n int) ([]Record, error) {
	s.claims++
	if s.claims > s.budget {
		return nil, errors.New("claim budget exhausted")
	}
	return s.MemStore.Claim(ctx, n)
}

// TestRelay_RequeueDelayDoublesAndCaps pins the backoff schedule:
// base·2^(attempts-1), capped, with no overflow for absurd attempt
// counts, and a zero delay when the backoff is disabled.
func TestRelay_RequeueDelayDoublesAndCaps(t *testing.T) {
	r := NewRelay(NewMemStore(), &fakePublisher{})
	for attempts, want := range map[int]time.Duration{
		1:    DefaultRequeueBackoff,
		2:    2 * DefaultRequeueBackoff,
		3:    4 * DefaultRequeueBackoff,
		6:    32 * DefaultRequeueBackoff,
		7:    DefaultRequeueBackoffCap, // 64s, capped at 1m
		1000: DefaultRequeueBackoffCap,
	} {
		if got := r.requeueDelay(attempts); got != want {
			t.Errorf("requeueDelay(%d) = %v, want %v", attempts, got, want)
		}
	}
	off := NewRelay(NewMemStore(), &fakePublisher{}, WithRequeueBackoff(0, time.Hour))
	if got := off.requeueDelay(5); got != 0 {
		t.Errorf("disabled backoff: requeueDelay(5) = %v, want 0", got)
	}
	low := NewRelay(NewMemStore(), &fakePublisher{}, WithRequeueBackoff(time.Second, time.Millisecond))
	if got := low.requeueDelay(3); got != time.Second {
		t.Errorf("ceiling below base: requeueDelay(3) = %v, want the base 1s", got)
	}
}

// TestRelay_FailedRecordHiddenForItsBackoff is the regression: a
// record whose publish failed was requeued with leased_until = 0, so the
// very next Claim served it again. Now it is hidden for the backoff, and
// the backoff doubles with each failure.
func TestRelay_FailedRecordHiddenForItsBackoff(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	store := NewMemStore()
	store.now = clk.now
	_ = store.Enqueue(context.Background(), Record{ID: "id-1", Subject: "poison"})
	pub := &fakePublisher{failSubjects: map[string]bool{"poison": true}}
	relay := NewRelay(store, pub, WithRetry(fastRetry(t, 1)),
		WithRequeueBackoff(10*time.Second, time.Minute))
	relay.now = clk.now // the ordering hold runs on the same clock

	relay.drainAll(context.Background())
	if got, _ := store.Claim(context.Background(), 10); len(got) != 0 {
		t.Fatalf("failed record re-served immediately (%d records): no requeue backoff", len(got))
	}
	clk.advance(10 * time.Second)
	relay.drainAll(context.Background()) // due: second attempt, fails again
	if pub.count() != 2 {
		t.Fatalf("publishes = %d, want 2 (the record is due after its 10s backoff)", pub.count())
	}
	clk.advance(10 * time.Second) // < the doubled 20s backoff
	relay.drainAll(context.Background())
	if pub.count() != 2 {
		t.Fatalf("publishes = %d, want still 2: the second failure must back off 20s", pub.count())
	}
	clk.advance(10 * time.Second)
	relay.drainAll(context.Background())
	if pub.count() != 3 {
		t.Fatalf("publishes = %d, want 3 once the 20s backoff elapsed", pub.count())
	}
}

// TestRelay_PoisonBatchDoesNotStarveNewerRecords is the failure
// scenario: a full batch of records that can never be published (a
// removed event type) was re-claimed first on every round — drainAll
// looped on the full batch — so the newer records behind it were never
// delivered. With the backoff the poison rows step aside, and a round
// that delivers nothing ends the drain instead of looping. The ordering
// hold is disabled here to isolate the backoff; the bounded
// stall under the default hold is pinned in this file.
func TestRelay_PoisonBatchDoesNotStarveNewerRecords(t *testing.T) {
	store := &claimBudgetStore{MemStore: NewMemStore(), budget: 20}
	for _, id := range []string{"id-01", "id-02", "id-03"} {
		_ = store.Enqueue(context.Background(), Record{ID: id, Subject: "removed.event"})
	}
	for _, id := range []string{"id-04", "id-05"} {
		_ = store.Enqueue(context.Background(), Record{ID: id, Subject: "book.created"})
	}
	pub := &fakePublisher{failSubjects: map[string]bool{"removed.event": true}}
	relay := NewRelay(store, pub, WithBatchSize(3), WithRetry(fastRetry(t, 1)), WithOrderingHold(0))

	relay.drainAll(context.Background()) // round 1: the poison batch fails
	relay.drainAll(context.Background()) // the next tick: newer records

	for _, id := range []string{"id-04", "id-05"} {
		if row, _ := store.row(id); !row.delivered {
			t.Fatalf("%s never delivered: the poison batch starved it (claims=%d)", id, store.claims)
		}
	}
	if store.claims > 4 {
		t.Fatalf("drain took %d claims, want at most 4: a no-progress round must end the drain", store.claims)
	}
}

// TestRelay_NoProgressRoundEndsDrainWithBackoffDisabled pins the drainAll
// guard on its own: with the backoff disabled a failed full batch is
// claimable again at once, and only the no-progress stop keeps the drain
// from spinning on it.
func TestRelay_NoProgressRoundEndsDrainWithBackoffDisabled(t *testing.T) {
	store := &claimBudgetStore{MemStore: NewMemStore(), budget: 50}
	for _, id := range []string{"id-1", "id-2"} {
		_ = store.Enqueue(context.Background(), Record{ID: id, Subject: "poison"})
	}
	pub := &fakePublisher{failSubjects: map[string]bool{"poison": true}}
	relay := NewRelay(store, pub, WithBatchSize(2), WithRetry(fastRetry(t, 1)),
		WithRequeueBackoff(0, 0))
	relay.drainAll(context.Background())
	if store.claims != 1 {
		t.Fatalf("drain took %d claims of a failing full batch, want 1", store.claims)
	}
}

// relay_test.go — an outbox record must not carry the
// producing request's deadline. The deadline is absolute: a record
// relayed after it passed (a relay backoff, a broker outage, a consumer
// that was down) arrived with an already-expired context, the consumer
// treated it as a permanent failure, and JetStream Term'd it — the event
// was lost while the business write it described stayed committed.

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

// A record persisted before the capture change still carries the header; the relay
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
	sub, err := eventbus.NewNATS(silentLogger(), eventbus.NATSConfig{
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

	NewRelay(store, pub, WithRetry(fastRetry(t, 1)), WithLogger(silentLogger())).drainAll(context.Background())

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

	// A row written before the capture change: its stored deadline passed long ago.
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
	NewRelay(store, pub, WithRetry(fastRetry(t, 1)), WithLogger(silentLogger())).drainAll(context.Background())

	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("a pre-#5117 record with a stored, expired deadline was never handled (#5117: the relay must strip it)")
	}
}

// relay_test.go — the Phase 2 acceptance:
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
	bus, err := eventbus.NewNATS(silentLogger(), eventbus.NATSConfig{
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

	relay := NewRelay(store, bus, WithRetry(fastRetry(t, 1)), WithLogger(silentLogger()))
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

	relay := NewRelay(store, bus, WithRetry(fastRetry(t, 1)), WithLogger(silentLogger()))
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

// flakySubjectPublisher fails each subject's first failures[subject]
// publishes, then accepts it, recording the accepted order.
type flakySubjectPublisher struct {
	mu        sync.Mutex
	failures  map[string]int
	attempted []string
	accepted  []string
}

func (p *flakySubjectPublisher) PublishRaw(_ context.Context, subject string, _ []byte, _ map[string]string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.attempted = append(p.attempted, subject)
	if p.failures[subject] != 0 { // < 0 fails forever
		p.failures[subject]--
		return errors.New("transport rejected " + subject)
	}
	p.accepted = append(p.accepted, subject)
	return nil
}

func (p *flakySubjectPublisher) acceptedOrder() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.accepted...)
}

func (p *flakySubjectPublisher) attempts() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.attempted)
}

// orderedRelay builds a relay over a MemStore whose clock, and the
// relay's own, is clk; retries are single-shot so each drain is one
// attempt per record.
func orderedRelay(t *testing.T, clk *fakeClock, pub RawPublisher) (*Relay, *MemStore) {
	t.Helper()
	store := NewMemStore()
	store.now = clk.now
	relay := NewRelay(store, pub, WithRetry(fastRetry(t, 1)))
	relay.now = clk.now
	return relay, store
}

func enqueueSubjects(t *testing.T, s Store, subjects ...string) {
	t.Helper()
	for i, sub := range subjects {
		id := "id-" + string(rune('a'+i))
		if err := s.Enqueue(context.Background(), Record{ID: id, Subject: sub}); err != nil {
			t.Fatalf("enqueue %s: %v", id, err)
		}
	}
}

func equalOrder(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// TestRelay_TransientFailureKeepsEnqueueOrder is the failure
// scenario: book.created hit a transient publish failure and deliverBatch
// `continue`d, so book.updated reached consumers first and left a stale
// read model. Now the batch stops at the failure: the later records are
// released with no attempt counted against them, the relay claims nothing
// until the failed record is due, and the retry delivers in enqueue order.
func TestRelay_TransientFailureKeepsEnqueueOrder(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	pub := &flakySubjectPublisher{failures: map[string]int{"book.created": 1}}
	relay, store := orderedRelay(t, clk, pub)
	enqueueSubjects(t, store, "book.created", "book.updated", "book.archived")

	relay.drainAll(context.Background())
	if got := pub.acceptedOrder(); len(got) != 0 {
		t.Fatalf("delivered %v past the failed book.created, want nothing until it is retried", got)
	}
	for _, id := range []string{"id-b", "id-c"} {
		if row, _ := store.row(id); row.rec.Attempts != 0 || row.leaseToken != "" {
			t.Fatalf("%s: Attempts=%d token=%q, want released untried (0, \"\")", id, row.rec.Attempts, row.leaseToken)
		}
	}
	relay.drainAll(context.Background()) // still inside the 1s backoff
	if pub.attempts() != 1 {
		t.Fatalf("publish attempts = %d during the hold, want 1", pub.attempts())
	}

	clk.advance(DefaultRequeueBackoff)
	relay.drainAll(context.Background())
	want := []string{"book.created", "book.updated", "book.archived"}
	if got := pub.acceptedOrder(); !equalOrder(got, want) {
		t.Fatalf("delivery order = %v, want enqueue order %v", got, want)
	}
}

// TestRelay_RecordBeyondHoldIsDeliveredPast pins the liveness half of the
// trade-off: a record that has already failed more than the
// ordering hold is treated as poison — logged, requeued on its own
// backoff — and the later records of its batch are delivered past it in
// the same pass, with no hold.
func TestRelay_RecordBeyondHoldIsDeliveredPast(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	pub := &flakySubjectPublisher{failures: map[string]int{"removed.event": -1}}
	relay, store := orderedRelay(t, clk, pub)
	_ = store.Enqueue(context.Background(), Record{ID: "id-a", Subject: "removed.event", Attempts: DefaultOrderingHold})
	_ = store.Enqueue(context.Background(), Record{ID: "id-b", Subject: "book.created"})
	_ = store.Enqueue(context.Background(), Record{ID: "id-c", Subject: "book.updated"})

	relay.drainAll(context.Background())
	if got, want := pub.acceptedOrder(), []string{"book.created", "book.updated"}; !equalOrder(got, want) {
		t.Fatalf("delivered %v, want %v past the poison record", got, want)
	}
	if relay.holding() {
		t.Fatal("relay holds for a record already past the ordering hold")
	}
	row, _ := store.row("id-a")
	if row.rec.Attempts != DefaultOrderingHold+1 || row.delivered {
		t.Fatalf("poison record: Attempts=%d delivered=%v, want %d and false", row.rec.Attempts, row.delivered, DefaultOrderingHold+1)
	}
}

// TestRelay_LaterFailureInBatchHoldsOnItsOwnAttempts pins the
// second-failure rule: after skipping past a poison record, a later
// failure in the same batch is judged on ITS attempt count — still within
// the hold, so it stops the batch and holds the line.
func TestRelay_LaterFailureInBatchHoldsOnItsOwnAttempts(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	pub := &flakySubjectPublisher{failures: map[string]int{"removed.event": -1, "book.created": 1}}
	relay, store := orderedRelay(t, clk, pub)
	_ = store.Enqueue(context.Background(), Record{ID: "id-a", Subject: "removed.event", Attempts: DefaultOrderingHold})
	_ = store.Enqueue(context.Background(), Record{ID: "id-b", Subject: "book.created"})
	_ = store.Enqueue(context.Background(), Record{ID: "id-c", Subject: "book.updated"})

	relay.drainAll(context.Background())
	if got := pub.acceptedOrder(); len(got) != 0 {
		t.Fatalf("delivered %v, want nothing: book.created failed within the hold", got)
	}
	if !relay.holding() {
		t.Fatal("relay not holding after a failure within the ordering hold")
	}
	if row, _ := store.row("id-c"); row.rec.Attempts != 0 {
		t.Fatalf("book.updated Attempts = %d, want 0 (released untried)", row.rec.Attempts)
	}
	clk.advance(DefaultRequeueBackoff)
	relay.drainAll(context.Background())
	if got, want := pub.acceptedOrder(), []string{"book.created", "book.updated"}; !equalOrder(got, want) {
		t.Fatalf("delivery order = %v, want %v", got, want)
	}
}

// TestRelay_HoldClaimsNothingUntilDue pins that a hold is a real hold: a
// drain during it (a poll tick or a Kick) claims nothing, so a record
// enqueued meanwhile cannot overtake the failed one.
func TestRelay_HoldClaimsNothingUntilDue(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	mem := NewMemStore()
	mem.now = clk.now
	store := &claimBudgetStore{MemStore: mem, budget: 100}
	pub := &flakySubjectPublisher{failures: map[string]int{"book.created": 1}}
	relay := NewRelay(store, pub, WithRetry(fastRetry(t, 1)))
	relay.now = clk.now
	_ = store.Enqueue(context.Background(), Record{ID: "id-a", Subject: "book.created"})

	relay.drainAll(context.Background())
	claims := store.claims
	_ = store.Enqueue(context.Background(), Record{ID: "id-b", Subject: "book.updated"})
	relay.Kick()
	relay.drainAll(context.Background())
	if store.claims != claims {
		t.Fatalf("drain during the hold claimed (%d claims, was %d)", store.claims, claims)
	}
	clk.advance(DefaultRequeueBackoff)
	relay.drainAll(context.Background())
	if got, want := pub.acceptedOrder(), []string{"book.created", "book.updated"}; !equalOrder(got, want) {
		t.Fatalf("delivery order = %v, want %v", got, want)
	}
}

// TestRelay_PoisonStallIsBoundedUnderDefaultHold pins the cost side of
// the trade-off with the defaults: records that can never be published
// stall the queue — each for its ordering hold (1s+2s+4s), once — and
// then the newer records flow. Before the fix they stalled it
// forever.
func TestRelay_PoisonStallIsBoundedUnderDefaultHold(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	pub := &flakySubjectPublisher{failures: map[string]int{"removed.event": -1}}
	relay, store := orderedRelay(t, clk, pub)
	enqueueSubjects(t, store, "removed.event", "removed.event", "book.created")

	elapsed := time.Duration(0)
	for ; elapsed <= time.Minute; elapsed += time.Second {
		relay.drainAll(context.Background())
		if row, _ := store.row("id-c"); row.delivered {
			break
		}
		clk.advance(time.Second)
	}
	// Two poison records, each held for 1s+2s+4s = 7s before it is
	// skipped past: the good record is delivered within 2×7s.
	if row, _ := store.row("id-c"); !row.delivered {
		t.Fatalf("book.created still undelivered after %v behind two poison records", elapsed)
	}
	if elapsed > 14*time.Second {
		t.Fatalf("stall lasted %v, want at most 14s (two poison records × the 7s hold)", elapsed)
	}
}

// relay_test.go — the executed multi-relay proof of the
// fix: several per-context binaries run one relay each over ONE
// shared outbox table, each publishing into ITS OWN in-process bus. Before
// origin scoping, a relay claimed any binary's record and deleted it after
// "delivering" it to a bus with no subscriber for it, so the record was lost
// (to the writer's own subscribers too). With origin-scoped stores a relay
// only claims its own binary's records.
//
// Every case here drives two REAL relays (each with its own LocalBus and a
// project-wide-style registry that decodes every event), over two views of
// one MemStore, deterministically (drainAll, no goroutines), in BOTH drain
// orders. The unscoped case pins the documented claim-everything behaviour,
// which is also the red evidence for the isolation: the identical rig over
// unscoped stores loses the record.

// isoNode is one binary of the rig: its store view, its own bus, its relay
// and a count of the events its (optional) subscriber received.
type isoNode struct {
	name  string
	store *MemStore
	relay *Relay
	got   int
}

// newIsoNode builds one binary: a relay over store publishing into a fresh
// LocalBus whose registry decodes the event (as the generated project-wide
// registry does); subscribe controls whether any handler is registered on
// that bus.
func newIsoNode(name string, store *MemStore, subscribe bool) *isoNode {
	n := &isoNode{name: name, store: store}
	bus := eventbus.New(silentLogger())
	reg := eventbus.NewLocalRegistry()
	reg.Register("substrate.test", func() eventbus.DomainEvent { return substrateTestEvent{} })
	if subscribe {
		bus.Subscribe("substrate.test", func(_ context.Context, _ eventbus.DomainEvent) error {
			n.got++
			return nil
		})
	}
	n.relay = NewRelay(store, eventbus.NewLocalRaw(bus, reg),
		WithLogger(silentLogger()), WithRequeueBackoff(0, 0), WithOrderingHold(0))
	return n
}

// pending reports how many undelivered rows the backing still holds.
func isoPending(s *MemStore) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.rows {
		if !r.delivered {
			n++
		}
	}
	return n
}

func isoEnqueue(t *testing.T, s *MemStore, id string) {
	t.Helper()
	payload, err := json.Marshal(substrateTestEvent{ID: id})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := s.Enqueue(context.Background(), Record{ID: id, Subject: "substrate.test", Payload: payload, CreatedAt: time.Now()}); err != nil {
		t.Fatalf("Enqueue %s: %v", id, err)
	}
}

// TestRelayOriginIsolation_NoRecordLossAcrossBinaries is the
// deterministic repro. Binary A (the writer) subscribes to its own event;
// binary B has no subscriber. B's relay drains FIRST (the order that used to
// lose the record), then A's.
func TestRelayOriginIsolation_NoRecordLossAcrossBinaries(t *testing.T) {
	for _, order := range []string{"b-first", "a-first"} {
		t.Run(order, func(t *testing.T) {
			ctx := context.Background()
			base := NewMemStore()
			a := newIsoNode("a", base.ForOrigin("a"), true)
			b := newIsoNode("b", base.ForOrigin("b"), false)
			isoEnqueue(t, a.store, "iso-0001")

			first, second := b, a
			if order == "a-first" {
				first, second = a, b
			}
			first.relay.drainAll(ctx)
			if first == b {
				if got := isoPending(base); got != 1 {
					t.Fatalf("B's relay drained and %d record(s) remain pending, want 1: B claimed (and deleted) A's record", got)
				}
			}
			second.relay.drainAll(ctx)

			if a.got != 1 {
				t.Fatalf("A's subscriber received %d event(s), want exactly 1 (the record was lost or duplicated)", a.got)
			}
			if got := isoPending(base); got != 0 {
				t.Fatalf("%d record(s) still pending after both relays drained, want 0 (delivered then deleted)", got)
			}
			if b.got != 0 {
				t.Fatalf("B received %d event(s), want 0 (it has no subscriber)", b.got)
			}
		})
	}
}

// TestRelayOriginIsolation_UnscopedStoresStillClaimEverything pins the
// documented unscoped semantic (today's behaviour, kept for a project that
// only bumps hexago): over UNSCOPED views the same rig loses the record when
// the subscriber-less binary drains first. This is the red evidence for the
// scoped test above: remove the origin filter and that test degrades to this
// outcome.
func TestRelayOriginIsolation_UnscopedStoresStillClaimEverything(t *testing.T) {
	ctx := context.Background()
	base := NewMemStore()
	a := newIsoNode("a", base.ForOrigin(""), true)
	b := newIsoNode("b", base.ForOrigin(""), false)
	isoEnqueue(t, a.store, "iso-0002")

	b.relay.drainAll(ctx)
	a.relay.drainAll(ctx)

	if a.got != 0 {
		t.Fatalf("unscoped A received %d event(s), want 0: the documented claim-everything behaviour lets B take the record", a.got)
	}
	if got := isoPending(base); got != 0 {
		t.Fatalf("%d record(s) pending, want 0: B delivered it to its subscriber-less bus and deleted it", got)
	}
}

// TestRelayOriginIsolation_MixedDeploymentLegacyRowDrainsOnce covers the
// rolling-upgrade window: a record written by an unscoped (not yet upgraded)
// binary is claimable by a scoped relay, so pending rows at upgrade time
// drain exactly once and nothing is stranded.
func TestRelayOriginIsolation_MixedDeploymentLegacyRowDrainsOnce(t *testing.T) {
	ctx := context.Background()
	base := NewMemStore()
	isoEnqueue(t, base, "iso-legacy") // unscoped writer: no origin stamped
	a := newIsoNode("a", base.ForOrigin("a"), true)

	a.relay.drainAll(ctx)

	if a.got != 1 || isoPending(base) != 0 {
		t.Fatalf("scoped relay: got=%d pending=%d, want the legacy record delivered once and deleted", a.got, isoPending(base))
	}
}

// relay_test.go — warn-once only after the
// requeue lands, a parked-row COUNT that costs nothing without a consumer and
// never stalls Run, and a Health that tells "cannot count" from "count failed".

// countingStore wraps a Store with an Unparker whose ParkedCount is scripted.
type countingStore struct {
	Store
	calls atomic.Int32
	count func(ctx context.Context) (int, error)
}

func (c *countingStore) Unpark(context.Context, []string) error { return nil }

func (c *countingStore) ParkedCount(ctx context.Context) (int, error) {
	c.calls.Add(1)
	if c.count == nil {
		return 0, nil
	}
	return c.count(ctx)
}

// TestRelay_RefreshParkedSkipsTheCountWithoutAnObserver: the periodic COUNT
// exists only to feed the gauge observer; without one it is pure load.
func TestRelay_RefreshParkedSkipsTheCountWithoutAnObserver(t *testing.T) {
	st := &countingStore{Store: NewMemStore(WithParkAfter(1))}
	r := NewRelay(st, &fakePublisher{})
	r.refreshParked(context.Background())
	if got := st.calls.Load(); got != 0 {
		t.Fatalf("refreshParked issued %d ParkedCount call(s) with no observer registered, want 0", got)
	}
}

// TestRelay_RefreshParkedBoundsTheCount: the COUNT runs under a deadline of at
// most DefaultParkedRefresh, so a slow store cannot hold the poll loop.
func TestRelay_RefreshParkedBoundsTheCount(t *testing.T) {
	var deadline time.Time
	var hasDeadline bool
	st := &countingStore{Store: NewMemStore(WithParkAfter(1)), count: func(ctx context.Context) (int, error) {
		deadline, hasDeadline = ctx.Deadline()
		return 0, nil
	}}
	r := NewRelay(st, &fakePublisher{}, WithParkedObserver(func(int) {}))
	start := time.Now()
	r.refreshParked(context.Background())
	if !hasDeadline {
		t.Fatal("ParkedCount ran on a context with no deadline")
	}
	if d := deadline.Sub(start); d > DefaultParkedRefresh+time.Second {
		t.Fatalf("ParkedCount deadline is %v away, want at most DefaultParkedRefresh (%v)", d, DefaultParkedRefresh)
	}
}

// TestRelay_RunIsNotBlockedByASlowParkedCount: a ParkedCount that hangs must
// not stop the relay from delivering newly enqueued records.
func TestRelay_RunIsNotBlockedByASlowParkedCount(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	st := &countingStore{Store: NewMemStore(), count: func(ctx context.Context) (int, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return 0, ctx.Err()
	}}
	pub := &fakePublisher{}
	r := NewRelay(st, pub, WithPollInterval(5*time.Millisecond), WithParkedObserver(func(int) {}))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = r.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	for st.calls.Load() == 0 { // Run is now inside the (hanging) COUNT
		time.Sleep(time.Millisecond)
	}
	if err := st.Enqueue(ctx, Record{ID: "late-1", Subject: "s"}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for publishedCount(pub) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("a record enqueued while ParkedCount hangs was not delivered: Run is blocked on the COUNT")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestRelay_HealthDistinguishesACountFailureFromUnsupported: a transient
// ParkedCount failure must not read as "this store cannot count".
func TestRelay_HealthDistinguishesACountFailureFromUnsupported(t *testing.T) {
	boom := errors.New("db down")
	st := &countingStore{Store: NewMemStore(), count: func(context.Context) (int, error) { return 0, boom }}
	r := NewRelay(st, &fakePublisher{})
	h := r.Health(context.Background())
	if !h.ParkedSupported || !errors.Is(h.ParkedErr, boom) {
		t.Fatalf("Health = %+v after a transient count failure, want ParkedSupported true with ParkedErr %v", h, boom)
	}

	unsupported := &countingStore{Store: NewMemStore(), count: func(context.Context) (int, error) { return 0, ErrParkedCountUnsupported }}
	if h := NewRelay(unsupported, &fakePublisher{}).Health(context.Background()); h.ParkedSupported {
		t.Fatalf("Health = %+v for ErrParkedCountUnsupported, want ParkedSupported false", h)
	}
}

// failFirstRequeueStore fails its first Requeue without delegating.
type failFirstRequeueStore struct {
	Store
	failed atomic.Bool
}

func (f *failFirstRequeueStore) Requeue(ctx context.Context, token string, ids []string, d time.Duration) error {
	if f.failed.CompareAndSwap(false, true) {
		return errors.New("requeue: db down")
	}
	return f.Store.Requeue(ctx, token, ids, d)
}

// TestRelay_WarnsOnlyWhenTheRequeueLands: the threshold warning is logged once
// the new attempt count is persisted; a failed requeue (the record is
// re-claimed and re-fails at the same count) must not double-fire it.
func TestRelay_WarnsOnlyWhenTheRequeueLands(t *testing.T) {
	var buf bytes.Buffer
	st := &failFirstRequeueStore{Store: NewMemStore(WithLeaseTTL(time.Millisecond))}
	r := failingRelay(t, st, WithLogger(warnLogger(&buf)), WithWarnAfterAttempts(1))
	ctx := context.Background()

	r.drainAll(ctx) // publish fails, Requeue fails: nothing persisted
	if got := warnCount(buf.String()); got != 0 {
		t.Fatalf("warned %d time(s) although the requeue did not land\n%s", got, buf.String())
	}
	time.Sleep(5 * time.Millisecond) // the lease lapses
	r.drainAll(ctx)                  // same attempt count, Requeue lands
	if got := warnCount(buf.String()); got != 1 {
		t.Fatalf("threshold warnings = %d, want exactly 1\n%s", got, buf.String())
	}
}

func publishedCount(p *fakePublisher) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

func fastRetry(t *testing.T, maxAttempts int) *resilience.Retry {
	t.Helper()
	r, err := resilience.NewRetry(resilience.RetryConfig{
		MaxAttempts: maxAttempts,
		BaseBackoff: time.Millisecond,
		BackoffCap:  2 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("new retry: %v", err)
	}
	return r
}

// flakyMarkStore fails the first failMarks MarkDelivered calls — modeling a
// relay that publishes then crashes before recording delivery.
type flakyMarkStore struct {
	*MemStore
	failMarks int
	marks     int
}

func (s *flakyMarkStore) MarkDelivered(ctx context.Context, leaseToken string, ids []string) error {
	s.marks++
	if s.marks <= s.failMarks {
		return errors.New("mark failed (simulated crash before commit)")
	}
	return s.MemStore.MarkDelivered(ctx, leaseToken, ids)
}

type failClaimStore struct{ *MemStore }

func (failClaimStore) Claim(context.Context, int) ([]Record, error) {
	return nil, errors.New("claim failed")
}

// partialClaimStore's first Claim leases up to `leased` records and then
// fails, handing back what it leased with the error — a per-record store
// (MongoStore) hit by a blip part-way through a claim.
type partialClaimStore struct {
	*MemStore
	leased int
	failed bool
}

func (s *partialClaimStore) Claim(ctx context.Context, n int) ([]Record, error) {
	if s.failed {
		return s.MemStore.Claim(ctx, n)
	}
	s.failed = true
	recs, _ := s.MemStore.Claim(ctx, min(n, s.leased))
	return recs, errors.New("claim failed part-way")
}

// TestRelay_DeliversTheRecordsOfAPartlyFailedClaim is the relay half of
// a claim that failed part-way returns the records it had already
// leased, and the relay delivers them instead of dropping them on the
// floor — where they would stay leased, and undelivered, for the TTL.
func TestRelay_DeliversTheRecordsOfAPartlyFailedClaim(t *testing.T) {
	store := &partialClaimStore{MemStore: NewMemStore(WithLeaseTTL(time.Hour)), leased: 2}
	for _, id := range []string{"id-1", "id-2", "id-3"} {
		_ = store.Enqueue(context.Background(), Record{ID: id, Subject: "sub-" + id})
	}
	pub := &fakePublisher{}
	relay := NewRelay(store, pub, WithRetry(fastRetry(t, 1)))
	relay.drainAll(context.Background())

	for _, id := range []string{"id-1", "id-2"} {
		if row, _ := store.row(id); !row.delivered {
			t.Fatalf("%s leased by the failed claim but not delivered: stranded for the lease TTL", id)
		}
	}
	if got := pub.subjects(); len(got) != 2 {
		t.Fatalf("published %v, want just the two leased records (the drain stops on the claim error)", got)
	}
	relay.drainAll(context.Background()) // the next tick picks up the rest
	if row, _ := store.row("id-3"); !row.delivered {
		t.Fatal("id-3 not delivered on the next drain")
	}
}

type failRequeueStore struct{ *MemStore }

func (failRequeueStore) Requeue(context.Context, string, []string, time.Duration) error {
	return errors.New("requeue failed")
}

// tokenRecorder wraps a MemStore and records every lease token the relay
// hands to MarkDelivered/Requeue, next to the tokens Claim issued.
type tokenRecorder struct {
	*MemStore
	claimed, marked, requeued []string
}

func (s *tokenRecorder) Claim(ctx context.Context, n int) ([]Record, error) {
	recs, err := s.MemStore.Claim(ctx, n)
	for _, r := range recs {
		s.claimed = append(s.claimed, r.LeaseToken)
	}
	return recs, err
}

func (s *tokenRecorder) MarkDelivered(ctx context.Context, leaseToken string, ids []string) error {
	s.marked = append(s.marked, leaseToken)
	return s.MemStore.MarkDelivered(ctx, leaseToken, ids)
}

func (s *tokenRecorder) Requeue(ctx context.Context, leaseToken string, ids []string, retryAfter time.Duration) error {
	s.requeued = append(s.requeued, leaseToken)
	return s.MemStore.Requeue(ctx, leaseToken, ids, retryAfter)
}

// TestRelay_PassesClaimLeaseTokenToMarkAndRequeue pins the relay half of
// MarkDelivered and Requeue carry the token the batch's Claim
// stamped — the predicate that stops a relay whose lease expired from
// deleting or requeueing rows another replica has re-claimed.
func TestRelay_PassesClaimLeaseTokenToMarkAndRequeue(t *testing.T) {
	store := &tokenRecorder{MemStore: NewMemStore()}
	for _, id := range []string{"id-1", "id-2"} {
		if err := store.Enqueue(context.Background(), Record{ID: id, Subject: "sub-" + id}); err != nil {
			t.Fatalf("enqueue: %v", err)
		}
	}
	pub := &fakePublisher{failSubjects: map[string]bool{"sub-id-2": true}}
	relay := NewRelay(store, pub, WithRetry(fastRetry(t, 1)))
	relay.drainAll(context.Background())

	if len(store.claimed) == 0 || store.claimed[0] == "" {
		t.Fatalf("Claim issued tokens %q, want a non-empty token", store.claimed)
	}
	tok := store.claimed[0]
	if len(store.marked) != 1 || store.marked[0] != tok {
		t.Fatalf("MarkDelivered tokens = %q, want exactly the claim's %q", store.marked, tok)
	}
	if len(store.requeued) != 1 || store.requeued[0] != tok {
		t.Fatalf("Requeue tokens = %q, want exactly the claim's %q", store.requeued, tok)
	}
	if row, _ := store.row("id-1"); !row.delivered {
		t.Fatal("id-1 not delivered: the relay's MarkDelivered did not match its own lease")
	}
	if row, _ := store.row("id-2"); row.rec.Attempts != 1 {
		t.Fatalf("id-2 Attempts = %d, want 1: the relay's Requeue did not match its own lease", row.rec.Attempts)
	}
}

func TestRelay_DrainDeliversInIDOrderAndMarks(t *testing.T) {
	store := NewMemStore()
	for _, id := range []string{"id-03", "id-01", "id-05", "id-02", "id-04"} {
		if err := store.Enqueue(context.Background(), Record{ID: id, Subject: "sub-" + id}); err != nil {
			t.Fatalf("enqueue: %v", err)
		}
	}
	pub := &fakePublisher{}
	// Batch of 2 forces the multi-round drain loop over 5 records.
	relay := NewRelay(store, pub, WithBatchSize(2), WithRetry(fastRetry(t, 1)))
	relay.drainAll(context.Background())

	want := []string{"sub-id-01", "sub-id-02", "sub-id-03", "sub-id-04", "sub-id-05"}
	got := pub.subjects()
	if len(got) != len(want) {
		t.Fatalf("published %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("publish order[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if p := store.pending(); len(p) != 0 {
		t.Fatalf("after drain %d rows still pending, want 0", len(p))
	}
}

// TestRelay_StampsMsgIDHeaderWithoutMutatingRecord pins the
// Phase 2 broker-dedup contract (design §5): every raw publish carries
// [MsgIDHeader] valued with the record's ULID — the key a JetStream
// stream dedups crash-republishes on — merged with (never replacing,
// never mutating) the enqueue-time headers. The enqueued map must stay
// untouched: the relay publishes through a fresh copy, so the durable
// record's stored headers remain exactly what was captured at enqueue.
func TestRelay_StampsMsgIDHeaderWithoutMutatingRecord(t *testing.T) {
	store := NewMemStore()
	enqueued := map[string]string{"traceparent": "00-abc-def-01"}
	if err := store.Enqueue(context.Background(), Record{
		ID:      "01TESTULID",
		Subject: "payment.posted",
		Headers: enqueued,
	}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	pub := &fakePublisher{}
	relay := NewRelay(store, pub, WithRetry(fastRetry(t, 1)))
	relay.drainAll(context.Background())

	if got := pub.count(); got != 1 {
		t.Fatalf("PublishRaw called %d times, want 1", got)
	}
	pub.mu.Lock()
	got := pub.calls[0].headers
	pub.mu.Unlock()
	if got[MsgIDHeader] != "01TESTULID" {
		t.Fatalf("published headers[%q] = %q, want the record ID %q", MsgIDHeader, got[MsgIDHeader], "01TESTULID")
	}
	if got["traceparent"] != "00-abc-def-01" {
		t.Fatalf("published headers lost the enqueue-time traceparent: %v", got)
	}
	if _, leaked := enqueued[MsgIDHeader]; leaked {
		t.Fatalf("relay mutated the record's stored header map: %v", enqueued)
	}
}

func TestRelay_PublishFailureRetriesThenRequeuesWithoutMarking(t *testing.T) {
	store := NewMemStore()
	_ = store.Enqueue(context.Background(), Record{ID: "id-1", Subject: "s"})
	pub := &fakePublisher{failAll: true}
	relay := NewRelay(store, pub, WithRetry(fastRetry(t, 3)))

	relay.drainAll(context.Background())

	if got := pub.count(); got != 3 {
		t.Fatalf("PublishRaw called %d times, want 3 (resilience retry not applied)", got)
	}
	row, _ := store.row("id-1")
	if row.delivered {
		t.Fatal("record marked delivered despite total publish failure")
	}
	if row.rec.Attempts != 1 {
		t.Fatalf("Attempts = %d after one failed drain, want 1 (requeue not applied)", row.rec.Attempts)
	}
}

func TestRelay_CrashBeforeMarkYieldsDuplicateThenDelivers(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	mem := NewMemStore(WithLeaseTTL(10 * time.Second))
	mem.now = clk.now
	store := &flakyMarkStore{MemStore: mem, failMarks: 1}
	_ = store.Enqueue(context.Background(), Record{ID: "id-1", Subject: "s"})

	pub := &fakePublisher{}
	relay := NewRelay(store, pub, WithRetry(fastRetry(t, 1)))

	// First drain: publish succeeds, mark fails (crash) → record stranded
	// (undelivered, leased).
	relay.drainAll(context.Background())
	if pub.count() != 1 {
		t.Fatalf("first drain published %d, want 1", pub.count())
	}
	if row, _ := mem.row("id-1"); row.delivered {
		t.Fatal("record delivered despite mark failure")
	}

	// Lease expires → re-claim → republish (duplicate) → mark now succeeds.
	clk.advance(11 * time.Second)
	relay.drainAll(context.Background())
	if pub.count() != 2 {
		t.Fatalf("after lease expiry published %d, want 2 (at-least-once redelivery broken)", pub.count())
	}
	if row, _ := mem.row("id-1"); !row.delivered {
		t.Fatal("record not delivered after successful re-mark")
	}
}

func TestRelay_ClaimErrorStopsDrainGracefully(t *testing.T) {
	store := failClaimStore{NewMemStore()}
	pub := &fakePublisher{}
	relay := NewRelay(store, pub, WithRetry(fastRetry(t, 1)))
	relay.drainAll(context.Background()) // must not panic
	if pub.count() != 0 {
		t.Fatalf("published %d on a claim error, want 0", pub.count())
	}
}

func TestRelay_RequeueErrorIsLoggedNotFatal(t *testing.T) {
	store := failRequeueStore{NewMemStore()}
	_ = store.Enqueue(context.Background(), Record{ID: "id-1", Subject: "s"})
	pub := &fakePublisher{failAll: true}
	relay := NewRelay(store, pub, WithRetry(fastRetry(t, 1)))
	relay.drainAll(context.Background()) // requeue fails internally; must not panic
	if pub.count() != 1 {
		t.Fatalf("published %d, want 1", pub.count())
	}
}

func TestRelay_RunDrainsOnKickAndStopsOnCancel(t *testing.T) {
	store := NewMemStore()
	pub := &fakePublisher{signal: make(chan struct{}, 4)}
	relay := NewRelay(store, pub, WithPollInterval(25*time.Millisecond), WithRetry(fastRetry(t, 1)))

	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- relay.Run(ctx) }()

	_ = store.Enqueue(context.Background(), Record{ID: "id-1", Subject: "s"})
	relay.Kick()

	select {
	case <-pub.signal:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("relay did not publish after Kick within 2s")
	}

	// The record should end up delivered.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if row, ok := store.row("id-1"); ok && row.delivered {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("record not marked delivered")
		}
		time.Sleep(2 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run returned %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func TestRelay_DefaultRetryConstructedWhenUnset(t *testing.T) {
	store := NewMemStore()
	_ = store.Enqueue(context.Background(), Record{ID: "id-1", Subject: "s"})
	pub := &fakePublisher{}
	relay := NewRelay(store, pub) // no WithRetry → default retry
	if relay.retry == nil {
		t.Fatal("default retry not constructed")
		return
	}
	relay.drainAll(context.Background())
	if pub.count() != 1 || len(store.pending()) != 0 {
		t.Fatalf("default-retry relay did not deliver: calls=%d pending=%d", pub.count(), len(store.pending()))
	}
}

func TestRelay_OptionGuardsIgnoreZeroValues(t *testing.T) {
	relay := NewRelay(NewMemStore(), &fakePublisher{},
		WithBatchSize(0), WithPollInterval(0), WithRetry(nil), WithLogger(nil))
	if relay.batch != DefaultBatchSize {
		t.Fatalf("batch = %d, want default %d", relay.batch, DefaultBatchSize)
	}
	if relay.poll != DefaultPollInterval {
		t.Fatalf("poll = %v, want default %v", relay.poll, DefaultPollInterval)
	}
	if relay.retry == nil || relay.logger == nil {
		t.Fatal("nil WithRetry/WithLogger left the field nil")
	}
}

func TestRelay_WithLoggerSetsLogger(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	relay := NewRelay(NewMemStore(), &fakePublisher{}, WithLogger(logger))
	if relay.logger != logger {
		t.Fatal("WithLogger did not set the provided logger")
	}
}

func TestRelay_KickCoalesces(t *testing.T) {
	relay := NewRelay(NewMemStore(), &fakePublisher{})
	relay.Kick()
	relay.Kick() // second must not block; coalesces into the pending wake
	if len(relay.kick) != 1 {
		t.Fatalf("kick channel depth = %d, want 1 (not coalesced)", len(relay.kick))
	}
}

func TestRelay_DeliverBatchStopsOnCancelledContext(t *testing.T) {
	store := NewMemStore()
	pub := &fakePublisher{}
	relay := NewRelay(store, pub, WithRetry(fastRetry(t, 1)))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	relay.deliverBatch(ctx, []Record{{ID: "id-1", Subject: "s"}})
	if pub.count() != 0 {
		t.Fatalf("deliverBatch published %d under a cancelled context, want 0", pub.count())
	}
}

func TestRelay_DrainAllReturnsOnCancelledContext(t *testing.T) {
	store := NewMemStore()
	_ = store.Enqueue(context.Background(), Record{ID: "id-1", Subject: "s"})
	pub := &fakePublisher{}
	relay := NewRelay(store, pub, WithRetry(fastRetry(t, 1)))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	relay.drainAll(ctx)
	if pub.count() != 0 {
		t.Fatalf("drainAll published %d under a cancelled context, want 0", pub.count())
	}
}
