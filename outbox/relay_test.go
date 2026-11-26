package outbox

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/resilience"
)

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
// (MongoStore) hit by a blip part-way through a claim (#5443).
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
// #5443: a claim that failed part-way returns the records it had already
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
// #5439: MarkDelivered and Requeue carry the token the batch's Claim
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

// TestRelay_StampsMsgIDHeaderWithoutMutatingRecord pins the #4562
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
