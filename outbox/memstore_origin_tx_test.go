package outbox

// memstore_origin_tx_test.go — the in-memory reference must keep modelling
// ambient-transaction atomicity across origin-scoped views of one backing
// (design PR 1 acceptance): a view's enqueue inside ANOTHER view's WithTx joins
// that transaction (buffered, discarded on rollback, visible on commit) but
// keeps ITS OWN origin, in both directions.

import (
	"context"
	"errors"
	"testing"
	"time"
)

var errTxRollback = errors.New("forced rollback")

func memRec(id string) Record {
	return Record{ID: id, Subject: "e", Payload: []byte("p"), CreatedAt: time.Now()}
}

func claimIDs(t *testing.T, s *MemStore) []Record {
	t.Helper()
	got, err := s.Claim(context.Background(), 10)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	return got
}

func TestMemStoreViews_EnqueueJoinsAnotherViewsTransaction(t *testing.T) {
	ctx := context.Background()

	t.Run("rollback discards a view's enqueue made inside the parent's WithTx", func(t *testing.T) {
		base := NewMemStore()
		a := base.ForOrigin("a")
		err := base.WithTx(ctx, func(ctx context.Context) error {
			if err := a.Enqueue(ctx, memRec("tx-1")); err != nil {
				return err
			}
			if got := claimIDs(t, a); len(got) != 0 {
				t.Fatalf("an uncommitted enqueue was visible: %v", got)
			}
			return errTxRollback
		})
		if !errors.Is(err, errTxRollback) {
			t.Fatalf("WithTx = %v, want the rollback error", err)
		}
		if got := claimIDs(t, a); len(got) != 0 {
			t.Fatalf("rolled-back enqueue left %v: the view auto-committed outside the parent's transaction", got)
		}
	})

	t.Run("commit publishes it stamped with the VIEW's origin, not the parent's", func(t *testing.T) {
		base := NewMemStore()
		a, b := base.ForOrigin("a"), base.ForOrigin("b")
		if err := base.WithTx(ctx, func(ctx context.Context) error { return a.Enqueue(ctx, memRec("tx-2")) }); err != nil {
			t.Fatalf("WithTx: %v", err)
		}
		if got := claimIDs(t, b); len(got) != 0 {
			t.Fatalf("B claimed A's committed record %v: it was stamped with the parent's (empty) origin", got)
		}
		got := claimIDs(t, a)
		if len(got) != 1 || got[0].ID != "tx-2" || got[0].Origin != "a" {
			t.Fatalf("A Claim = %v, want tx-2 stamped origin a", got)
		}
	})

	t.Run("reverse: a view's WithTx wrapping the parent's enqueue", func(t *testing.T) {
		base := NewMemStore()
		a, b := base.ForOrigin("a"), base.ForOrigin("b")
		err := a.WithTx(ctx, func(ctx context.Context) error {
			if err := base.Enqueue(ctx, memRec("tx-3")); err != nil {
				return err
			}
			return errTxRollback
		})
		if !errors.Is(err, errTxRollback) || len(claimIDs(t, b)) != 0 {
			t.Fatalf("rollback via the view's WithTx did not discard the parent's enqueue (err=%v)", err)
		}
		if err := a.WithTx(ctx, func(ctx context.Context) error { return base.Enqueue(ctx, memRec("tx-4")) }); err != nil {
			t.Fatalf("WithTx: %v", err)
		}
		// The parent is unscoped: its record is a legacy row any scoped view may claim.
		got := claimIDs(t, b)
		if len(got) != 1 || got[0].ID != "tx-4" || got[0].Origin != "" {
			t.Fatalf("B Claim = %v, want the legacy record tx-4 with an empty Origin", got)
		}
	})
}
