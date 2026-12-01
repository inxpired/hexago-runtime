// Package txmanager defines the transaction boundary abstraction used by
// every Hexago-generated service.
//
// The service layer depends only on the TxManager interface; concrete
// implementations live next to their driver. NewSQLTxManager wraps a
// database/sql *DB (MySQL, SQLite — both speak the standard library's
// transaction API). NewMySQLTxManager and NewSQLiteTxManager are
// readability aliases for the same database/sql machinery, named for
// the wire site; NewMySQLReadCommittedTxManager is the MySQL one that
// opens READ COMMITTED transactions, wired only for a project with a
// `computed:` parent (#5090). NewPostgresTxManager wraps a pgx pool through the
// PgxBeginFunc closure so this package never imports pgx itself — the
// generated project supplies the closure over its *pgxpool.Pool (see
// PgxBeginFunc for why a func, not a pool interface, is required).
// Swapping an implementation is a one-line change at the composition
// root — the service code is unaware.
//
// Use NewNoop when the project has no database (database: none), for
// the in-memory adapter, in unit tests, or anywhere a real transaction
// is not required. NewNoop is an HONEST no-op: it opens no transaction,
// so a mid-closure error does NOT undo earlier writes (see issue #898).
//
// Adapter participation. A driver-backed manager begins the transaction,
// stores the live handle in the context it passes to fn, commits on a
// nil return, and rolls back on error or panic. Generated outbound
// adapters pull that handle back out with SQLTx / PgxTx and fall back
// to the bare pool when none is present — so a single-write path that
// never entered WithTransaction behaves exactly as before (byte-stable
// codegen) while a multi-write path inside WithTransaction is atomic.
//
// Mongo. NewMongoTxManager wraps a MongoDB multi-document transaction
// through the MongoTxRunner closure so this package never imports the
// mongo driver — the generated project supplies the closure over its
// *mongo.Client (mirrors the pgx-free PgxBeginFunc discipline).
// `hexago init --database mongodb` wires it by default in the generated
// main.go; this is shipped, not a follow-up. It requires a replica-set
// deployment (single-node Mongo has no multi-document transactions), so
// projects that stay on single-node Mongo use NewNoop instead, with the
// best-effort-then-reconcile caveat: each write commits on its own, so a
// failure part-way leaves the earlier writes in place and the application
// has to reconcile them. A known residual: there is no general
// (non-sequence, multi-collection) live-replica-set rollback proof.
package txmanager

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"reflect"
)

// TxManager wraps a function in a transaction. Implementations must
// honor ctx cancellation (return ctx.Err() without running fn when the
// context is already cancelled) and propagate the function's error
// unchanged after rolling back.
//
// Panic contract: an implementation MUST recover a panic raised by fn,
// roll back the open transaction, and then re-panic with the original
// value so the HTTP/gRPC middleware's recover still catches it and the
// transaction is never left open. NewNoop has no transaction to roll
// back, so it lets the panic propagate directly (still no leak) — the
// observable contract ("a panicking fn never leaves a tx open and the
// panic still reaches the caller") holds for every implementation.
//
// Nesting (participate-when-nested). Each generated service Create /
// Update / Delete wraps its body in WithTransaction, so a hand-written
// endpoint that composes several service calls inside an OUTER
// WithTransaction must get ONE atomic transaction, not one per service
// call (issue #1745). A driver-backed implementation therefore checks
// whether ctx already carries a transaction it may join: if so it is a
// NESTED call and runs fn on the existing transaction — it does NOT
// begin, commit, or roll back. The OUTERMOST call owns
// begin/commit/rollback; an inner participant's error (or panic)
// propagates up unchanged, so the outermost call rolls the WHOLE
// transaction back. There are NO savepoints — nesting is flat
// participation, so an inner error aborts everything, not just the
// inner unit.
//
// Which transaction a manager may join depends on the driver. A
// database/sql manager joins a transaction begun over its own *sql.DB
// (#5457). A PostgreSQL manager joins a transaction it began itself, or,
// when built with [NewPostgresTxManagerForPool], one begun by a manager
// carrying the same pool key (#5917). A Mongo manager joins any ambient
// Mongo transaction. Otherwise, and always across drivers, the inner
// manager begins an independent transaction that commits or rolls back on
// its own: an inner commit stays even when the outer transaction later
// rolls back. NewNoop never carries a transaction, so every Noop call is
// begin-new-shaped (still an honest no-op).
type TxManager interface {
	WithTransaction(ctx context.Context, fn func(ctx context.Context) error) error
}

// NewNoop returns a TxManager that executes fn(ctx) directly without
// opening any transaction. Safe for tests and for the database: none
// configuration generated by `hexago init`.
//
// Honest no-op (#898): because there is no real transaction, a non-nil
// return from fn does NOT undo writes fn already performed. It honors
// ctx cancellation (returns ctx.Err() before running fn when the
// context is already cancelled, #986) and lets a panic propagate
// unchanged — there is nothing to roll back, so the panic contract is
// satisfied trivially (#987).
func NewNoop() TxManager { return noopTx{} }

type noopTx struct{}

// WithTransaction runs fn(ctx) directly with no database transaction.
// It short-circuits with ctx.Err() when the context is already
// cancelled (honoring the interface's cancellation contract, #986) and
// otherwise returns fn's error unchanged. A panic from fn propagates
// unrecovered — there is no transaction to roll back, so the panic
// contract holds without a defer (#987).
func (noopTx) WithTransaction(ctx context.Context, fn func(ctx context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(ctx)
}

// ctxKey is the unexported context key under which a live transaction
// handle is stored. Unexported so only this package can set it; the
// SQLTx / PgxTx accessors are the only read path.
type ctxKey int

const (
	sqlTxKey ctxKey = iota
	pgxTxKey
	mongoTxKey
)

// sqlTxManager is the database/sql-backed TxManager. It serves every
// driver that speaks the standard library's transaction API — MySQL
// (go-sql-driver/mysql) and SQLite (modernc.org/sqlite) in the
// Hexago-generated set. SQLite's single-writer reality means
// concurrent WithTransaction calls serialize at the driver; that is
// correct (and documented) behaviour, not a bug.
type sqlTxManager struct {
	db *sql.DB
	// opts is passed to BeginTx; nil means the driver's default isolation.
	// Only NewMySQLReadCommittedTxManager sets it (READ COMMITTED, #5090).
	opts *sql.TxOptions
}

// NewSQLTxManager returns a TxManager backed by a database/sql *DB. It
// works for any driver implementing the standard library transaction
// API — MySQL and SQLite in the generated set. BeginTx → store the
// *sql.Tx in ctx → run fn(ctx) → Commit on nil → Rollback on error or
// panic (re-panicking after rollback). Panics with an actionable
// message when db is nil so a misconfigured wire site fails loudly at
// boot rather than at the first mutation.
func NewSQLTxManager(db *sql.DB) TxManager {
	if db == nil {
		panic("txmanager: NewSQLTxManager requires a non-nil *sql.DB")
	}
	return &sqlTxManager{db: db}
}

// NewMySQLTxManager is a readability alias for NewSQLTxManager, named
// for the MySQL wire site. MySQL speaks the standard library's
// transaction API, so the implementation is identical: every
// transaction runs at the server's default isolation level (REPEATABLE
// READ on a stock MySQL), with no extra SET TRANSACTION round-trip.
// A project with a `computed:` parent wires NewMySQLReadCommittedTxManager
// instead (#5090); every other MySQL project keeps this constructor.
func NewMySQLTxManager(db *sql.DB) TxManager { return NewSQLTxManager(db) }

// NewMySQLReadCommittedTxManager is NewMySQLTxManager with one
// difference: every transaction it opens is READ COMMITTED, not MySQL's
// default REPEATABLE READ (#5090). The generator wires it ONLY into a
// main.go whose project has a `computed:` parent; every other MySQL
// project keeps NewMySQLTxManager and the server default. The
// constructor's signature and the plain one's are the same, so the
// swap is a one-word change at the `@hexago:wire:txmanager` site.
//
// Why. Under REPEATABLE READ the first plain SELECT of a transaction pins a
// snapshot for the rest of it, and a locking read (SELECT … FOR UPDATE) that
// waited for another transaction's commit does not move that snapshot. A
// generated child write reads before it recomputes its parent's aggregates
// (an Update loads the child row, a Delete preloads it), so after waiting for
// the parent row lock the recompute's plain re-reads of the parent and of the
// children still showed the state from BEFORE the competing writer committed:
// the lost aggregate the lock was added to prevent, now surfacing as a 409
// version conflict. Under READ COMMITTED every statement reads the latest
// committed rows, which is the PostgreSQL default these generated adapters
// were written against, so a lock wait is followed by reads that see the
// competing commit.
//
// Operators: READ COMMITTED needs row-based binary logging when the binlog is
// enabled (MySQL 8's default, binlog_format=ROW); a server forced to
// STATEMENT logging refuses writes in a READ COMMITTED transaction (error 1665:
// the statement-based format is unsafe at that level). The driver must also
// support isolation levels (go-sql-driver/mysql does).
func NewMySQLReadCommittedTxManager(db *sql.DB) TxManager {
	m := NewSQLTxManager(db).(*sqlTxManager)
	m.opts = &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	return m
}

// NewSQLiteTxManager is a readability alias for NewSQLTxManager, named
// for the SQLite wire site. SQLite serializes writers, so nested or
// concurrent WithTransaction calls queue at the driver — correct
// single-writer behaviour, not a deadlock.
func NewSQLiteTxManager(db *sql.DB) TxManager { return NewSQLTxManager(db) }

// WithTransaction begins a *sql.Tx, scopes it into ctx, runs fn, and
// commits on a nil return. On a non-nil error it rolls back and returns
// the error unchanged. On a panic it rolls back and re-panics with the
// original value so upstream recover middleware still fires and the tx
// is never leaked. Honors a pre-cancelled context by returning
// ctx.Err() before opening the transaction.
//
// Acquire (#5918). The pool's connection wait and any new-connection dial
// run under the caller's ctx ([sql.DB.Conn]): when ctx ends first, fn
// never runs and the returned error wraps ctx.Err(), so errors.Is finds
// context.Canceled or context.DeadlineExceeded. A begin that fails with
// driver.ErrBadConn (a pooled connection the server has dropped) is
// retried on another connection while ctx is live, for at most max(3, n+2)
// attempts in all, n being the idle connections pooled at the first failure.
//
// Commit context (#2568). BEGIN is sent with context.Background() rather
// than the caller's ctx, to prevent the caller's lifetime from aborting the
// commit phase after fn has already succeeded. *sql.Tx's Commit and
// Rollback take no context of their own: database/sql watches the ctx that
// was passed to BeginTx for the transaction's whole lifetime. With the
// caller's ctx, a cancel after fn returned nil would make Commit() return
// ctx.Err() without calling the driver — the caller then sees failure on a
// logically successful operation and may retry, producing a duplicate
// write (phantom write). fn still receives the caller's ctx, so context
// values and deadline propagation inside fn are unaffected; mid-fn query
// cancellations still work because generated adapters call ExecContext /
// QueryContext with the fn-supplied ctx, not the transaction's internal
// context. Mirrors the protection the pgx path has had since #2050. The
// remaining gap: a BEGIN or COMMIT round trip that stalls does not observe
// the caller's deadline; bound it with the driver's own I/O timeouts or a
// server-side statement timeout.
//
// Nesting (participate-when-nested, #1745). If ctx already carries a
// *sql.Tx scoped by a sqlTxManager over THIS manager's *sql.DB (a tx
// owned by a manager on another DB does not count, #5457), this is a
// NESTED call: it runs fn(ctx) directly on the existing transaction and
// returns fn's error unchanged — it does NOT begin, commit, or roll
// back. The outermost call owns begin/commit/rollback, so an inner
// participant's error (or panic) propagates up and rolls the WHOLE
// transaction back; there are no savepoints. This is what makes a
// hand-written endpoint composing several generated service calls
// (each of which wraps its body in WithTransaction) atomic.
func (m *sqlTxManager) WithTransaction(ctx context.Context, fn func(ctx context.Context) error) (err error) {
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	// Nested: a tx on THIS manager's *sql.DB is already in flight on ctx.
	// Participate in it rather than begin a second, independent tx. A tx
	// scoped by a manager over a DIFFERENT *sql.DB does not count (#5457):
	// joining it would run this DB's writes on the other DB's connection.
	if outer := findSQLScope(ctx, m.db); outer != nil {
		if head, _ := ctx.Value(sqlTxKey).(*sqlTxScope); head == outer {
			return fn(ctx)
		}
		// An inner manager on another DB is the innermost scope; re-expose
		// this DB's tx as the innermost so SQLTx(ctx) inside fn resolves
		// to the tx matching the manager that was called.
		return fn(context.WithValue(ctx, sqlTxKey, &sqlTxScope{db: outer.db, tx: outer.tx, parent: headSQLScope(ctx)}))
	}
	conn, tx, err := m.begin(ctx)
	if err != nil {
		return fmt.Errorf("txmanager: begin: %w", err)
	}
	// The connection goes back to the pool only after the tx has let go of
	// it: Close blocks until then. release therefore stays false when a
	// driver panics inside Commit or Rollback, where Close would never
	// return and the panic would never reach the caller. This defer is
	// registered first so it runs after the rollback guard below.
	release := false
	defer func() {
		if release {
			_ = conn.Close()
		}
	}()
	committed, committing := false, false
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			release = !committing
			panic(p)
		}
		if !committed {
			_ = tx.Rollback()
		}
		release = true
	}()
	if ferr := fn(context.WithValue(ctx, sqlTxKey, &sqlTxScope{db: m.db, tx: tx, parent: headSQLScope(ctx)})); ferr != nil {
		// The deferred guard above rolls back on any non-committed exit, so
		// do NOT also roll back here — an explicit + deferred rollback is a
		// double Rollback (#2051, mirrors the pgx path).
		return ferr
	}
	committing = true
	cerr := tx.Commit()
	committing = false
	if cerr != nil {
		return fmt.Errorf("txmanager: commit: %w", cerr)
	}
	committed = true
	return nil
}

// sqlBeginMinAttempts is the least number of connections begin tries before
// it gives up on driver.ErrBadConn.
const sqlBeginMinAttempts = 3

// begin takes a connection from the pool under the caller's ctx (#5918) and
// opens a transaction on it with a detached context (#2568). On success the
// caller owns both and must close the connection only after the tx has
// ended: Close blocks while the tx holds it. On failure nothing is held.
//
// [sql.DB.BeginTx] retries driver.ErrBadConn across acquire and begin, and
// [sql.Conn.BeginTx] cannot, so the retry lives here. A caller cannot ask
// the pool for a new connection, so the bound covers every connection that
// was idle (and so possibly stale) at the first failure, plus a new one.
func (m *sqlTxManager) begin(ctx context.Context) (*sql.Conn, *sql.Tx, error) {
	limit := 0
	for attempt := 1; ; attempt++ {
		conn, err := m.db.Conn(ctx)
		if err != nil {
			return nil, nil, err
		}
		// ctx may have ended just as the wait did: open nothing for a caller
		// that has given up.
		if cerr := ctx.Err(); cerr != nil {
			_ = conn.Close()
			return nil, nil, cerr
		}
		tx, err := conn.BeginTx(context.Background(), m.opts)
		if err == nil {
			return conn, tx, nil
		}
		// A bad connection has already been discarded by database/sql, so
		// this Close is then a no-op.
		_ = conn.Close()
		if !errors.Is(err, driver.ErrBadConn) {
			return nil, nil, err
		}
		if limit == 0 {
			limit = max(sqlBeginMinAttempts, m.db.Stats().Idle+2)
		}
		if attempt >= limit {
			return nil, nil, err
		}
	}
}

// SQLTx returns the database/sql transaction scoped into ctx by a
// sqlTxManager, or (nil, false) when the caller is outside a
// WithTransaction. Generated MySQL/SQLite outbound adapters use this to
// run a write on the active tx when one exists and fall back to the
// bare *sql.DB pool otherwise — so single-write paths are unchanged.
//
// Typed-nil guard (#2052): a type assertion to *sql.Tx returns (nil, true)
// when the stored value is a typed-nil *sql.Tx. Generated adapters
// immediately use the returned tx pointer, so ok=true with a nil pointer
// causes a nil-dereference. The explicit nil check converts a typed nil into
// (nil, false).
//
// With managers over several databases composed in one call chain
// (#5457), SQLTx returns the tx of the innermost manager whose
// WithTransaction scope fn is running in, whichever database that is. A
// caller that holds the *sql.DB it writes to uses [SQLTxFor] instead, so a
// write never lands on another database's tx (#5916).
func SQLTx(ctx context.Context) (*sql.Tx, bool) {
	sc, ok := ctx.Value(sqlTxKey).(*sqlTxScope)
	if !ok || sc == nil || sc.tx == nil {
		return nil, false
	}
	return sc.tx, true
}

// SQLTxFor returns the database/sql transaction ctx carries for db: the
// innermost live tx begun by a sqlTxManager over that same *sql.DB value,
// even when a manager over another database opened a scope inside it. It
// returns (nil, false) for a nil db and when ctx carries no tx of db's,
// including when it carries only another database's tx; [SQLTx] tells those
// two cases apart. Ownership is pointer identity, so two handles opened on
// one physical database count as two databases (#5916).
func SQLTxFor(ctx context.Context, db *sql.DB) (*sql.Tx, bool) {
	if db == nil {
		return nil, false
	}
	sc := findSQLScope(ctx, db)
	if sc == nil {
		return nil, false
	}
	return sc.tx, true
}

// sqlTxScope is the value stored under sqlTxKey: a live tx tagged with
// the *sql.DB that owns it, chained to the enclosing scope so a nested
// manager can tell "my DB's tx" from "another DB's tx" (#5457).
type sqlTxScope struct {
	db     *sql.DB
	tx     *sql.Tx
	parent *sqlTxScope
}

func headSQLScope(ctx context.Context) *sqlTxScope {
	sc, _ := ctx.Value(sqlTxKey).(*sqlTxScope)
	return sc
}

// findSQLScope walks the scope chain on ctx for a live tx owned by db.
func findSQLScope(ctx context.Context, db *sql.DB) *sqlTxScope {
	for sc := headSQLScope(ctx); sc != nil; sc = sc.parent {
		if sc.db == db && sc.tx != nil {
			return sc
		}
	}
	return nil
}

// PgxTx is the minimal commit/rollback contract a pgx transaction must
// satisfy. pgx.Tx (returned by *pgxpool.Pool.Begin) satisfies it
// structurally — both methods take a context and return only an error —
// so this package never imports pgx. The transaction value itself is
// carried through the context as an opaque any; the generated
// PostgreSQL adapter type-asserts it back to the concrete pgx.Tx
// (which it already imports) to run Exec / Query / QueryRow on the
// active transaction. Keeping the rich pgx API out of this interface is
// deliberate: pgx.Tx.Exec returns the concrete pgconn.CommandTag
// (a struct, not an interface), so a fuller mirror here would not be
// structurally satisfiable without importing pgx.
type PgxTx interface {
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
}

// PgxBeginFunc opens a transaction on the generated project's pgx pool.
// It is a func, not a pool interface, on purpose: an interface method
// is invariant in its return type, so an interface declaring
// Begin(ctx) (PgxTx, error) can NEVER be satisfied structurally by
// *pgxpool.Pool whose Begin returns the concrete pgx.Tx — that mismatch
// is the bug this replaces. A func value sidesteps it: the generated
// project (which imports pgx) supplies
//
//	func(ctx context.Context) (txmanager.PgxTx, error) { return pgPool.Begin(ctx) }
//
// where `return pgPool.Begin(ctx)` is legal because pgx.Tx is
// assignable to PgxTx (assignment context allows interface
// satisfaction; only method-set matching is invariant). This keeps
// this package pgx-free — no go.mod dependency added to the hexago
// module; the driver lives only in the generated project's go.mod.
type PgxBeginFunc func(ctx context.Context) (PgxTx, error)

// postgresTxManager is the pgx-pool-backed TxManager. It speaks to pgx
// only through the local PgxBeginFunc / PgxTx contracts so the hexago
// module never depends on pgx — the generated project supplies the
// closure that calls the concrete *pgxpool.Pool.
type postgresTxManager struct {
	begin PgxBeginFunc
	// owner tags the transactions this manager begins and selects the ones it
	// joins: the manager itself, or the pool key of
	// NewPostgresTxManagerForPool (#5917). Always a comparable value.
	owner any
}

// NewPostgresTxManager returns a TxManager backed by a pgx pool. The
// pool is reached through the supplied PgxBeginFunc closure (which the
// generated project builds over its *pgxpool.Pool) so this package
// adds no pgx dependency to the hexago module. Begin → store the
// pgx.Tx in ctx → run fn(ctx) → Commit on nil → Rollback on error or
// panic (re-panicking after rollback). Panics with an actionable
// message when begin is nil.
//
// The returned manager owns the transactions it begins: a nested call on
// THIS manager value joins them, every other manager begins its own
// (#5917). Two managers over one pool therefore do not share a
// transaction; build both with [NewPostgresTxManagerForPool] when they
// should.
func NewPostgresTxManager(begin PgxBeginFunc) TxManager {
	if begin == nil {
		panic("txmanager: NewPostgresTxManager requires a non-nil begin func")
	}
	m := &postgresTxManager{begin: begin}
	m.owner = m
	return m
}

// NewPostgresTxManagerForPool is [NewPostgresTxManager] for managers that
// share one pool: every manager built with an equal (==) pool key joins the
// others' transactions, so a call on one nested in a call on another is one
// atomic transaction (#5917). Pass the *pgxpool.Pool the begin func opens
// its transactions on:
//
//	txmanager.NewPostgresTxManagerForPool(pool, func(ctx context.Context) (txmanager.PgxTx, error) {
//		return pool.Begin(ctx)
//	})
//
// The key is trusted, not checked: PgxBeginFunc values cannot be compared,
// so managers given one key over different pools would run each other's
// writes on the wrong database. Only the outermost manager's begin func
// runs, so its transaction options apply to the whole nested call chain. A
// manager built with [NewPostgresTxManager] shares with none of them.
// Panics with an actionable message when begin is nil, or when pool is nil
// (a nil pointer included) or not comparable.
func NewPostgresTxManagerForPool(pool any, begin PgxBeginFunc) TxManager {
	if begin == nil {
		panic("txmanager: NewPostgresTxManagerForPool requires a non-nil begin func")
	}
	v := reflect.ValueOf(pool)
	if !v.IsValid() || !v.Comparable() || (v.Kind() == reflect.Pointer && v.IsNil()) {
		panic("txmanager: NewPostgresTxManagerForPool requires a non-nil, comparable pool key (pass the *pgxpool.Pool)")
	}
	return &postgresTxManager{begin: begin, owner: pool}
}

// WithTransaction begins a pgx.Tx, scopes it into ctx, runs fn, and
// commits on a nil return. On a non-nil error it rolls back (the deferred
// guard handles rollback so the explicit fn-error arm does NOT also call
// Rollback — that would be a double Rollback, #2051) and returns the error
// unchanged. On a panic it rolls back and re-panics. Honors a pre-cancelled
// context by returning ctx.Err() before opening the transaction.
//
// Commit context (#2050). The commit is sent with context.Background() rather
// than the caller's ctx. Using the caller's ctx would let a request deadline
// race abort the commit round-trip on the network layer after the server has
// already applied the write durably — the caller then sees an error but the
// write is permanent (phantom write). A detached context for Commit isolates
// the commit from the caller's lifecycle. Note: a detached context has NO
// deadline — pgx only enforces a network deadline when the watched context is
// cancelled, so a stalled server could hold the commit until the OS TCP
// timeout. Bounding commit latency is the operator's responsibility via a
// PostgreSQL server-side statement_timeout (recommended) or by substituting
// context.WithTimeout(context.Background(), …) here if a client-side ceiling is
// preferred — at the cost of reintroducing the phantom-write window this guards.
//
// Nesting (participate-when-nested, #1745). If ctx already carries a
// pgx.Tx this manager may join (one it began itself, or one begun under
// the same pool key, see [NewPostgresTxManagerForPool]), this is a NESTED
// call: it runs fn on the existing transaction and returns fn's error
// unchanged — it does NOT begin, commit, or roll back. The outermost call
// owns begin/commit/rollback, so an inner participant's error (or panic)
// propagates up and rolls the WHOLE transaction back; there are no
// savepoints. This is what makes a hand-written endpoint composing several
// generated service calls (each of which wraps its body in
// WithTransaction) atomic.
//
// Another owner's transaction on ctx is NOT joined (#5917): this manager
// begins its own, which commits or rolls back by itself, so its commit
// stays even when the outer transaction later rolls back. The inner begin
// takes a second connection while the outer transaction holds its first,
// and a write inside it can block on rows the outer transaction has
// locked. [PgxTxFromContext] resolves to the innermost scope's transaction
// whichever pool it is on, so code that writes to one pool must run in
// that pool's own manager scope, not inside another pool's nested call.
func (m *postgresTxManager) WithTransaction(ctx context.Context, fn func(ctx context.Context) error) (err error) {
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	// Nested: a tx of this manager's owner is already in flight on ctx.
	// Participate in it rather than begin a second one. A tx of another
	// owner does not count (#5917): joining it would run this pool's writes
	// on the other pool's transaction.
	if outer := findPgxScope(ctx, m.owner); outer != nil {
		if headPgxScope(ctx) == outer {
			return fn(ctx)
		}
		// Another owner's scope is the innermost one; re-expose this owner's
		// tx as the innermost so PgxTxFromContext inside fn resolves to the
		// tx matching the manager that was called.
		return fn(context.WithValue(ctx, pgxTxKey, &pgxScope{owner: outer.owner, tx: outer.tx, parent: headPgxScope(ctx)}))
	}
	tx, err := m.begin(ctx)
	if err != nil {
		return fmt.Errorf("txmanager: begin: %w", err)
	}
	// Nil-tx guard (issue #2458). A PgxBeginFunc that returns (nil, nil)
	// — nil tx without an error — would fall through to the deferred
	// tx.Rollback / tx.Commit calls, triggering a nil-interface
	// dereference. Guard defensively so a misbehaving DI seam gets an
	// explicit error rather than a panic. The reflect-based typed-nil
	// check mirrors the PgxTxFromContext accessor (#2052).
	if tx == nil {
		return fmt.Errorf("txmanager: begin returned nil tx without error")
	}
	{
		v := reflect.ValueOf(tx)
		if v.Kind() == reflect.Pointer && v.IsNil() {
			return fmt.Errorf("txmanager: begin returned typed-nil tx without error")
		}
	}
	committed := false
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback(context.Background())
			panic(p)
		}
		if !committed {
			// Covers both the fn-error path and the commit-error path.
			// No explicit Rollback call in the fn-error arm below so that
			// Rollback is invoked exactly once (#2051).
			_ = tx.Rollback(context.Background())
		}
	}()
	if ferr := fn(context.WithValue(ctx, pgxTxKey, &pgxScope{owner: m.owner, tx: tx, parent: headPgxScope(ctx)})); ferr != nil {
		// Do NOT call tx.Rollback here — the deferred guard above will
		// roll back because committed==false.  A second Rollback call
		// is a double round-trip and may surface a protocol error (#2051).
		return ferr
	}
	// Use context.Background() for Commit to prevent a cancelled caller
	// context from aborting a commit that is already in flight on the
	// server — which would leave the write applied but the caller seeing
	// an error (phantom write, #2050).
	if cerr := tx.Commit(context.Background()); cerr != nil {
		return fmt.Errorf("txmanager: commit: %w", cerr)
	}
	committed = true
	return nil
}

// PgxTxFromContext returns the pgx transaction scoped into ctx by a
// postgresTxManager as the opaque PgxTx contract, or (nil, false) when
// the caller is outside a WithTransaction. Generated PostgreSQL
// outbound adapters call this and type-assert the result to the
// concrete pgx.Tx (which they already import) to run a write on the
// active tx; when ok is false they fall back to the bare *pgxpool.Pool
// — so single-write paths are unchanged and byte-stable.
//
// With managers over several pools composed in one call chain, it returns
// the tx of the innermost manager whose WithTransaction scope fn is running
// in, whichever pool that is (#5917). There is no per-pool lookup (no pgx
// counterpart of [SQLTxFor]).
//
// Typed-nil guard (#2052): a type assertion against an interface (PgxTx)
// returns (non-nil-interface, true) when the stored value is a typed nil
// (e.g. (*pgx.Tx)(nil) stored as PgxTx). Generated adapters that call this
// accessor do tx.Exec(...) immediately after the ok check, so ok=true
// with a nil underlying pointer causes a nil-dereference.
//
// A plain `tx == nil` comparison does NOT detect a typed nil interface value
// (an interface is only nil when BOTH its type and value parts are nil). We
// use reflect to inspect the underlying pointer: if the concrete value is a
// nil pointer, we return (nil, false) so adapters fall back to the bare pool.
func PgxTxFromContext(ctx context.Context) (PgxTx, bool) {
	sc := headPgxScope(ctx)
	if sc == nil || sc.tx == nil {
		return nil, false
	}
	// Guard against a typed nil (interface with non-nil type but nil pointer).
	v := reflect.ValueOf(sc.tx)
	if v.Kind() == reflect.Pointer && v.IsNil() {
		return nil, false
	}
	return sc.tx, true
}

// pgxScope is the value stored under pgxTxKey: a live tx tagged with its
// owner, chained to the enclosing scope so a nested manager can tell "my
// tx" from "another owner's tx" (#5917). It mirrors sqlTxScope.
type pgxScope struct {
	owner  any
	tx     PgxTx
	parent *pgxScope
}

func headPgxScope(ctx context.Context) *pgxScope {
	sc, _ := ctx.Value(pgxTxKey).(*pgxScope)
	return sc
}

// findPgxScope walks the scope chain on ctx for a live tx of owner. Every
// stored owner is comparable (the constructors see to it), so == cannot
// panic.
func findPgxScope(ctx context.Context, owner any) *pgxScope {
	for sc := headPgxScope(ctx); sc != nil; sc = sc.parent {
		if sc.owner == owner && sc.tx != nil {
			return sc
		}
	}
	return nil
}

// MongoTxRunner runs fn inside a MongoDB multi-document transaction.
//
// It is a func, not an interface, for the same return-type-invariance
// reason as [PgxBeginFunc]: the generated project (which imports
// go.mongodb.org/mongo-driver) supplies a closure that does
// client.StartSession → session.WithTransaction(callback) → commit on a
// nil callback error / abort on a non-nil error or a panic, with the
// session lifecycle owned by a deferred EndSession. The closure passes
// the session-bound context to fn so collection operations join the
// transaction. Keeping this a closure means the hexago module never
// imports the mongo driver — the driver lives only in the generated
// project's go.mod (mirrors the pgx-free [PgxBeginFunc] discipline).
//
// The runner MUST treat a non-nil fn error as "abort" and re-propagate
// it unchanged, and MUST let a panic from fn unwind (the deferred
// EndSession aborts the still-uncommitted transaction) — these are the
// commit/abort/panic semantics the generated callers and the
// [TxManager] contract rely on.
type MongoTxRunner func(ctx context.Context, fn func(ctx context.Context) error) error

// mongoTxManager is the Mongo-replica-set-backed TxManager. It speaks
// to the mongo driver only through the local [MongoTxRunner] contract
// so the hexago module never depends on the driver.
type mongoTxManager struct {
	run MongoTxRunner
}

// NewMongoTxManager returns a [TxManager] backed by a MongoDB
// multi-document transaction, driven through the supplied
// [MongoTxRunner] closure (which the generated project builds over its
// *mongo.Client). It honors a pre-cancelled context by returning
// ctx.Err() before opening a session (matching the Noop and SQL/pgx
// managers), then delegates commit/abort/panic-abort to the runner's
// session.WithTransaction. Panics with an actionable message when run
// is nil.
//
// NOTE: Mongo multi-document transactions require a replica-set
// deployment; a single-node Mongo has no transactions and such
// projects keep [NewNoop]. Generated-project wiring ships by default
// (`hexago init --database mongodb` emits the MongoTxRunner closure and
// calls NewMongoTxManager in main.go) — this is NOT gated on an unlock
// signal. A known residual: there is no general (non-sequence,
// multi-collection) live-replica-set rollback proof. On single-node
// Mongo use [NewNoop]: writes then commit one by one and a failure
// part-way has to be reconciled by the application.
func NewMongoTxManager(run MongoTxRunner) TxManager {
	if run == nil {
		panic("txmanager: NewMongoTxManager requires a non-nil runner func")
	}
	return &mongoTxManager{run: run}
}

// WithTransaction returns ctx.Err() if ctx is already cancelled;
// otherwise it invokes the runner, scoping a marker into the
// session-bound context so [MongoSessionActive] reports true to
// generated adapters running inside fn. Commit-on-nil / abort-on-error
// are owned by the runner's session.WithTransaction + deferred
// EndSession; the fn error is returned unchanged so the runner aborts.
//
// Panic contract. A panic from fn propagates through the runner's own
// deferred EndSession (which aborts the still-uncommitted Mongo session)
// before reaching upstream recover middleware. The session-abort
// guarantee is provided entirely by the runner's deferred EndSession —
// unlike sqlTxManager and postgresTxManager, where the framework's own
// defer-Rollback is load-bearing, here the framework has no resource of
// its own to release. A no-op recover-then-re-panic at this layer is
// functionally inert w.r.t. unwinding order (#2924) and is therefore
// absent. The MongoTxRunner contract ([MongoTxRunner]) mandates that the
// runner lets fn panics unwind through its deferred EndSession, so the
// Mongo session is never leaked and the panic still reaches the caller.
//
// Nesting (participate-when-nested, #1745). If ctx already carries a
// mongo session scoped by a mongoTxManager (detected via
// MongoSessionActive), this is a NESTED call: it runs fn(ctx) directly
// on the existing session-bound context and returns fn's error
// unchanged — it does NOT open a second session or invoke the runner
// (a fresh session.WithTransaction would commit/abort independently of
// the outer one). The outermost call owns the session lifecycle and
// commit/abort, so an inner participant's error (or panic) propagates
// up and aborts the WHOLE transaction; there are no savepoints. This is
// what makes a hand-written endpoint composing several generated
// service calls (each of which wraps its body in WithTransaction)
// atomic.
func (m *mongoTxManager) WithTransaction(ctx context.Context, fn func(ctx context.Context) error) error {
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	// Nested: a session of this manager's kind is already in flight on
	// ctx. Participate in it rather than open a second, independent one.
	if MongoSessionActive(ctx) {
		return fn(ctx)
	}
	return m.run(ctx, func(sessCtx context.Context) error {
		return fn(context.WithValue(sessCtx, mongoTxKey, struct{}{}))
	})
}

// MongoSessionActive reports whether ctx is inside a mongoTxManager
// transaction. Generated MongoDB outbound adapters call this to choose
// between the transactional path (use ctx, which carries the mongo
// session, so the write joins the active transaction) and the
// bare-collection path — the same byte-stable single-write discipline
// the SQL/pgx adapters use via [SQLTx] / [PgxTxFromContext].
func MongoSessionActive(ctx context.Context) bool {
	return ctx.Value(mongoTxKey) != nil
}
