package txmanager

import (
	"context"
	"errors"
	"testing"
)

// ownedPgxTx is a fake pgx transaction that counts its own terminal calls.
type ownedPgxTx struct{ commits, rollbacks int }

func (t *ownedPgxTx) Commit(context.Context) error   { t.commits++; return nil }
func (t *ownedPgxTx) Rollback(context.Context) error { t.rollbacks++; return nil }

// ownedPool is a fake pool: it remembers every transaction begun on it.
type ownedPool struct{ txs []*ownedPgxTx }

func (p *ownedPool) begin(context.Context) (PgxTx, error) {
	tx := &ownedPgxTx{}
	p.txs = append(p.txs, tx)
	return tx, nil
}

// onlyTx returns the single transaction begun on the pool.
func (p *ownedPool) onlyTx(t *testing.T) *ownedPgxTx {
	t.Helper()
	if len(p.txs) != 1 {
		t.Fatalf("begins = %d, want exactly 1", len(p.txs))
	}
	return p.txs[0]
}

// wantAmbient fails unless PgxTxFromContext(ctx) is exactly want.
func wantAmbient(t *testing.T, ctx context.Context, where string, want PgxTx) {
	t.Helper()
	got, ok := PgxTxFromContext(ctx)
	if !ok || got != want {
		t.Errorf("%s: PgxTxFromContext = (%p, %v), want %p", where, got, ok, want)
	}
}

// TestPostgresTxManager_ForeignManagerBeginsOwnTx_5917: a manager nested
// under another manager's transaction begins its own, and the outer tx is
// the ambient one again once it returns.
func TestPostgresTxManager_ForeignManagerBeginsOwnTx_5917(t *testing.T) {
	poolA, poolB := &ownedPool{}, &ownedPool{}
	a, b := NewPostgresTxManager(poolA.begin), NewPostgresTxManager(poolB.begin)

	err := a.WithTransaction(context.Background(), func(ctxA context.Context) error {
		if err := b.WithTransaction(ctxA, func(ctxB context.Context) error {
			wantAmbient(t, ctxB, "inside B", poolB.onlyTx(t))
			return nil
		}); err != nil {
			return err
		}
		if txB := poolB.onlyTx(t); txB.commits != 1 || txB.rollbacks != 0 {
			t.Errorf("B tx commits=%d rollbacks=%d, want 1 and 0 as soon as B returns", txB.commits, txB.rollbacks)
		}
		wantAmbient(t, ctxA, "after B", poolA.onlyTx(t))
		return nil
	})
	if err != nil {
		t.Fatalf("WithTransaction: %v", err)
	}
	if txA := poolA.onlyTx(t); txA.commits != 1 || txA.rollbacks != 0 {
		t.Errorf("A tx commits=%d rollbacks=%d, want 1 and 0", txA.commits, txA.rollbacks)
	}
}

// TestPostgresTxManager_ReenteredOwnerResolvesItsTx_5917: A -> B -> A joins
// A's transaction again and exposes it as the ambient one.
func TestPostgresTxManager_ReenteredOwnerResolvesItsTx_5917(t *testing.T) {
	poolA, poolB := &ownedPool{}, &ownedPool{}
	a, b := NewPostgresTxManager(poolA.begin), NewPostgresTxManager(poolB.begin)

	err := a.WithTransaction(context.Background(), func(ctxA context.Context) error {
		return b.WithTransaction(ctxA, func(ctxB context.Context) error {
			if err := a.WithTransaction(ctxB, func(ctxAgain context.Context) error {
				wantAmbient(t, ctxAgain, "A inside B inside A", poolA.onlyTx(t))
				// B again, below the re-entered A, joins B's own tx.
				return b.WithTransaction(ctxAgain, func(ctxBAgain context.Context) error {
					wantAmbient(t, ctxBAgain, "B re-entered", poolB.onlyTx(t))
					return nil
				})
			}); err != nil {
				return err
			}
			if txA := poolA.onlyTx(t); txA.commits != 0 || txA.rollbacks != 0 {
				t.Errorf("a re-entered call must not end A's tx: commits=%d rollbacks=%d", txA.commits, txA.rollbacks)
			}
			return nil
		})
	})
	if err != nil {
		t.Fatalf("WithTransaction: %v", err)
	}
	if got := poolA.onlyTx(t).commits; got != 1 {
		t.Errorf("A commits = %d, want 1", got)
	}
	if got := poolB.onlyTx(t).commits; got != 1 {
		t.Errorf("B commits = %d, want 1", got)
	}
}

// TestPostgresTxManager_ForeignOutcomesAreIndependent_5917: each of two
// foreign managers decides only its own transaction.
func TestPostgresTxManager_ForeignOutcomesAreIndependent_5917(t *testing.T) {
	boom := errors.New("boom")

	t.Run("inner error rolls back the inner only", func(t *testing.T) {
		poolA, poolB := &ownedPool{}, &ownedPool{}
		a, b := NewPostgresTxManager(poolA.begin), NewPostgresTxManager(poolB.begin)
		err := a.WithTransaction(context.Background(), func(ctxA context.Context) error {
			if berr := b.WithTransaction(ctxA, func(context.Context) error { return boom }); !errors.Is(berr, boom) {
				t.Errorf("inner error = %v, want boom", berr)
			}
			return nil // the outer swallows it
		})
		if err != nil {
			t.Fatalf("outer: %v", err)
		}
		txA, txB := poolA.onlyTx(t), poolB.onlyTx(t)
		if txA.commits != 1 || txA.rollbacks != 0 || txB.commits != 0 || txB.rollbacks != 1 {
			t.Errorf("A=%+v B=%+v, want A committed and B rolled back", *txA, *txB)
		}
	})

	t.Run("inner commit survives an outer rollback", func(t *testing.T) {
		poolA, poolB := &ownedPool{}, &ownedPool{}
		a, b := NewPostgresTxManager(poolA.begin), NewPostgresTxManager(poolB.begin)
		err := a.WithTransaction(context.Background(), func(ctxA context.Context) error {
			if berr := b.WithTransaction(ctxA, func(context.Context) error { return nil }); berr != nil {
				return berr
			}
			return boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("outer error = %v, want boom", err)
		}
		txA, txB := poolA.onlyTx(t), poolB.onlyTx(t)
		if txA.commits != 0 || txA.rollbacks != 1 || txB.commits != 1 || txB.rollbacks != 0 {
			t.Errorf("A=%+v B=%+v, want A rolled back and B committed", *txA, *txB)
		}
	})
}

// TestNewPostgresTxManagerForPool_SharesByKey_5917: managers share a
// transaction exactly when they carry an equal pool key.
func TestNewPostgresTxManagerForPool_SharesByKey_5917(t *testing.T) {
	// nest runs inner inside outer and returns the number of begins.
	nest := func(t *testing.T, outer, inner func(PgxBeginFunc) TxManager) int {
		t.Helper()
		pool := &ownedPool{}
		out, in := outer(pool.begin), inner(pool.begin)
		err := out.WithTransaction(context.Background(), func(ctx context.Context) error {
			return in.WithTransaction(ctx, func(context.Context) error { return nil })
		})
		if err != nil {
			t.Fatalf("WithTransaction: %v", err)
		}
		for i, tx := range pool.txs {
			if tx.commits != 1 || tx.rollbacks != 0 {
				t.Errorf("tx %d: commits=%d rollbacks=%d, want 1 and 0", i, tx.commits, tx.rollbacks)
			}
		}
		return len(pool.txs)
	}
	forKey := func(key any) func(PgxBeginFunc) TxManager {
		return func(b PgxBeginFunc) TxManager { return NewPostgresTxManagerForPool(key, b) }
	}
	shared, other := &struct{ n int }{1}, &struct{ n int }{2}

	cases := []struct {
		name         string
		outer, inner func(PgxBeginFunc) TxManager
		begins       int
	}{
		{"same key", forKey(shared), forKey(shared), 1},
		{"different keys", forKey(shared), forKey(other), 2},
		{"keyed outer, plain inner", forKey(shared), NewPostgresTxManager, 2},
		{"plain outer, keyed inner", NewPostgresTxManager, forKey(shared), 2},
		{"two plain managers over one pool", NewPostgresTxManager, NewPostgresTxManager, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := nest(t, c.outer, c.inner); got != c.begins {
				t.Errorf("begins = %d, want %d", got, c.begins)
			}
		})
	}
}

// TestNewPostgresTxManagerForPool_BadArgumentsPanic_5917: a key that cannot
// identify a pool fails loudly at the wire site.
func TestNewPostgresTxManagerForPool_BadArgumentsPanic_5917(t *testing.T) {
	var nilPool *ownedPool
	good := (&ownedPool{}).begin
	cases := map[string]func(){
		"nil begin":              func() { NewPostgresTxManagerForPool(&ownedPool{}, nil) },
		"nil key":                func() { NewPostgresTxManagerForPool(nil, good) },
		"typed-nil pointer key":  func() { NewPostgresTxManagerForPool(nilPool, good) },
		"slice key":              func() { NewPostgresTxManagerForPool([]int{1}, good) },
		"struct holding a slice": func() { NewPostgresTxManagerForPool(struct{ v any }{v: []int{1}}, good) },
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("NewPostgresTxManagerForPool did not panic")
				}
			}()
			build()
		})
	}
}
