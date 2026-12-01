// Package txmanager — regression tests for batch-5 drain P2s (#2050, #2051, #2052).
// Each test is written failing-first against the un-fixed code and must pass
// after the corresponding fix is applied.
package txmanager

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"testing"
)

// ---------------------------------------------------------------------------
// #2050 — pgx Commit must use a non-cancellable context.
//
// Phantom-write race: tx.Commit(requestCtx) lets the caller's deadline kill
// the commit round-trip on the network layer even after the server has already
// applied the commit durably.  The caller then sees an error but the write is
// permanent — a phantom write.
//
// The fix passes context.Background() (or a short detached timeout) to
// tx.Commit so the caller's lifecycle cannot abort an in-flight commit.
// ---------------------------------------------------------------------------

// cancelSensitivePgxTx simulates a pgx driver that respects context
// cancellation during Commit: if the supplied ctx is already done it
// returns ctx.Err() without marking itself committed.  On a live ctx it
// marks committed and returns nil.
type cancelSensitivePgxTx struct {
	committed  bool
	rolledBack bool
}

func (t *cancelSensitivePgxTx) Commit(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err // simulate phantom-write: server applied, caller sees error
	}
	t.committed = true
	return nil
}
func (t *cancelSensitivePgxTx) Rollback(context.Context) error {
	t.rolledBack = true
	return nil
}

// TestPostgresTxManager_CommitUsesDetachedCtx_NoPhantomWriteError (#2050)
// cancels the caller ctx while fn is running and asserts that the commit
// still succeeds (no phantom-write error).
func TestPostgresTxManager_CommitUsesDetachedCtx_NoPhantomWriteError(t *testing.T) {
	tx := &cancelSensitivePgxTx{}
	m := NewPostgresTxManager(func(context.Context) (PgxTx, error) {
		return tx, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	err := m.WithTransaction(ctx, func(_ context.Context) error {
		// Cancel the caller ctx before returning nil — this is the
		// phantom-write window: fn succeeded but the caller's ctx is
		// now cancelled.
		cancel()
		return nil
	})

	// Must be nil: the commit's ctx must not have been the cancelled one.
	if err != nil {
		t.Fatalf("Commit must succeed even after caller ctx is cancelled; got %v (phantom-write bug #2050)", err)
	}
	if !tx.committed {
		t.Fatalf("tx.Commit must have been called with a live context (not the cancelled caller ctx)")
	}
}

// ---------------------------------------------------------------------------
// #2051 — pgx fn-error path must roll back exactly once.
//
// The current code explicitly calls tx.Rollback in the fn-error arm AND lets
// the deferred guard call it again (committed==false → defer Rollback).  That
// is two Rollback round-trips.  Depending on the driver, the second call may
// surface a "transaction already closed" error or at minimum wastes a network
// round-trip.
// ---------------------------------------------------------------------------

// countingRollbackPgxTx tallies every Rollback call so the test can assert
// exactly one.
type countingRollbackPgxTx struct {
	rollbacks atomic.Int32
	committed bool
}

func (t *countingRollbackPgxTx) Commit(context.Context) error {
	t.committed = true
	return nil
}
func (t *countingRollbackPgxTx) Rollback(context.Context) error {
	t.rollbacks.Add(1)
	return nil
}

// TestPostgresTxManager_FnErrorRollsBackExactlyOnce (#2051) asserts that a
// non-nil return from fn triggers exactly one Rollback call.
func TestPostgresTxManager_FnErrorRollsBackExactlyOnce(t *testing.T) {
	tx := &countingRollbackPgxTx{}
	m := NewPostgresTxManager(func(context.Context) (PgxTx, error) {
		return tx, nil
	})

	want := errors.New("fn failed mid-write")
	got := m.WithTransaction(context.Background(), func(context.Context) error {
		return want
	})
	if !errors.Is(got, want) {
		t.Fatalf("fn error must propagate unchanged; got %v", got)
	}

	if n := tx.rollbacks.Load(); n != 1 {
		t.Fatalf("fn-error path must roll back exactly once; got %d Rollback calls (double-rollback bug #2051)", n)
	}
}

// ---------------------------------------------------------------------------
// #2052 — PgxTxFromContext and SQLTx must return ok=false for a typed nil.
//
// context.Value(key).(T) returns (zero-value, true) when the stored value is
// a typed nil (e.g. (*concreteTx)(nil) converted to PgxTx).  Generated
// adapters do:
//
//	if tx, ok := PgxTxFromContext(ctx); ok { tx.Exec(...) }
//
// A nil tx with ok=true causes an immediate nil-dereference.  Both accessors
// must guard with an explicit nil check.
// ---------------------------------------------------------------------------

// nilablePgxImpl is a concrete type implementing PgxTx so that a typed nil
// of this type can be stored as PgxTx in context.
type nilablePgxImpl struct{}

func (*nilablePgxImpl) Commit(context.Context) error   { return nil }
func (*nilablePgxImpl) Rollback(context.Context) error { return nil }

// TestPgxTxFromContext_TypedNilYieldsFalse (#2052) stores a scope holding a
// typed-nil *nilablePgxImpl as its PgxTx and verifies that PgxTxFromContext
// returns ok=false.
func TestPgxTxFromContext_TypedNilYieldsFalse(t *testing.T) {
	// Store a typed nil as PgxTx — this is the value a buggy wire site
	// might place in context, or what arises from a zero-valued pool field.
	var typedNil *nilablePgxImpl // typed nil — NOT a nil interface
	ctx := context.WithValue(context.Background(), pgxTxKey, &pgxScope{tx: PgxTx(typedNil)})

	tx, ok := PgxTxFromContext(ctx)
	if ok {
		t.Fatalf("PgxTxFromContext must return ok=false for a typed nil; got ok=true tx=%v (nil-deref bug #2052)", tx)
	}
}

// TestSQLTx_TypedNilYieldsFalse (#2052) stores a typed-nil *sql.Tx in context
// and verifies that SQLTx returns ok=false.
func TestSQLTx_TypedNilYieldsFalse(t *testing.T) {
	// (*sql.Tx)(nil) is a typed nil: when stored as any and then retrieved
	// with a .(*sql.Tx) assertion, Go returns (nil, true) in the unguarded
	// form — that is the bug.
	var nilTx *sql.Tx
	ctx := context.WithValue(context.Background(), sqlTxKey, nilTx)

	tx, ok := SQLTx(ctx)
	if ok {
		t.Fatalf("SQLTx must return ok=false for a typed nil *sql.Tx; got ok=true tx=%v (nil-deref bug #2052)", tx)
	}
}
