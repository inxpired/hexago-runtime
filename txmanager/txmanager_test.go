package txmanager

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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

// isoDriverSeq makes every newIsoDB driver name unique within the process.
var isoDriverSeq atomic.Int64

// isoProbe records the isolation level every BeginTx reached the driver with.
type isoProbe struct {
	mu     sync.Mutex
	levels []driver.IsolationLevel
}

func (p *isoProbe) seen() []driver.IsolationLevel {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]driver.IsolationLevel(nil), p.levels...)
}

type isoDriver struct{ p *isoProbe }

func (d isoDriver) Open(string) (driver.Conn, error) { return &isoConn{p: d.p}, nil }

type isoConn struct{ p *isoProbe }

func (c *isoConn) Prepare(string) (driver.Stmt, error) { return &isoStmt{}, nil }
func (c *isoConn) Close() error                        { return nil }
func (c *isoConn) Begin() (driver.Tx, error)           { return isoTx{}, nil }

// BeginTx is what database/sql calls when the manager passes TxOptions; a
// driver without it refuses every non-default isolation level.
func (c *isoConn) BeginTx(_ context.Context, opts driver.TxOptions) (driver.Tx, error) {
	c.p.mu.Lock()
	c.p.levels = append(c.p.levels, driver.IsolationLevel(opts.Isolation))
	c.p.mu.Unlock()
	return isoTx{}, nil
}

type isoTx struct{}

func (isoTx) Commit() error   { return nil }
func (isoTx) Rollback() error { return nil }

type isoStmt struct{}

func (*isoStmt) Close() error                               { return nil }
func (*isoStmt) NumInput() int                              { return -1 }
func (*isoStmt) Exec([]driver.Value) (driver.Result, error) { return driver.RowsAffected(1), nil }
func (*isoStmt) Query([]driver.Value) (driver.Rows, error)  { return &isoRows{}, nil }

type isoRows struct{}

func (*isoRows) Columns() []string         { return []string{} }
func (*isoRows) Close() error              { return nil }
func (*isoRows) Next([]driver.Value) error { return io.EOF }

func newIsoDB(t *testing.T) (*sql.DB, *isoProbe) {
	t.Helper()
	p := &isoProbe{}
	// sql.Register panics on a repeated name and a driver cannot be unregistered,
	// so the name must be unique per CALL, not per test: `go test -count=2` runs
	// the same test name twice in one process.
	name := fmt.Sprintf("txmanager_iso_5090_%s_%d", t.Name(), isoDriverSeq.Add(1))
	sql.Register(name, isoDriver{p: p})
	db, err := sql.Open(name, "probe")
	if err != nil {
		t.Fatalf("open probe db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, p
}

// TestNewMySQLReadCommittedTxManager_NilDBPanics pins the wire-site contract
// the plain constructors already have: a nil *sql.DB fails loudly at boot, not
// at the first mutation.
func TestNewMySQLReadCommittedTxManager_NilDBPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("NewMySQLReadCommittedTxManager(nil) did not panic")
			return
		}
	}()
	NewMySQLReadCommittedTxManager(nil)
}

// TestTxManagerIsolation pins which managers pick an isolation level.
// NewMySQLReadCommittedTxManager opens READ COMMITTED transactions: under
// MySQL's default REPEATABLE READ a snapshot pinned by a transaction's first
// plain read hides the commit a SELECT … FOR UPDATE just waited for, so a
// recompute that locks its parent row would still read stale rows. The
// generator wires it only into a project with a computed parent, so
// every other manager, NewMySQLTxManager included, keeps the driver default:
// REPEATABLE READ on MySQL, and no SET TRANSACTION round-trip.
func TestTxManagerIsolation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		ctor func(*sql.DB) TxManager
		want driver.IsolationLevel
	}{
		{"mysql-read-committed", NewMySQLReadCommittedTxManager, driver.IsolationLevel(sql.LevelReadCommitted)},
		{"mysql-default", NewMySQLTxManager, driver.IsolationLevel(sql.LevelDefault)},
		{"sql", NewSQLTxManager, driver.IsolationLevel(sql.LevelDefault)},
		{"sqlite", NewSQLiteTxManager, driver.IsolationLevel(sql.LevelDefault)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, p := newIsoDB(t)
			m := tc.ctor(db)
			ran := 0
			for range 2 {
				err := m.WithTransaction(context.Background(), func(ctx context.Context) error {
					ran++
					// A nested call participates: it must not begin (and so not
					// re-pick an isolation level) a second transaction.
					return m.WithTransaction(ctx, func(context.Context) error { return nil })
				})
				if err != nil {
					t.Fatalf("WithTransaction: %v", err)
				}
			}
			got := p.seen()
			// Positive control: the driver's BeginTx was reached once per outer call.
			if ran != 2 || len(got) != 2 {
				t.Fatalf("ran=%d, driver BeginTx calls=%d, want 2 and 2 (nested calls must not begin)", ran, len(got))
			}
			for i, lvl := range got {
				if lvl != tc.want {
					t.Errorf("transaction %d began at isolation %d, want %d", i, lvl, tc.want)
				}
			}
		})
	}
}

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

// TestPostgresTxManager_ForeignManagerBeginsOwnTx: a manager nested
// under another manager's transaction begins its own, and the outer tx is
// the ambient one again once it returns.
func TestPostgresTxManager_ForeignManagerBeginsOwnTx(t *testing.T) {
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

// TestPostgresTxManager_ReenteredOwnerResolvesItsTx: A -> B -> A joins
// A's transaction again and exposes it as the ambient one.
func TestPostgresTxManager_ReenteredOwnerResolvesItsTx(t *testing.T) {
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

// TestPostgresTxManager_ForeignOutcomesAreIndependent: each of two
// foreign managers decides only its own transaction.
func TestPostgresTxManager_ForeignOutcomesAreIndependent(t *testing.T) {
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

// TestNewPostgresTxManagerForPool_SharesByKey: managers share a
// transaction exactly when they carry an equal pool key.
func TestNewPostgresTxManagerForPool_SharesByKey(t *testing.T) {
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

// TestNewPostgresTxManagerForPool_BadArgumentsPanic: a key that cannot
// identify a pool fails loudly at the wire site.
func TestNewPostgresTxManagerForPool_BadArgumentsPanic(t *testing.T) {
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

// SQLTxFor returns the tx of the database asked for, even below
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

// hangBound is how long a call that must return gets before the test calls it
// hung. It is not a timing assertion: a correct manager returns at once.
const hangBound = 10 * time.Second

// TestSQLTxManager_AcquireObservesCallerContext: with the pool
// exhausted, a call whose ctx ends while it waits for a connection returns
// that ctx error while the connection is still held, and never runs fn. It
// replaces the test that pinned the opposite.
func TestSQLTxManager_AcquireObservesCallerContext(t *testing.T) {
	cases := []struct {
		name string
		ctx  func() (context.Context, context.CancelFunc)
		// afterWait runs once the second call is waiting on the pool.
		afterWait func(cancel context.CancelFunc)
		want      error
	}{
		{
			name:      "cancelled while waiting",
			ctx:       func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) },
			afterWait: func(cancel context.CancelFunc) { cancel() },
			want:      context.Canceled,
		},
		{
			name: "deadline passes while waiting",
			ctx: func() (context.Context, context.CancelFunc) {
				return context.WithTimeout(context.Background(), 100*time.Millisecond)
			},
			afterWait: func(context.CancelFunc) {},
			want:      context.DeadlineExceeded,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, p := newProbeDB(t)
			db.SetMaxOpenConns(1)
			m := NewSQLTxManager(db)

			held := make(chan struct{})
			release := make(chan struct{})
			firstDone := make(chan error, 1)
			go func() {
				firstDone <- m.WithTransaction(context.Background(), func(context.Context) error {
					close(held)
					<-release
					return nil
				})
			}()
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			<-held
			before, _, _ := p.snapshot()

			ctx, cancel := tc.ctx()
			defer cancel()
			ran := false
			secondDone := make(chan error, 1)
			go func() {
				secondDone <- m.WithTransaction(ctx, func(context.Context) error { ran = true; return nil })
			}()
			for giveUp := time.Now().Add(hangBound); db.Stats().WaitCount < 1; {
				if time.Now().After(giveUp) {
					t.Fatal("the second call never waited for a connection")
				}
				time.Sleep(time.Millisecond)
			}
			tc.afterWait(cancel)

			select {
			case err := <-secondDone:
				if !errors.Is(err, tc.want) {
					t.Fatalf("error = %v, want errors.Is %v", err, tc.want)
				}
			case <-time.After(hangBound):
				t.Fatal("WithTransaction ignored its ctx while waiting for a pool connection")
			}
			if ran {
				t.Error("fn ran for a caller whose ctx ended during acquire")
			}
			if after, _, _ := p.snapshot(); after != before {
				t.Errorf("begins went from %d to %d, want no transaction for the second call", before, after)
			}
			unblock()
			if err := <-firstDone; err != nil {
				t.Fatalf("holding transaction: %v", err)
			}
			wantNoConnInUse(t, db)
		})
	}
}

// wantNoConnInUse fails when a connection was not returned to the pool.
func wantNoConnInUse(t *testing.T, db *sql.DB) {
	t.Helper()
	if n := db.Stats().InUse; n != 0 {
		t.Fatalf("db.Stats().InUse = %d, want 0 (connection leaked)", n)
	}
}

// wantNextCallWorks proves the pool of one connection is usable again.
func wantNextCallWorks(t *testing.T, db *sql.DB, m TxManager) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), hangBound)
	defer cancel()
	if err := m.WithTransaction(ctx, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("following call: %v", err)
	}
	wantNoConnInUse(t, db)
}

// TestSQLTxManager_ReleasesTheConnectionOnEveryExit: the manager now
// holds the pool connection itself, so every way out must hand it back.
func TestSQLTxManager_ReleasesTheConnectionOnEveryExit(t *testing.T) {
	exits := map[string]func(t *testing.T, m TxManager, p *txProbe){
		"success": func(t *testing.T, m TxManager, _ *txProbe) {
			if err := m.WithTransaction(context.Background(), func(context.Context) error { return nil }); err != nil {
				t.Fatalf("WithTransaction: %v", err)
			}
		},
		"fn error": func(t *testing.T, m TxManager, _ *txProbe) {
			boom := errors.New("boom")
			if err := m.WithTransaction(context.Background(), func(context.Context) error { return boom }); !errors.Is(err, boom) {
				t.Fatalf("error = %v, want boom", err)
			}
		},
		"fn panic": func(t *testing.T, m TxManager, _ *txProbe) {
			defer func() {
				if r := recover(); r != "boom" {
					t.Errorf("recovered %v, want boom", r)
				}
			}()
			_ = m.WithTransaction(context.Background(), func(context.Context) error { panic("boom") })
		},
		"fn Goexit": func(_ *testing.T, m TxManager, _ *txProbe) {
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = m.WithTransaction(context.Background(), func(context.Context) error {
					runtime.Goexit()
					return nil
				})
			}()
			<-done
		},
		"fn ends the tx itself": func(t *testing.T, m TxManager, _ *txProbe) {
			err := m.WithTransaction(context.Background(), func(ctx context.Context) error {
				tx, ok := SQLTx(ctx)
				if !ok {
					return errors.New("no tx on ctx")
				}
				return tx.Rollback()
			})
			if !errors.Is(err, sql.ErrTxDone) {
				t.Fatalf("error = %v, want sql.ErrTxDone from the commit", err)
			}
		},
		"commit error": func(t *testing.T, m TxManager, p *txProbe) {
			p.mu.Lock()
			p.commitErr = errors.New("disk full")
			p.mu.Unlock()
			if err := m.WithTransaction(context.Background(), func(context.Context) error { return nil }); err == nil {
				t.Fatal("WithTransaction succeeded, want the commit error")
			}
			p.mu.Lock()
			p.commitErr = nil
			p.mu.Unlock()
		},
	}
	for name, exit := range exits {
		t.Run(name, func(t *testing.T) {
			db, p := newProbeDB(t)
			db.SetMaxOpenConns(1)
			m := NewSQLTxManager(db)
			exit(t, m, p)
			wantNoConnInUse(t, db)
			wantNextCallWorks(t, db, m)
		})
	}
}

// staleDriver is a driver.Connector whose connections can refuse BEGIN with
// driver.ErrBadConn, the way a pooled connection the server dropped does.
type staleDriver struct {
	mu sync.Mutex
	// failBegins is how many further BEGINs answer driver.ErrBadConn
	// (negative: every one).
	failBegins int
	begins     int
	// dial, when set, replaces the dial.
	dial func(ctx context.Context) error
	// panicOnCommit makes Commit panic.
	panicOnCommit bool
}

func (d *staleDriver) Connect(ctx context.Context) (driver.Conn, error) {
	if d.dial != nil {
		if err := d.dial(ctx); err != nil {
			return nil, err
		}
	}
	return &staleConn{d: d}, nil
}

func (d *staleDriver) Driver() driver.Driver { return nil }

type staleConn struct{ d *staleDriver }

func (*staleConn) Prepare(string) (driver.Stmt, error) { return &probeStmt{}, nil }
func (*staleConn) Close() error                        { return nil }

func (c *staleConn) Begin() (driver.Tx, error) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	c.d.begins++
	if c.d.failBegins != 0 {
		c.d.failBegins--
		return nil, driver.ErrBadConn
	}
	return staleTx{d: c.d}, nil
}

type staleTx struct{ d *staleDriver }

func (t staleTx) Commit() error {
	if t.d.panicOnCommit {
		panic("driver bug in commit")
	}
	return nil
}
func (staleTx) Rollback() error { return nil }

func openStale(t *testing.T, d *staleDriver) *sql.DB {
	t.Helper()
	db := sql.OpenDB(d)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// TestSQLTxManager_RetriesBadConnOnBegin: sql.Conn.BeginTx does not
// retry driver.ErrBadConn the way sql.DB.BeginTx does, so the manager must.
func TestSQLTxManager_RetriesBadConnOnBegin(t *testing.T) {
	run := func(db *sql.DB) (ran bool, err error) {
		ctx, cancel := context.WithTimeout(context.Background(), hangBound)
		defer cancel()
		err = NewSQLTxManager(db).WithTransaction(ctx, func(context.Context) error { ran = true; return nil })
		return ran, err
	}

	t.Run("two bad connections then a good one", func(t *testing.T) {
		d := &staleDriver{failBegins: 2}
		db := openStale(t, d)
		ran, err := run(db)
		if err != nil || !ran {
			t.Fatalf("ran=%v err=%v, want fn to run on the third connection", ran, err)
		}
		if d.begins != 3 {
			t.Errorf("begins = %d, want 3", d.begins)
		}
		wantNoConnInUse(t, db)
	})

	t.Run("more stale idle connections than the minimum", func(t *testing.T) {
		const stale = 8
		d := &staleDriver{}
		db := openStale(t, d)
		db.SetMaxIdleConns(stale)
		var conns []*sql.Conn
		for range stale {
			c, err := db.Conn(context.Background())
			if err != nil {
				t.Fatalf("Conn: %v", err)
			}
			conns = append(conns, c)
		}
		for _, c := range conns {
			if err := c.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
		}
		if n := db.Stats().Idle; n != stale {
			t.Fatalf("idle = %d, want %d (setup)", n, stale)
		}
		d.failBegins = stale // every pooled connection is dead
		ran, err := run(db)
		if err != nil || !ran {
			t.Fatalf("ran=%v err=%v, want fn to run on a new connection", ran, err)
		}
		wantNoConnInUse(t, db)
	})

	t.Run("always bad ends with the error", func(t *testing.T) {
		d := &staleDriver{failBegins: -1}
		db := openStale(t, d)
		ran, err := run(db)
		if !errors.Is(err, driver.ErrBadConn) || ran {
			t.Fatalf("ran=%v err=%v, want driver.ErrBadConn and no fn", ran, err)
		}
		if d.begins != sqlBeginMinAttempts {
			t.Errorf("begins = %d, want %d", d.begins, sqlBeginMinAttempts)
		}
		wantNoConnInUse(t, db)
	})
}

// TestSQLTxManager_DialObservesCallerContext: a new-connection dial that
// hangs ends with the caller's deadline.
func TestSQLTxManager_DialObservesCallerContext(t *testing.T) {
	stop := make(chan struct{})
	d := &staleDriver{dial: func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-stop:
			return errors.New("dial abandoned by the test")
		}
	}}
	db := openStale(t, d)
	defer close(stop)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- NewSQLTxManager(db).WithTransaction(ctx, func(context.Context) error { return nil })
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("error = %v, want errors.Is context.DeadlineExceeded", err)
		}
	case <-time.After(hangBound):
		t.Fatal("the dial ignored the caller's deadline")
	}
}

// TestSQLTxManager_DriverPanicInCommitReachesTheCaller: closing a
// connection whose tx never let go of it would block forever and swallow the
// panic.
func TestSQLTxManager_DriverPanicInCommitReachesTheCaller(t *testing.T) {
	db := openStale(t, &staleDriver{panicOnCommit: true})
	got := make(chan any, 1)
	go func() {
		defer func() { got <- recover() }()
		_ = NewSQLTxManager(db).WithTransaction(context.Background(), func(context.Context) error { return nil })
	}()
	select {
	case r := <-got:
		if r != "driver bug in commit" {
			t.Fatalf("recovered %v, want the driver's panic", r)
		}
	case <-time.After(hangBound):
		t.Fatal("WithTransaction hung instead of re-panicking")
	}
}

// ---------------------------------------------------------------------------
// Noop (honest-no-op, ctx-cancel, panic-propagate)
// ---------------------------------------------------------------------------

func TestNoop_RunsFunctionExactlyOnce(t *testing.T) {
	tx := NewNoop()
	calls := 0
	err := tx.WithTransaction(context.Background(), func(ctx context.Context) error {
		calls++
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected fn to run once, ran %d times", calls)
	}
}

func TestNoop_PropagatesFunctionError(t *testing.T) {
	tx := NewNoop()
	want := errors.New("boom")
	got := tx.WithTransaction(context.Background(), func(ctx context.Context) error {
		return want
	})
	if !errors.Is(got, want) {
		t.Fatalf("want %v, got %v", want, got)
	}
}

func TestNoop_PassesContextThrough(t *testing.T) {
	type ctxKeyT string
	const key ctxKeyT = "k"
	ctx := context.WithValue(context.Background(), key, "v")
	tx := NewNoop()
	err := tx.WithTransaction(ctx, func(got context.Context) error {
		if got.Value(key) != "v" {
			t.Fatalf("expected context to be passed through unchanged")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// a pre-cancelled context must short-circuit — fn never runs and
// ctx.Err() is returned.
func TestNoop_PreCancelledContextShortCircuits(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls := 0
	err := NewNoop().WithTransaction(ctx, func(context.Context) error {
		calls++
		return nil
	})
	if calls != 0 {
		t.Fatalf("fn must not run on a pre-cancelled context, ran %d times", calls)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

// a panicking fn propagates the panic (nothing to roll back for
// Noop, but the panic must still reach the caller).
func TestNoop_PanicPropagates(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatalf("expected panic to propagate, recovered nil")
			return
		} else if r != "kaboom" {
			t.Fatalf("expected original panic value, got %v", r)
		}
	}()
	_ = NewNoop().WithTransaction(context.Background(), func(context.Context) error {
		panic("kaboom")
	})
}

func TestNewSQLTxManager_NilDBPanics(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatalf("expected panic for nil *sql.DB")
			return
		}
	}()
	_ = NewSQLTxManager(nil)
}

func TestNewPostgresTxManager_NilPoolPanics(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatalf("expected panic for nil pool")
			return
		}
	}()
	_ = NewPostgresTxManager(nil)
}

// ---------------------------------------------------------------------------
// SQL TxManager — high-fidelity fake *sql.Tx harness via database/sql/driver.
// Asserts the rollback-on-error / commit-on-nil / rollback-and-re-panic
// contract WITHOUT a real database (CI has no guaranteed SQL server).
// ---------------------------------------------------------------------------

// txProbe records which terminal transaction operation the driver saw.
type txProbe struct {
	mu         sync.Mutex
	committed  int
	rolledBack int
	begun      int
	commitErr  error // when set, probeTx.Commit returns it (commit-failure contract)
}

func (p *txProbe) snapshot() (begun, committed, rolledBack int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.begun, p.committed, p.rolledBack
}

type probeDriver struct{ p *txProbe }

func (d probeDriver) Open(string) (driver.Conn, error) { return &probeConn{p: d.p}, nil }

type probeConn struct{ p *txProbe }

func (c *probeConn) Prepare(string) (driver.Stmt, error) { return &probeStmt{}, nil }
func (c *probeConn) Close() error                        { return nil }
func (c *probeConn) Begin() (driver.Tx, error) {
	c.p.mu.Lock()
	c.p.begun++
	c.p.mu.Unlock()
	return &probeTx{p: c.p}, nil
}

type probeTx struct{ p *txProbe }

func (t *probeTx) Commit() error {
	t.p.mu.Lock()
	t.p.committed++
	ce := t.p.commitErr
	t.p.mu.Unlock()
	return ce
}
func (t *probeTx) Rollback() error {
	t.p.mu.Lock()
	t.p.rolledBack++
	t.p.mu.Unlock()
	return nil
}

type probeStmt struct{}

func (s *probeStmt) Close() error                               { return nil }
func (s *probeStmt) NumInput() int                              { return -1 }
func (s *probeStmt) Exec([]driver.Value) (driver.Result, error) { return driver.RowsAffected(1), nil }
func (s *probeStmt) Query([]driver.Value) (driver.Rows, error)  { return &probeRows{}, nil }

type probeRows struct{}

func (r *probeRows) Columns() []string         { return []string{} }
func (r *probeRows) Close() error              { return nil }
func (r *probeRows) Next([]driver.Value) error { return io.EOF }

func newProbeDB(t *testing.T) (*sql.DB, *txProbe) {
	t.Helper()
	p := &txProbe{}
	// database/sql panics on duplicate driver names; register a unique
	// driver per probe instance keyed off the probe pointer is overkill —
	// instead register one shared name once and route via a package-level
	// indirection. Simpler: register a fresh name each call.
	name := "txmanager_probe_" + t.Name()
	// sql.Register panics if the name is already registered; guard with
	// a recover so re-runs in the same process (e.g. -count=2) don't blow
	// up. The driver closure captures the probe pointer.
	func() {
		defer func() { _ = recover() }()
		sql.Register(name, probeDriver{p: p})
	}()
	db, err := sql.Open(name, "probe")
	if err != nil {
		t.Fatalf("open probe db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, p
}

func TestSQLTxManager_CommitsOnNilReturn(t *testing.T) {
	db, p := newProbeDB(t)
	m := NewSQLTxManager(db)
	err := m.WithTransaction(context.Background(), func(ctx context.Context) error {
		if tx, ok := SQLTx(ctx); !ok || tx == nil {
			t.Fatalf("expected a *sql.Tx scoped into ctx")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	begun, committed, rolledBack := p.snapshot()
	if begun != 1 || committed != 1 || rolledBack != 0 {
		t.Fatalf("want begun=1 committed=1 rolledBack=0, got begun=%d committed=%d rolledBack=%d", begun, committed, rolledBack)
	}
}

func TestSQLTxManager_RollsBackAndDoesNotCommitOnError(t *testing.T) {
	db, p := newProbeDB(t)
	m := NewSQLTxManager(db)
	want := errors.New("handler failed mid-multi-write")
	got := m.WithTransaction(context.Background(), func(ctx context.Context) error {
		return want
	})
	if !errors.Is(got, want) {
		t.Fatalf("want error propagated unchanged, got %v", got)
	}
	begun, committed, rolledBack := p.snapshot()
	if committed != 0 {
		t.Fatalf("a failed handler must NOT commit, committed=%d", committed)
	}
	if begun != 1 || rolledBack != 1 {
		t.Fatalf("want begun=1 rolledBack=1, got begun=%d rolledBack=%d", begun, rolledBack)
	}
}

func TestSQLTxManager_RollsBackAndRePanicsOnPanic(t *testing.T) {
	db, p := newProbeDB(t)
	m := NewSQLTxManager(db)
	func() {
		defer func() {
			r := recover()
			if r == nil {
				t.Fatalf("expected the panic to be re-raised after rollback")
				return
			}
			if r != "handler exploded" {
				t.Fatalf("expected original panic value, got %v", r)
			}
		}()
		_ = m.WithTransaction(context.Background(), func(ctx context.Context) error {
			panic("handler exploded")
		})
	}()
	begun, committed, rolledBack := p.snapshot()
	if committed != 0 {
		t.Fatalf("a panicking handler must NOT commit, committed=%d", committed)
	}
	if begun != 1 || rolledBack != 1 {
		t.Fatalf("want begun=1 rolledBack=1 (tx not leaked), got begun=%d rolledBack=%d", begun, rolledBack)
	}
}

func TestSQLTxManager_PreCancelledContextShortCircuits(t *testing.T) {
	db, p := newProbeDB(t)
	m := NewSQLTxManager(db)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := m.WithTransaction(ctx, func(context.Context) error { return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	begun, _, _ := p.snapshot()
	if begun != 0 {
		t.Fatalf("no transaction must be opened on a pre-cancelled context, begun=%d", begun)
	}
}

func TestMySQLAndSQLiteAliases_AreSQLTxManager(t *testing.T) {
	db, _ := newProbeDB(t)
	for _, ctor := range []func(*sql.DB) TxManager{NewMySQLTxManager, NewSQLiteTxManager} {
		if m := ctor(db); m == nil {
			t.Fatalf("alias constructor returned nil")
			return
		}
	}
}

// SQLTx returns (nil,false) outside a WithTransaction so adapters
// fall back to the bare pool — proves single-write paths are unchanged.
func TestSQLTx_AbsentOutsideTransaction(t *testing.T) {
	if tx, ok := SQLTx(context.Background()); ok || tx != nil {
		t.Fatalf("expected no tx outside WithTransaction, got ok=%v tx=%v", ok, tx)
	}
}

// ---------------------------------------------------------------------------
// Postgres TxManager — fake PgxPool/PgxTx (no real Postgres in CI).
// ---------------------------------------------------------------------------

type fakePgxTx struct {
	committed  bool
	rolledBack bool
	commitErr  error
}

func (t *fakePgxTx) Commit(context.Context) error {
	t.committed = true
	return t.commitErr
}
func (t *fakePgxTx) Rollback(context.Context) error {
	t.rolledBack = true
	return nil
}

type fakePgxPool struct {
	tx       *fakePgxTx
	beginErr error
}

func (p *fakePgxPool) Begin(context.Context) (PgxTx, error) {
	if p.beginErr != nil {
		return nil, p.beginErr
	}
	return p.tx, nil
}

func TestPostgresTxManager_CommitsOnNilReturn(t *testing.T) {
	tx := &fakePgxTx{}
	m := NewPostgresTxManager((&fakePgxPool{tx: tx}).Begin)
	err := m.WithTransaction(context.Background(), func(ctx context.Context) error {
		if got, ok := PgxTxFromContext(ctx); !ok || got == nil {
			t.Fatalf("expected pgx tx scoped into ctx")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !tx.committed || tx.rolledBack {
		t.Fatalf("want committed=true rolledBack=false, got committed=%v rolledBack=%v", tx.committed, tx.rolledBack)
	}
}

func TestPostgresTxManager_RollsBackOnError(t *testing.T) {
	tx := &fakePgxTx{}
	m := NewPostgresTxManager((&fakePgxPool{tx: tx}).Begin)
	want := errors.New("publish failed after save")
	got := m.WithTransaction(context.Background(), func(context.Context) error { return want })
	if !errors.Is(got, want) {
		t.Fatalf("want error propagated unchanged, got %v", got)
	}
	if tx.committed {
		t.Fatalf("a failed handler must NOT commit")
	}
	if !tx.rolledBack {
		t.Fatalf("a failed handler MUST roll back")
	}
}

func TestPostgresTxManager_RollsBackAndRePanicsOnPanic(t *testing.T) {
	tx := &fakePgxTx{}
	m := NewPostgresTxManager((&fakePgxPool{tx: tx}).Begin)
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatalf("expected panic to be re-raised")
				return
			} else if r != "pg boom" {
				t.Fatalf("expected original panic value, got %v", r)
			}
		}()
		_ = m.WithTransaction(context.Background(), func(context.Context) error { panic("pg boom") })
	}()
	if tx.committed {
		t.Fatalf("a panicking handler must NOT commit")
	}
	if !tx.rolledBack {
		t.Fatalf("a panicking handler MUST roll back (tx not leaked)")
	}
}

func TestPostgresTxManager_BeginErrorPropagates(t *testing.T) {
	want := errors.New("pool exhausted")
	m := NewPostgresTxManager((&fakePgxPool{beginErr: want}).Begin)
	got := m.WithTransaction(context.Background(), func(context.Context) error { return nil })
	if !errors.Is(got, want) {
		t.Fatalf("want begin error wrapped, got %v", got)
	}
}

func TestPostgresTxManager_PreCancelledContextShortCircuits(t *testing.T) {
	tx := &fakePgxTx{}
	pool := &fakePgxPool{tx: tx}
	m := NewPostgresTxManager(pool.Begin)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := m.WithTransaction(ctx, func(context.Context) error { return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if tx.committed || tx.rolledBack {
		t.Fatalf("no transaction work must happen on a pre-cancelled context")
	}
}

func TestPgxTxFromContext_AbsentOutsideTransaction(t *testing.T) {
	if tx, ok := PgxTxFromContext(context.Background()); ok || tx != nil {
		t.Fatalf("expected no pgx tx outside WithTransaction")
	}
}

// ---------------------------------------------------------------------------
// Nesting — participate-when-nested, the outermost call owns
// begin/commit/rollback, no savepoints.
//
// Property under test (SQL): a hand-written endpoint that wraps several
// generated service calls (each itself a WithTransaction) in ONE outer
// WithTransaction must get a SINGLE atomic transaction — exactly one
// begin and one commit, not one per nested call. A nested call must
// observe the SAME *sql.Tx via SQLTx so its writes land on the outer tx.
// ---------------------------------------------------------------------------

func TestSQLTxManager_NestedDoesNotReBeginAndSharesTx(t *testing.T) {
	db, p := newProbeDB(t)
	m := NewSQLTxManager(db)

	var outerTx *sql.Tx
	err := m.WithTransaction(context.Background(), func(outerCtx context.Context) error {
		tx, ok := SQLTx(outerCtx)
		if !ok || tx == nil {
			t.Fatalf("outer call must scope a *sql.Tx into ctx")
		}
		outerTx = tx
		// Simulate two generated service calls nested under the outer tx.
		for range 2 {
			if nerr := m.WithTransaction(outerCtx, func(innerCtx context.Context) error {
				innerTx, ok := SQLTx(innerCtx)
				if !ok || innerTx == nil {
					t.Fatalf("nested call must still see a *sql.Tx in ctx")
				}
				if innerTx != outerTx {
					t.Fatalf("nested call must observe the SAME tx as the outer call (no re-begin)")
				}
				return nil
			}); nerr != nil {
				t.Fatalf("nested WithTransaction returned error: %v", nerr)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("outer WithTransaction returned error: %v", err)
	}
	begun, committed, rolledBack := p.snapshot()
	if begun != 1 || committed != 1 || rolledBack != 0 {
		t.Fatalf("nesting must produce ONE atomic tx: want begun=1 committed=1 rolledBack=0, got begun=%d committed=%d rolledBack=%d", begun, committed, rolledBack)
	}
}

// Property: an inner participant's error aborts the WHOLE transaction
// (flat participation, no savepoints) — exactly one rollback, no commit.
func TestSQLTxManager_NestedInnerErrorRollsBackWholeTx(t *testing.T) {
	db, p := newProbeDB(t)
	m := NewSQLTxManager(db)
	want := errors.New("inner service failed")
	got := m.WithTransaction(context.Background(), func(outerCtx context.Context) error {
		return m.WithTransaction(outerCtx, func(context.Context) error { return want })
	})
	if !errors.Is(got, want) {
		t.Fatalf("inner error must propagate to the outermost caller unchanged, got %v", got)
	}
	begun, committed, rolledBack := p.snapshot()
	if committed != 0 {
		t.Fatalf("an inner error must abort the whole tx: committed=%d", committed)
	}
	if begun != 1 || rolledBack != 1 {
		t.Fatalf("want exactly one begin and one rollback (no savepoints), got begun=%d rolledBack=%d", begun, rolledBack)
	}
}

// Property: sibling sequential calls AFTER an outer commit begin fresh —
// participation is scoped to the live tx, not sticky.
func TestSQLTxManager_SiblingCallsAfterCommitBeginFresh(t *testing.T) {
	db, p := newProbeDB(t)
	m := NewSQLTxManager(db)
	for i := range 3 {
		if err := m.WithTransaction(context.Background(), func(context.Context) error { return nil }); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	begun, committed, rolledBack := p.snapshot()
	if begun != 3 || committed != 3 || rolledBack != 0 {
		t.Fatalf("three independent outermost calls must each begin+commit: want begun=3 committed=3 rolledBack=0, got begun=%d committed=%d rolledBack=%d", begun, committed, rolledBack)
	}
}

// Property under test (Postgres): same as SQL — nested calls participate
// in the outer pgx.Tx; exactly one begin and one commit; the nested fn
// observes the SAME PgxTx via PgxTxFromContext.
func TestPostgresTxManager_NestedDoesNotReBeginAndSharesTx(t *testing.T) {
	tx := &fakePgxTx{}
	pool := &fakePgxPool{tx: tx}
	begins := 0
	beginCounting := func(ctx context.Context) (PgxTx, error) {
		begins++
		return pool.Begin(ctx)
	}
	m := NewPostgresTxManager(beginCounting)

	var outerTx PgxTx
	err := m.WithTransaction(context.Background(), func(outerCtx context.Context) error {
		got, ok := PgxTxFromContext(outerCtx)
		if !ok || got == nil {
			t.Fatalf("outer call must scope a pgx tx into ctx")
		}
		outerTx = got
		for range 2 {
			if nerr := m.WithTransaction(outerCtx, func(innerCtx context.Context) error {
				innerTx, ok := PgxTxFromContext(innerCtx)
				if !ok || innerTx == nil {
					t.Fatalf("nested call must still see a pgx tx in ctx")
				}
				if innerTx != outerTx {
					t.Fatalf("nested call must observe the SAME pgx tx (no re-begin)")
				}
				return nil
			}); nerr != nil {
				t.Fatalf("nested WithTransaction returned error: %v", nerr)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("outer WithTransaction returned error: %v", err)
	}
	if begins != 1 {
		t.Fatalf("nesting must begin exactly one tx, got %d begins", begins)
	}
	if !tx.committed || tx.rolledBack {
		t.Fatalf("the single outer tx must commit once and not roll back, got committed=%v rolledBack=%v", tx.committed, tx.rolledBack)
	}
}

// Property: an inner participant's error rolls back the whole pgx tx and
// never commits (flat participation, no savepoints).
func TestPostgresTxManager_NestedInnerErrorRollsBackWholeTx(t *testing.T) {
	tx := &fakePgxTx{}
	pool := &fakePgxPool{tx: tx}
	begins := 0
	m := NewPostgresTxManager(func(ctx context.Context) (PgxTx, error) {
		begins++
		return pool.Begin(ctx)
	})
	want := errors.New("inner pg service failed")
	got := m.WithTransaction(context.Background(), func(outerCtx context.Context) error {
		return m.WithTransaction(outerCtx, func(context.Context) error { return want })
	})
	if !errors.Is(got, want) {
		t.Fatalf("inner error must propagate to the outermost caller unchanged, got %v", got)
	}
	if begins != 1 {
		t.Fatalf("want exactly one begin (no re-begin on nest), got %d", begins)
	}
	if tx.committed {
		t.Fatalf("an inner error must abort the whole tx (no commit)")
	}
	if !tx.rolledBack {
		t.Fatalf("an inner error must roll the whole tx back")
	}
}

// Property: sibling sequential pgx calls after an outer commit begin
// fresh transactions — participation is scoped to the live tx.
func TestPostgresTxManager_SiblingCallsAfterCommitBeginFresh(t *testing.T) {
	begins := 0
	commits := 0
	m := NewPostgresTxManager(func(context.Context) (PgxTx, error) {
		begins++
		return &countingCommitPgxTx{commits: &commits}, nil
	})
	for i := range 3 {
		if err := m.WithTransaction(context.Background(), func(context.Context) error { return nil }); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if begins != 3 || commits != 3 {
		t.Fatalf("three independent outermost calls must each begin+commit: want begins=3 commits=3, got begins=%d commits=%d", begins, commits)
	}
}

// countingCommitPgxTx is a PgxTx that tallies commits across the sibling
// fresh-begin test (each sibling gets its own tx, so a single shared
// fakePgxTx wouldn't distinguish per-tx commits).
type countingCommitPgxTx struct{ commits *int }

func (t *countingCommitPgxTx) Commit(context.Context) error   { *t.commits++; return nil }
func (t *countingCommitPgxTx) Rollback(context.Context) error { return nil }

// ── Nil-tx guard tests ─────────────────────────────────────────

// TestPostgresTxManager_BeginReturnsNilTxNoError is the regression test
// for the nil-tx case. If a PgxBeginFunc returns (nil, nil) — a nil PgxTx without
// an error — WithTransaction must detect this and return an error rather than
// proceeding to deferred tx.Rollback/tx.Commit calls on a nil interface, which
// would panic and mask the original error.
//
// Before the fix: the nil tx falls through to the deferred guard, which calls
// tx.Rollback(context.Background()), a method call on a nil interface → panic.
//
// After the fix: a tx==nil guard after the begin call returns a descriptive
// error without touching tx, and fn is never called.
func TestPostgresTxManager_BeginReturnsNilTxNoError(t *testing.T) {
	// A PgxBeginFunc that returns (nil, nil) — the misbehaving DI seam.
	nilBegin := func(_ context.Context) (PgxTx, error) {
		return nil, nil
	}
	m := NewPostgresTxManager(nilBegin)

	fnCalled := false
	err := m.WithTransaction(context.Background(), func(context.Context) error {
		fnCalled = true
		return nil
	})

	// Must return an error — never call fn on a nil tx.
	if err == nil {
		t.Fatalf("WithTransaction(nil tx, nil err from begin): got nil error, want a descriptive error (nil-tx panic prevention, issue #2458)")
	}
	if fnCalled {
		t.Fatalf("fn must NOT be called when begin returns nil tx")
	}
}
