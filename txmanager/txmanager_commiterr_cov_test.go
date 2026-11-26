package txmanager

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestSQLTxManager_WrapsCommitError covers the SQL WithTransaction
// commit-failure arm: when the underlying tx.Commit() fails, the manager
// must surface a wrapped "txmanager: commit:" error (not a silent
// success, not the bare driver error). Exercised through the package's
// own probe driver, extended additively with a commit-error mode.
func TestSQLTxManager_WrapsCommitError(t *testing.T) {
	db, p := newProbeDB(t)
	p.commitErr = errors.New("disk full at commit")
	m := NewSQLTxManager(db)

	err := m.WithTransaction(context.Background(), func(context.Context) error {
		return nil // handler succeeds; the COMMIT is what fails
	})
	if err == nil || !strings.Contains(err.Error(), "txmanager: commit:") {
		t.Fatalf("want wrapped commit error, got %v", err)
	}
	if !errors.Is(err, p.commitErr) {
		t.Fatalf("commit error must wrap (errors.Is) the driver error; got %v", err)
	}
	_, committed, rolledBack := p.snapshot()
	if committed != 1 {
		t.Errorf("Commit must have been attempted exactly once, got %d", committed)
	}
	// database/sql marks the Tx "done" once Commit() is attempted, so
	// the deferred guard's tx.Rollback() returns ErrTxDone *without*
	// reaching the driver — the driver-level rollback count stays 0.
	// The load-bearing contract on this path is the wrapped error
	// (asserted above), not a second driver round-trip.
	if rolledBack != 0 {
		t.Errorf("post-Commit rollback is a database/sql no-op; want driver rolledBack=0, got %d", rolledBack)
	}
}

// TestPostgresTxManager_WrapsCommitError covers the Postgres
// WithTransaction commit-failure arm via the existing fakePgxTx
// (which already carries a commitErr field) — same wrapped-error
// contract as the SQL path.
func TestPostgresTxManager_WrapsCommitError(t *testing.T) {
	tx := &fakePgxTx{commitErr: errors.New("pgx commit reset by peer")}
	m := NewPostgresTxManager((&fakePgxPool{tx: tx}).Begin)

	err := m.WithTransaction(context.Background(), func(context.Context) error {
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "txmanager: commit:") {
		t.Fatalf("want wrapped commit error, got %v", err)
	}
	if !errors.Is(err, tx.commitErr) {
		t.Fatalf("commit error must wrap the pgx error; got %v", err)
	}
	if !tx.committed || !tx.rolledBack {
		t.Errorf("commit attempted then deferred-rollback expected, got committed=%v rolledBack=%v",
			tx.committed, tx.rolledBack)
	}
}
