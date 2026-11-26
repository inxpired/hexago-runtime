// Package txmanager — regression test for #2568:
// sqlTxManager.WithTransaction committed under the cancellable caller context
// (via BeginTx(ctx)), causing a phantom-write on context cancellation at
// Commit — mirrors the pgx fix in b5d_regression_test.go (#2050).
package txmanager

import (
	"context"
	"testing"
)

// ---------------------------------------------------------------------------
// #2568 — SQL (database/sql) Commit must use a non-cancellable context.
//
// Phantom-write race: database/sql's Tx.Commit() checks the context that was
// passed to BeginTx at the top of Commit().  If that context is already
// cancelled when Commit() is called, sql.Tx.Commit() returns ctx.Err()
// WITHOUT sending the commit to the driver.  From the caller's perspective,
// fn returned nil and WithTransaction returned an error — the caller retries
// and gets a duplicate write (ErrAlreadyExists or a constraint violation).
//
// The fix passes context.Background() to BeginTx so the transaction's
// internal context is never cancelled by the caller's lifecycle, matching
// the protection the pgx path has had since #2050.
//
// NOTE: this is subtly different from the pgx phantom-write: for pgx,
// the driver may have applied the commit durably before the network ack is
// aborted; for database/sql, the Commit() check fires before the driver is
// even called — so the write is NOT durable, but the caller still retries.
// Either way, the caller observes failure-after-success, which is the
// phantom-write contract violation this fix closes.
// ---------------------------------------------------------------------------

// TestSQLTxManager_CommitUsesDetachedCtx_NoPhantomWriteError (#2568)
// cancels the caller ctx while fn is running and asserts that the commit
// still succeeds (no phantom-write error — mirrors
// TestPostgresTxManager_CommitUsesDetachedCtx_NoPhantomWriteError from #2050).
func TestSQLTxManager_CommitUsesDetachedCtx_NoPhantomWriteError(t *testing.T) {
	db, p := newProbeDB(t)
	m := NewSQLTxManager(db)

	ctx, cancel := context.WithCancel(context.Background())
	err := m.WithTransaction(ctx, func(_ context.Context) error {
		// Cancel the caller ctx before returning nil — this is the
		// phantom-write window: fn succeeded but the caller's ctx is
		// now cancelled.  With BeginTx(ctx), Commit() sees ctx.Done()
		// and returns ctx.Err() without calling the driver — phantom write.
		// With BeginTx(context.Background()), Commit() always proceeds.
		cancel()
		return nil
	})

	// Must be nil: BeginTx must use a non-cancellable context so that
	// Commit() is not sensitive to the caller's context cancellation.
	if err != nil {
		t.Fatalf("Commit must succeed even after caller ctx is cancelled; got %v (phantom-write bug #2568)", err)
	}
	_, committed, _ := p.snapshot()
	if committed != 1 {
		t.Fatalf("driver Commit must have been reached (committed=1); got committed=%d (detached-ctx bug #2568)", committed)
	}
}
