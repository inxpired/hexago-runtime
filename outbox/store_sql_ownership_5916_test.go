package outbox_test

// #5916: the database/sql stores enqueue only on a transaction of their own
// *sql.DB. Before, Enqueue took the innermost database/sql tx on ctx
// whichever database owned it, so a store for database B wrote its row on
// A's tx and returned nil: B's relay never saw it, and rolling A back
// erased it.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/outbox"
	"github.com/inxpired/hexago-runtime/txmanager"
)

func TestSQLiteStore_EnqueueUnderForeignTxWritesNothing(t *testing.T) {
	fa, fb := newFakeSQLite(), newFakeSQLite()
	dbA, dbB := fa.openDB(t), fb.openDB(t)
	storeB := outbox.NewSQLiteStore(dbB)

	var enqueueErr error
	// A's tx commits, so only the refusal can keep the row out of A.
	if err := txmanager.NewSQLiteTxManager(dbA).WithTransaction(context.Background(), func(ctx context.Context) error {
		enqueueErr = storeB.Enqueue(ctx, outbox.Record{ID: "foreign-1", Subject: "e", CreatedAt: time.Now()})
		return nil
	}); err != nil {
		t.Fatalf("A transaction: %v", err)
	}
	if !errors.Is(enqueueErr, outbox.ErrForeignTx) {
		t.Errorf("Enqueue under A's tx = %v, want outbox.ErrForeignTx", enqueueErr)
	}
	for name, f := range map[string]*fakeSQLite{"A": fa, "B": fb} {
		f.mu.Lock()
		rows, inTx, onPool := len(f.rows), f.txExecs, f.poolExecs
		f.mu.Unlock()
		if rows != 0 || inTx != 0 || onPool != 0 {
			t.Errorf("database %s: rows=%d txExecs=%d poolExecs=%d, want nothing written", name, rows, inTx, onPool)
		}
	}
}

// B(A(enqueue on B)) joins B's tx: A's rollback does not erase the row.
func TestSQLiteStore_EnqueueJoinsOwnTxBelowForeignScope(t *testing.T) {
	fa, fb := newFakeSQLite(), newFakeSQLite()
	dbA, dbB := fa.openDB(t), fb.openDB(t)
	storeB := outbox.NewSQLiteStore(dbB)
	mA, mB := txmanager.NewSQLiteTxManager(dbA), txmanager.NewSQLiteTxManager(dbB)
	errAbort := errors.New("abort A")

	err := mB.WithTransaction(context.Background(), func(ctxB context.Context) error {
		aErr := mA.WithTransaction(ctxB, func(ctxA context.Context) error {
			if err := storeB.Enqueue(ctxA, outbox.Record{ID: "own-1", Subject: "e", CreatedAt: time.Now()}); err != nil {
				return err
			}
			return errAbort
		})
		if !errors.Is(aErr, errAbort) {
			return aErr
		}
		return nil // A's rollback is swallowed; B commits
	})
	if err != nil {
		t.Fatalf("B transaction: %v", err)
	}
	fb.mu.Lock()
	_, onB := fb.rows["own-1"]
	inTx, onPool := fb.txExecs, fb.poolExecs
	fb.mu.Unlock()
	if !onB || inTx != 1 || onPool != 0 {
		t.Errorf("database B: row=%v txExecs=%d poolExecs=%d, want the row, written on B's tx", onB, inTx, onPool)
	}
	fa.mu.Lock()
	defer fa.mu.Unlock()
	if len(fa.rows) != 0 || fa.txExecs != 0 {
		t.Errorf("database A: rows=%d txExecs=%d, want nothing", len(fa.rows), fa.txExecs)
	}
}
