package outbox

import (
	"context"
	"testing"
	"time"
)

// ctxStrictStore behaves like a real database driver on the drain side:
// MarkDelivered / Requeue / Release on a done context fail with its
// error instead of touching the row (database/sql's ExecContext does).
type ctxStrictStore struct{ *MemStore }

func (s ctxStrictStore) MarkDelivered(ctx context.Context, leaseToken string, ids []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.MemStore.MarkDelivered(ctx, leaseToken, ids)
}

func (s ctxStrictStore) Requeue(ctx context.Context, leaseToken string, ids []string, retryAfter time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.MemStore.Requeue(ctx, leaseToken, ids, retryAfter)
}

func (s ctxStrictStore) Release(ctx context.Context, leaseToken string, ids []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.MemStore.Release(ctx, leaseToken, ids)
}

// shutdownPublisher cancels the relay's context while publishing the
// subject `on` — a SIGTERM landing mid-batch — and then either accepts
// that publish (the broker got it just before) or fails it with the
// context's error.
type shutdownPublisher struct {
	on       string
	cancel   context.CancelFunc
	accept   bool
	accepted []string
}

func (p *shutdownPublisher) PublishRaw(ctx context.Context, subject string, _ []byte, _ map[string]string) error {
	if subject == p.on {
		p.cancel()
		if !p.accept {
			return ctx.Err()
		}
	}
	p.accepted = append(p.accepted, subject)
	return nil
}

// TestRelay_ShutdownMidBatchStillMarksWhatItPublished is the #5441
// failure scenario: MarkDelivered ran on the relay's own context, so a
// shutdown that cancelled it right after a publish made the mark fail —
// every rolling deploy re-published up to a batch of events, which core
// NATS and the in-process bus do not dedup. Now the bookkeeping runs
// detached, and the records the relay never reached are released for
// the next relay, untried.
func TestRelay_ShutdownMidBatchStillMarksWhatItPublished(t *testing.T) {
	store := ctxStrictStore{NewMemStore(WithLeaseTTL(time.Hour))}
	enqueueSubjects(t, store, "book.created", "book.updated")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pub := &shutdownPublisher{on: "book.created", cancel: cancel, accept: true}
	relay := NewRelay(store, pub, WithRetry(fastRetry(t, 1)))

	relay.drainAll(ctx)

	if row, _ := store.row("id-a"); !row.delivered {
		t.Fatal("book.created was published but not marked delivered: the shutdown-cancelled MarkDelivered failed, so the next relay re-publishes it")
	}
	got, err := store.Claim(context.Background(), 10)
	if err != nil || len(got) != 1 || got[0].ID != "id-b" {
		t.Fatalf("Claim = (%v, %v), want book.updated released at once (not stranded for the 1h lease)", got, err)
	}
	if got[0].Attempts != 0 {
		t.Fatalf("book.updated Attempts = %d, want 0: it was never tried", got[0].Attempts)
	}
}

// TestRelay_PublishCancelledByShutdownIsNotAnAttempt pins the other half:
// a publish that failed because the relay's context was cancelled says
// nothing about the record, so it is released untried — no attempt, no
// backoff, no hold — instead of being requeued as a failure.
func TestRelay_PublishCancelledByShutdownIsNotAnAttempt(t *testing.T) {
	store := ctxStrictStore{NewMemStore(WithLeaseTTL(time.Hour))}
	enqueueSubjects(t, store, "book.created", "book.updated")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pub := &shutdownPublisher{on: "book.created", cancel: cancel}
	relay := NewRelay(store, pub, WithRetry(fastRetry(t, 1)))

	relay.drainAll(ctx)

	if relay.holding() {
		t.Fatal("relay holds after a shutdown-cancelled publish; it was not a failure of the record")
	}
	got, err := store.Claim(context.Background(), 10)
	if err != nil || len(got) != 2 {
		t.Fatalf("Claim = (%v, %v), want both records released at once", got, err)
	}
	for _, r := range got {
		if r.Attempts != 0 {
			t.Fatalf("%s Attempts = %d, want 0: a cancelled publish is not an attempt", r.ID, r.Attempts)
		}
	}
}

// blockingMarkStore's MarkDelivered hangs until its context ends — a
// wedged database during shutdown.
type blockingMarkStore struct {
	*MemStore
	hadDeadline bool
}

func (s *blockingMarkStore) MarkDelivered(ctx context.Context, _ string, _ []string) error {
	_, s.hadDeadline = ctx.Deadline()
	<-ctx.Done()
	return ctx.Err()
}

// TestRelay_DetachedBookkeepingIsBounded pins the bound on the detached
// bookkeeping: a store that never answers cannot hold the relay (and so
// the service's shutdown) past the bookkeeping timeout.
func TestRelay_DetachedBookkeepingIsBounded(t *testing.T) {
	store := &blockingMarkStore{MemStore: NewMemStore()}
	enqueueSubjects(t, store, "book.created")
	relay := NewRelay(store, &fakePublisher{}, WithRetry(fastRetry(t, 1)))
	relay.bookkeeping = 50 * time.Millisecond

	done := make(chan struct{})
	go func() {
		relay.drainAll(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("drain still blocked on a wedged MarkDelivered after 5s; the bookkeeping is unbounded")
	}
	if !store.hadDeadline {
		t.Fatal("MarkDelivered ran without a deadline")
	}
	if def := NewRelay(NewMemStore(), &fakePublisher{}); def.bookkeeping != bookkeepingTimeout || bookkeepingTimeout <= 0 {
		t.Fatalf("default bookkeeping bound = %v, want the positive bookkeepingTimeout %v", def.bookkeeping, bookkeepingTimeout)
	}
}
