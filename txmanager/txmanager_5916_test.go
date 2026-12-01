package txmanager

import (
	"context"
	"testing"
)

// #5916: SQLTxFor returns the tx of the database asked for, even below
// another database's scope, and nothing for a database with no tx on ctx.
func TestSQLTxFor_ResolvesByOwningDB(t *testing.T) {
	dbA, _ := newNamedProbeDB(t, "a")
	dbB, _ := newNamedProbeDB(t, "b")
	dbC, _ := newNamedProbeDB(t, "c")
	mA, mB := NewSQLTxManager(dbA), NewSQLTxManager(dbB)

	if tx, ok := SQLTxFor(context.Background(), dbA); ok || tx != nil {
		t.Errorf("SQLTxFor on a bare ctx = (%p, %v), want (nil, false)", tx, ok)
	}

	err := mA.WithTransaction(context.Background(), func(ctxA context.Context) error {
		txA, _ := SQLTx(ctxA)
		return mB.WithTransaction(ctxA, func(ctxB context.Context) error {
			txB, _ := SQLTx(ctxB)
			if got, ok := SQLTxFor(ctxB, dbA); !ok || got != txA {
				t.Errorf("SQLTxFor(A) under B's scope = (%p, %v), want A's tx %p", got, ok, txA)
			}
			if got, ok := SQLTxFor(ctxB, dbB); !ok || got != txB {
				t.Errorf("SQLTxFor(B) = (%p, %v), want B's tx %p", got, ok, txB)
			}
			if got, ok := SQLTxFor(ctxB, dbC); ok || got != nil {
				t.Errorf("SQLTxFor of a database with no tx = (%p, %v), want (nil, false)", got, ok)
			}
			if got, ok := SQLTxFor(ctxB, nil); ok || got != nil {
				t.Errorf("SQLTxFor(nil db) = (%p, %v), want (nil, false)", got, ok)
			}
			return nil
		})
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}
