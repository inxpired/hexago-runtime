package outbox

import (
	"context"
	"errors"
	"testing"
	"time"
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

// TestRelay_RequeueDelayDoublesAndCaps pins the #5440 backoff schedule:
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

// TestRelay_FailedRecordHiddenForItsBackoff is the #5440 regression: a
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
	relay.now = clk.now // the #5442 ordering hold runs on the same clock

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

// TestRelay_PoisonBatchDoesNotStarveNewerRecords is the #5440 failure
// scenario: a full batch of records that can never be published (a
// removed event type) was re-claimed first on every round — drainAll
// looped on the full batch — so the newer records behind it were never
// delivered. With the backoff the poison rows step aside, and a round
// that delivers nothing ends the drain instead of looping. The #5442
// ordering hold is disabled here to isolate the backoff; the bounded
// stall under the default hold is pinned in relay_order_5442_test.go.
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
