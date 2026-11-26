package txmanager

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

func newNamedProbeDB(t *testing.T, suffix string) (*sql.DB, *txProbe) {
	t.Helper()
	p := &txProbe{}
	name := "txmanager_probe_5457_" + suffix + "_" + t.Name()
	sql.Register(name, probeDriver{p: p})
	db, err := sql.Open(name, "probe")
	if err != nil {
		t.Fatalf("open probe db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, p
}

// #5457: a manager over a DIFFERENT *sql.DB must begin its own tx, not
// join the outer manager's tx.
func TestSQLTxManager_SecondDBStartsOwnTx(t *testing.T) {
	dbA, pa := newNamedProbeDB(t, "a")
	dbB, pb := newNamedProbeDB(t, "b")
	mA, mB := NewSQLTxManager(dbA), NewSQLTxManager(dbB)

	err := mA.WithTransaction(context.Background(), func(ctxA context.Context) error {
		txA, _ := SQLTx(ctxA)
		return mB.WithTransaction(ctxA, func(ctxB context.Context) error {
			txB, ok := SQLTx(ctxB)
			if !ok || txB == txA {
				t.Fatalf("manager B joined A's tx (txA=%p txB=%p ok=%v)", txA, txB, ok)
			}
			// Same-DB nesting under B still participates.
			return mB.WithTransaction(ctxB, func(ctxB2 context.Context) error {
				if got, _ := SQLTx(ctxB2); got != txB {
					t.Fatalf("nested B did not participate in B's tx")
				}
				// A re-entered from inside B participates in A's tx and
				// SQLTx resolves to A's tx.
				return mA.WithTransaction(ctxB2, func(ctxA2 context.Context) error {
					if got, _ := SQLTx(ctxA2); got != txA {
						t.Fatalf("A re-entered under B did not resolve to A's tx")
					}
					return nil
				})
			})
		})
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for name, p := range map[string]*txProbe{"A": pa, "B": pb} {
		begun, committed, rolledBack := p.snapshot()
		if begun != 1 || committed != 1 || rolledBack != 0 {
			t.Errorf("DB %s: begun=%d committed=%d rolledBack=%d, want 1/1/0", name, begun, committed, rolledBack)
		}
	}
}

// #5457: each DB's tx is finalised by its own manager, so B's failure
// rolls back B only.
func TestSQLTxManager_SecondDBErrorRollsBackOwnTx(t *testing.T) {
	dbA, pa := newNamedProbeDB(t, "a")
	dbB, pb := newNamedProbeDB(t, "b")
	mA, mB := NewSQLTxManager(dbA), NewSQLTxManager(dbB)
	_ = mA.WithTransaction(context.Background(), func(ctxA context.Context) error {
		_ = mB.WithTransaction(ctxA, func(context.Context) error { return errors.New("boom") })
		return nil
	})
	_, ca, ra := pa.snapshot()
	_, cb, rb := pb.snapshot()
	if ca != 1 || ra != 0 || cb != 0 || rb != 1 {
		t.Errorf("A commit/rollback=%d/%d (want 1/0), B=%d/%d (want 0/1)", ca, ra, cb, rb)
	}
}
