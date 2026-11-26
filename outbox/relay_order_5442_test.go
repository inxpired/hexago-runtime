package outbox

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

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

// TestRelay_TransientFailureKeepsEnqueueOrder is the #5442 failure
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
// #5442/#5440 trade-off: a record that has already failed more than the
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
// then the newer records flow. Before #5440/#5442 they stalled it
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
