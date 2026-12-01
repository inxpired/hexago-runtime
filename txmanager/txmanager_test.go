package txmanager

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"sync"
	"testing"
)

// ---------------------------------------------------------------------------
// Noop (#898 honest-no-op, #986 ctx-cancel, #987 panic-propagate)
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

// #986: a pre-cancelled context must short-circuit — fn never runs and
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

// #987: a panicking fn propagates the panic (nothing to roll back for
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
// Nesting (#1745) — participate-when-nested, the outermost call owns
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

// ── Nil-tx guard tests (issue #2458) ─────────────────────────────────────────

// TestPostgresTxManager_BeginReturnsNilTxNoError_2458 is the regression test
// for issue #2458. If a PgxBeginFunc returns (nil, nil) — a nil PgxTx without
// an error — WithTransaction must detect this and return an error rather than
// proceeding to deferred tx.Rollback/tx.Commit calls on a nil interface, which
// would panic and mask the original error.
//
// Before the fix: the nil tx falls through to the deferred guard, which calls
// tx.Rollback(context.Background()), a method call on a nil interface → panic.
//
// After the fix: a tx==nil guard after the begin call returns a descriptive
// error without touching tx, and fn is never called.
func TestPostgresTxManager_BeginReturnsNilTxNoError_2458(t *testing.T) {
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
