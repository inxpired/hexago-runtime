package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/eventbus"
	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// --- shared test doubles ---------------------------------------------------

// testEvent is a minimal [eventbus.DomainEvent]. Name is excluded from the
// JSON so the wire payload is exactly {"value":...,"when":...} — letting a
// test assert byte-for-byte compatibility with the eventbus wire format.
type testEvent struct {
	Name  string    `json:"-"`
	Value string    `json:"value"`
	When  time.Time `json:"when"`
}

func (e testEvent) EventName() string     { return e.Name }
func (e testEvent) OccurredAt() time.Time { return e.When }

// badEvent has a channel field, which json.Marshal cannot encode — used to
// exercise the marshal-failure path.
type badEvent struct {
	Ch chan int
}

func (badEvent) EventName() string     { return "bad.event" }
func (badEvent) OccurredAt() time.Time { return time.Unix(0, 0) }

// capturedPublish records one PublishRaw call.
type capturedPublish struct {
	subject string
	payload []byte
	headers map[string]string
}

// fakePublisher is a [RawPublisher] that records calls and can be told to
// fail. Safe for concurrent use.
type fakePublisher struct {
	mu        sync.Mutex
	calls     []capturedPublish
	failFirst int  // fail the first N calls, then succeed
	failAll   bool // fail every call
	// failSubjects fails every call to these subjects (a poison record
	// whose subject the transport rejects); other subjects succeed.
	failSubjects map[string]bool
	signal       chan struct{}
}

func (p *fakePublisher) PublishRaw(_ context.Context, subject string, payload []byte, headers map[string]string) error {
	p.mu.Lock()
	p.calls = append(p.calls, capturedPublish{
		subject: subject,
		payload: append([]byte(nil), payload...),
		headers: headers,
	})
	n := len(p.calls)
	p.mu.Unlock()
	if p.signal != nil {
		select {
		case p.signal <- struct{}{}:
		default:
		}
	}
	if p.failAll {
		return errors.New("transport down")
	}
	if p.failSubjects[subject] {
		return errors.New("transport rejects " + subject)
	}
	if n <= p.failFirst {
		return errors.New("transient transport error")
	}
	return nil
}

func (p *fakePublisher) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

func (p *fakePublisher) subjects() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, len(p.calls))
	for i, c := range p.calls {
		out[i] = c.subject
	}
	return out
}

// fakeBus is an [eventbus.Bus] that records Subscribe/Publish calls.
type fakeBus struct {
	subscribes []string
	published  []string
}

func (b *fakeBus) Subscribe(name string, _ eventbus.Handler) {
	b.subscribes = append(b.subscribes, name)
}

func (b *fakeBus) Publish(_ context.Context, e eventbus.DomainEvent) error {
	b.published = append(b.published, e.EventName())
	return nil
}

// failEnqueueStore wraps a MemStore but fails Enqueue.
type failEnqueueStore struct{ *MemStore }

func (failEnqueueStore) Enqueue(context.Context, Record) error {
	return errors.New("store enqueue failed")
}

// fakeClock is a mutable clock for deterministic lease-expiry tests.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// pending returns the undelivered rows in a MemStore (white-box read).
func (s *MemStore) pending() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Record
	for _, row := range s.rows {
		if !row.delivered {
			out = append(out, row.rec)
		}
	}
	return out
}

// row returns a SNAPSHOT of the stored row, by value, taken under the
// store lock. Returning the live *memRow here handed the caller a
// shared pointer whose fields the relay goroutine keeps mutating under
// s.mu (MarkDelivered's delivered=true, Requeue's Attempts bump) while
// the test read them unsynchronized — a genuine data race caught by
// -race in TestRelay_RunDrainsOnKickAndStopsOnCancel (#4599). Value
// semantics at every read boundary (Claim already appends row.rec by
// value) fix the class, not the test.
func (s *MemStore) row(id string) (memRow, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.byID[id]
	if !ok {
		return memRow{}, false
	}
	return *r, true
}

// --- MemStore behavior -----------------------------------------------------

func TestMemStore_ClaimReturnsAscendingIDOrderBounded(t *testing.T) {
	s := NewMemStore()
	// Enqueue out of ID order to prove Claim sorts.
	for _, id := range []string{"id-03", "id-01", "id-05", "id-02", "id-04"} {
		if err := s.Enqueue(context.Background(), Record{ID: id, Subject: "s-" + id}); err != nil {
			t.Fatalf("enqueue %s: %v", id, err)
		}
	}
	got, err := s.Claim(context.Background(), 3)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	want := []string{"id-01", "id-02", "id-03"}
	if len(got) != len(want) {
		t.Fatalf("claimed %d records, want %d", len(got), len(want))
	}
	for i, rec := range got {
		if rec.ID != want[i] {
			t.Fatalf("claim[%d].ID = %q, want %q (order/bound broken)", i, rec.ID, want[i])
		}
	}
}

func TestMemStore_ClaimNonPositiveReturnsNil(t *testing.T) {
	s := NewMemStore()
	_ = s.Enqueue(context.Background(), Record{ID: "id-1"})
	got, err := s.Claim(context.Background(), 0)
	if err != nil || got != nil {
		t.Fatalf("Claim(0) = (%v, %v), want (nil, nil)", got, err)
	}
}

func TestMemStore_ClaimLeasesAndReClaimsOnExpiry(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	s := NewMemStore(WithLeaseTTL(10 * time.Second))
	s.now = clk.now
	_ = s.Enqueue(context.Background(), Record{ID: "id-1"})

	first, _ := s.Claim(context.Background(), 10)
	if len(first) != 1 {
		t.Fatalf("first claim got %d, want 1", len(first))
	}
	// Within the lease window the record is hidden from a second claimer.
	second, _ := s.Claim(context.Background(), 10)
	if len(second) != 0 {
		t.Fatalf("second claim within lease got %d, want 0 (lease not honored)", len(second))
	}
	// After the lease expires it is re-served (crashed-relay recovery).
	clk.advance(11 * time.Second)
	third, _ := s.Claim(context.Background(), 10)
	if len(third) != 1 {
		t.Fatalf("claim after lease expiry got %d, want 1 (re-claim broken)", len(third))
	}
}

func TestMemStore_MarkDeliveredHidesRowAndIsIdempotent(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	s := NewMemStore(WithLeaseTTL(10 * time.Second))
	s.now = clk.now
	_ = s.Enqueue(context.Background(), Record{ID: "id-1"})
	claimed, _ := s.Claim(context.Background(), 10)
	if len(claimed) != 1 || claimed[0].LeaseToken == "" {
		t.Fatalf("claim = %v, want id-1 with a lease token", claimed)
	}
	tok := claimed[0].LeaseToken
	if err := s.MarkDelivered(context.Background(), tok, []string{"id-1", "unknown"}); err != nil {
		t.Fatalf("mark: %v", err)
	}
	clk.advance(11 * time.Second) // past the old lease: delivered stays hidden
	if got, _ := s.Claim(context.Background(), 10); len(got) != 0 {
		t.Fatalf("delivered row still claimable: %d", len(got))
	}
	// A second mark (idempotent) and an unknown id must not error.
	if err := s.MarkDelivered(context.Background(), tok, []string{"id-1"}); err != nil {
		t.Fatalf("second mark: %v", err)
	}
}

func TestMemStore_RequeueBumpsAttemptsClearsLeaseAndSkipsDelivered(t *testing.T) {
	s := NewMemStore(WithLeaseTTL(time.Hour))
	_ = s.Enqueue(context.Background(), Record{ID: "id-1"})
	_ = s.Enqueue(context.Background(), Record{ID: "id-2"})
	claimed, _ := s.Claim(context.Background(), 10) // both leased for an hour
	tok := claimed[0].LeaseToken

	if err := s.Requeue(context.Background(), tok, []string{"id-1", "unknown"}, 0); err != nil {
		t.Fatalf("requeue: %v", err)
	}
	// id-1 is claimable again despite the long lease; id-2 stays leased.
	got, _ := s.Claim(context.Background(), 10)
	if len(got) != 1 || got[0].ID != "id-1" {
		t.Fatalf("after requeue claim = %v, want [id-1]", got)
	}
	if got[0].Attempts != 1 {
		t.Fatalf("requeued Attempts = %d, want 1", got[0].Attempts)
	}
	// id-2 was not requeued: it stays leased (unclaimed) with Attempts 0.
	if r2, ok := s.row("id-2"); !ok || r2.rec.Attempts != 0 {
		t.Fatalf("id-2 Attempts = %d, want 0 (only id-1 was requeued)", r2.rec.Attempts)
	}
	// Requeue on a delivered row is a no-op.
	tok = got[0].LeaseToken
	_ = s.MarkDelivered(context.Background(), tok, []string{"id-1"})
	if err := s.Requeue(context.Background(), tok, []string{"id-1"}, 0); err != nil {
		t.Fatalf("requeue delivered: %v", err)
	}
	if r, _ := s.row("id-1"); r.rec.Attempts != 1 {
		t.Fatalf("delivered row Attempts bumped to %d, want 1", r.rec.Attempts)
	}
}

func TestMemStore_ParkAfterStopsServingPoisonRecord(t *testing.T) {
	s := NewMemStore(WithParkAfter(2), WithLeaseTTL(time.Nanosecond))
	_ = s.Enqueue(context.Background(), Record{ID: "id-1"})
	// Two failed attempts → Attempts reaches 2 → parked.
	for range 2 {
		got, _ := s.Claim(context.Background(), 10)
		if len(got) != 1 {
			t.Fatalf("expected the record claimable before parking, got %d", len(got))
		}
		_ = s.Requeue(context.Background(), got[0].LeaseToken, []string{"id-1"}, 0)
		time.Sleep(time.Millisecond) // let the nanosecond lease expire
	}
	got, _ := s.Claim(context.Background(), 10)
	if len(got) != 0 {
		t.Fatalf("parked poison record still claimable: %d (never-hot-loop broken)", len(got))
	}
	// It stays durable for inspection — not silently dropped.
	if _, ok := s.row("id-1"); !ok {
		t.Fatalf("parked record was dropped from the store")
	}
}

// TestMemStore_CommitRechecksConflicts_5930: an ID free when it was
// buffered can be taken before the scope commits; the commit then stores
// nothing of the buffer.
func TestMemStore_CommitRechecksConflicts_5930(t *testing.T) {
	ctx := context.Background()
	s := NewMemStore()
	err := s.WithTx(ctx, func(txCtx context.Context) error {
		for _, id := range []string{"id-1", "id-2"} {
			if err := s.Enqueue(txCtx, Record{ID: id, Subject: "buffered"}); err != nil {
				return err
			}
		}
		// Another writer, outside the scope, takes id-2.
		return s.Enqueue(ctx, Record{ID: "id-2", Subject: "winner"})
	})
	if !errors.Is(err, ErrRecordConflict) || !strings.Contains(err.Error(), "id-2") {
		t.Fatalf("WithTx = %v, want ErrRecordConflict naming id-2", err)
	}
	got, _ := s.Claim(ctx, 10)
	if len(got) != 1 || got[0].ID != "id-2" || got[0].Subject != "winner" {
		t.Fatalf("Claim = %v, want only the outside writer's id-2: the commit must apply all or nothing", got)
	}
}

// TestMemStore_KeepsItsOwnCopy_5930: a caller that reuses its buffers, or a
// claimer that edits what it was handed, cannot change a stored record.
func TestMemStore_KeepsItsOwnCopy_5930(t *testing.T) {
	ctx := context.Background()
	s := NewMemStore()
	payload, headers := []byte("v1"), map[string]string{"k": "v1"}
	if err := s.Enqueue(ctx, Record{ID: "id-1", Subject: "s", Payload: payload, Headers: headers}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	payload[1], headers["k"] = '2', "v2"
	got, _ := s.Claim(ctx, 1)
	if len(got) != 1 || string(got[0].Payload) != "v1" || got[0].Headers["k"] != "v1" {
		t.Fatalf("Claim = %v, want the record as enqueued", got)
	}
	got[0].Payload[1], got[0].Headers["k"] = '3', "v3"
	same := Record{ID: "id-1", Subject: "s", Payload: []byte("v1"), Headers: map[string]string{"k": "v1"}}
	if err := s.Enqueue(ctx, same); err != nil {
		t.Fatalf("identical re-Enqueue after the claimer edited its copy: %v", err)
	}
}

// TestMemStore_IdenticalRetryLeavesAParkedRecordParked_5930: a retry no
// longer resets Attempts; Unpark does.
func TestMemStore_IdenticalRetryLeavesAParkedRecordParked_5930(t *testing.T) {
	ctx := context.Background()
	s := NewMemStore(WithParkAfter(1))
	if err := s.Enqueue(ctx, Record{ID: "id-1", Subject: "s", Attempts: 1}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if err := s.Enqueue(ctx, Record{ID: "id-1", Subject: "s"}); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if got, _ := s.Claim(ctx, 10); len(got) != 0 {
		t.Fatalf("Claim = %v, want nothing: the retry reset the parked record", got)
	}
}

func TestMemStore_WithLeaseTTLNonPositiveIgnored(t *testing.T) {
	s := NewMemStore(WithLeaseTTL(-1))
	if s.leaseTTL != DefaultLeaseTTL {
		t.Fatalf("leaseTTL = %v, want default %v", s.leaseTTL, DefaultLeaseTTL)
	}
}

// --- EnqueueBus ------------------------------------------------------------

func TestEnqueueBus_PublishEnqueuesByteCompatiblePayload(t *testing.T) {
	store := NewMemStore()
	bus := NewEnqueueBus(&fakeBus{}, store)

	evt := testEvent{Name: "test.event", Value: "hello", When: time.Unix(1_700_000_000, 0).UTC()}
	if err := bus.Publish(context.Background(), evt); err != nil {
		t.Fatalf("publish: %v", err)
	}

	got, _ := store.Claim(context.Background(), 10)
	if len(got) != 1 {
		t.Fatalf("enqueued %d records, want 1", len(got))
	}
	rec := got[0]
	if rec.Subject != "test.event" {
		t.Fatalf("Subject = %q, want %q", rec.Subject, "test.event")
	}
	// Byte-compat: the stored payload is exactly json.Marshal(event) — the
	// same bytes the live bus would put on the wire.
	wantBytes, _ := json.Marshal(evt)
	if string(rec.Payload) != string(wantBytes) {
		t.Fatalf("payload = %s, want %s", rec.Payload, wantBytes)
	}
	if rec.ID == "" || rec.CreatedAt.IsZero() {
		t.Fatalf("record missing ID/CreatedAt: %+v", rec)
	}
	// And it round-trips back through the eventbus Registry to an equal event.
	reg := eventbus.NewLocalRegistry()
	reg.Register("test.event", func() eventbus.DomainEvent { return testEvent{Name: "test.event"} })
	decoded, err := reg.Decode(rec.Subject, rec.Payload)
	if err != nil {
		t.Fatalf("registry decode of stored payload: %v", err)
	}
	dv, ok := decoded.(testEvent)
	if !ok || dv.Value != "hello" || !dv.When.Equal(evt.When) {
		t.Fatalf("decoded event = %+v, want Value=hello When=%v", decoded, evt.When)
	}
}

// The tenant is captured; the request deadline deliberately is not
// (#5117 — it would expire before an asynchronous drain and Term the event).
func TestEnqueueBus_PublishCapturesTenantNotDeadline(t *testing.T) {
	store := NewMemStore()
	bus := NewEnqueueBus(&fakeBus{}, store)

	deadline := time.Now().Add(30 * time.Second)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	ctx = intersvcauth.WithTenantContext(ctx, "tenant-42")

	if err := bus.Publish(ctx, testEvent{Name: "e", When: time.Unix(1, 0)}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	rec := store.pending()[0]
	if rec.Headers[eventbus.TenantIDHeader] != "tenant-42" {
		t.Fatalf("tenant header = %q, want tenant-42", rec.Headers[eventbus.TenantIDHeader])
	}
	if _, ok := rec.Headers[eventbus.DeadlineHeader]; ok {
		t.Fatalf("the request deadline was captured (#5117): %v", rec.Headers)
	}
}

func TestEnqueueBus_PublishNoContextExtrasStoresNilHeaders(t *testing.T) {
	store := NewMemStore()
	bus := NewEnqueueBus(&fakeBus{}, store)
	if err := bus.Publish(context.Background(), testEvent{Name: "e", When: time.Unix(1, 0)}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if h := store.pending()[0].Headers; h != nil {
		t.Fatalf("expected nil headers with no propagation context, got %v", h)
	}
}

func TestEnqueueBus_SubscribeForwardsToRealBus(t *testing.T) {
	fb := &fakeBus{}
	bus := NewEnqueueBus(fb, NewMemStore())
	bus.Subscribe("some.event", func(context.Context, eventbus.DomainEvent) error { return nil })
	if len(fb.subscribes) != 1 || fb.subscribes[0] != "some.event" {
		t.Fatalf("Subscribe not forwarded: %v", fb.subscribes)
	}
	// EnqueueBus must never publish to the real bus (that is the outbox's job).
	if len(fb.published) != 0 {
		t.Fatalf("EnqueueBus published to the real bus: %v", fb.published)
	}
}

// TestEnqueueBus_SubscribeBroadcastForwardsCapability pins the
// `awaits.mode: sync` wiring guarantee (#4563): a broadcast (fan-out)
// subscription request must survive the EnqueueBus wrapper — reaching the
// wrapped transport's own SubscribeBroadcast when it offers the
// capability, and degrading to a plain forwarded Subscribe when it does
// not (LocalBus, whose in-process dispatch is already fan-out).
func TestEnqueueBus_SubscribeBroadcastForwardsCapability(t *testing.T) {
	// Capability-bearing transport: SubscribeBroadcast is preferred.
	bb := &broadcastFakeBus{}
	bus := NewEnqueueBus(bb, NewMemStore())
	bus.SubscribeBroadcast("peer.settled", func(context.Context, eventbus.DomainEvent) error { return nil })
	if len(bb.broadcasts) != 1 || bb.broadcasts[0] != "peer.settled" {
		t.Fatalf("SubscribeBroadcast not forwarded to the capability: broadcasts=%v subscribes=%v", bb.broadcasts, bb.subscribes)
	}
	if len(bb.subscribes) != 0 {
		t.Fatalf("capability transport must not receive a plain Subscribe: %v", bb.subscribes)
	}

	// Capability-less transport: falls back to a plain forwarded Subscribe.
	fb := &fakeBus{}
	bus2 := NewEnqueueBus(fb, NewMemStore())
	bus2.SubscribeBroadcast("peer.settled", func(context.Context, eventbus.DomainEvent) error { return nil })
	if len(fb.subscribes) != 1 || fb.subscribes[0] != "peer.settled" {
		t.Fatalf("SubscribeBroadcast fallback did not forward a plain Subscribe: %v", fb.subscribes)
	}
}

// broadcastFakeBus is a fakeBus that additionally offers the
// eventbus.BroadcastSubscriber capability, recording broadcast requests
// separately from plain subscribes.
type broadcastFakeBus struct {
	fakeBus
	broadcasts []string
}

func (b *broadcastFakeBus) SubscribeBroadcast(name string, _ eventbus.Handler) {
	b.broadcasts = append(b.broadcasts, name)
}

func TestEnqueueBus_PublishMarshalErrorSurfaces(t *testing.T) {
	store := NewMemStore()
	bus := NewEnqueueBus(&fakeBus{}, store)
	err := bus.Publish(context.Background(), badEvent{Ch: make(chan int)})
	if err == nil {
		t.Fatal("expected marshal error, got nil")
	}
	if len(store.pending()) != 0 {
		t.Fatalf("a record was enqueued despite marshal failure: %v", store.pending())
	}
}

func TestEnqueueBus_PublishStoreErrorSurfaces(t *testing.T) {
	bus := NewEnqueueBus(&fakeBus{}, failEnqueueStore{NewMemStore()})
	err := bus.Publish(context.Background(), testEvent{Name: "e", When: time.Unix(1, 0)})
	if err == nil {
		t.Fatal("expected store enqueue error, got nil")
	}
}

// TestEnqueueBus_EnqueueInTxVisibility is the core reliable-delivery
// contract: an enqueue on a business transaction is visible only if that
// transaction commits (§4.6 "business tx rolls back → no event exists").
func TestEnqueueBus_EnqueueInTxVisibility(t *testing.T) {
	t.Run("rollback leaves zero rows", func(t *testing.T) {
		store := NewMemStore()
		bus := NewEnqueueBus(&fakeBus{}, store)
		bizErr := errors.New("business write failed")
		err := store.WithTx(context.Background(), func(ctx context.Context) error {
			if pErr := bus.Publish(ctx, testEvent{Name: "e", When: time.Unix(1, 0)}); pErr != nil {
				t.Fatalf("publish in tx: %v", pErr)
			}
			return bizErr // roll back
		})
		if !errors.Is(err, bizErr) {
			t.Fatalf("WithTx err = %v, want %v", err, bizErr)
		}
		if got, _ := store.Claim(context.Background(), 10); len(got) != 0 {
			t.Fatalf("rolled-back tx left %d outbox rows, want 0", len(got))
		}
	})

	t.Run("commit leaves exactly one row", func(t *testing.T) {
		store := NewMemStore()
		bus := NewEnqueueBus(&fakeBus{}, store)
		err := store.WithTx(context.Background(), func(ctx context.Context) error {
			return bus.Publish(ctx, testEvent{Name: "e", When: time.Unix(1, 0)})
		})
		if err != nil {
			t.Fatalf("WithTx: %v", err)
		}
		if got, _ := store.Claim(context.Background(), 10); len(got) != 1 {
			t.Fatalf("committed tx left %d outbox rows, want 1", len(got))
		}
	})
}
