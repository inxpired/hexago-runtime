package outbox_test

// store_sqlite_fake_test.go — in-repo behavioral tests for SQLiteStore
// against a SEMANTIC fake database/sql driver: the fake implements the
// meaning of exactly the statements the store issues (CREATE TABLE, the
// lease_token and origin column probes and ADD COLUMNs, upsert INSERT (plain
// and origin-scoped), claim UPDATE…RETURNING (plain and origin-scoped), the
// lease-scoped DELETE and requeue UPDATE) over a
// shared in-memory table — including a pre-#5439 table that lacks the
// lease_token column, on which any statement naming it fails as on a real
// engine — and *sql.Tx buffering with
// commit-applies / rollback-discards — so the full outboxtest contract
// suite (ambient-tx atomicity included, via a real txmanager over the
// fake) runs here without any driver dependency. The live-dialect proof
// (real SQLite parsing the real SQL) is the HEXAGO_REPO-gated e2e in
// the code generator's own test suite.

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/outbox"
	"github.com/inxpired/hexago-runtime/outbox/outboxtest"
	"github.com/inxpired/hexago-runtime/txmanager"
)

// fakeRow mirrors one outbox table row.
type fakeRow struct {
	id, subject  string
	payload      []byte
	headers      []byte
	createdMicro int64
	attempts     int64
	leasedUntil  int64
	leaseToken   string
	origin       string // "" unless an origin-scoped store inserted the row
}

// fakeSQLite is the shared table + fault-injection knobs. All conns of
// one fake DB share it, like pool conns share one database.
type fakeSQLite struct {
	mu   sync.Mutex
	rows map[string]*fakeRow

	// tableExists / hasLeaseToken model the table's DDL state: a
	// legacy (pre-#5439) table exists without the lease_token column.
	tableExists   bool
	hasLeaseToken bool
	alterExecs    int
	// alterRaceAdds makes the ADD COLUMN fail as if a concurrently
	// booting replica added the column first.
	alterRaceAdds bool

	// hasOrigin models the origin column, which exists only after an
	// origin-scoped store's EnsureSchema added it (the CREATE TABLE an
	// unscoped store runs never names it). originAlterExecs counts those
	// ADD COLUMNs; originAlterRaceAdds is alterRaceAdds for the origin
	// column; forbidOrigin makes ANY statement naming origin fail, which
	// proves an unscoped store issues no origin SQL at all (zero SQL change).
	hasOrigin           bool
	originAlterExecs    int
	originAlterRaceAdds bool
	forbidOrigin        bool

	schemaExecs int
	txExecs     int // INSERTs run through an open *sql.Tx
	poolExecs   int // INSERTs run outside any transaction

	// upsertErrAfterRow makes the INSERT … RETURNING result fail after its
	// row, as a statement that cannot commit does.
	upsertErrAfterRow bool

	failExecContains  string // ExecContext on a query containing this errors
	failQueryContains string // QueryContext on a query containing this errors
	rowErrAfterFirst  bool   // claim result set errors after the first row
	corruptCreatedAt  bool   // claim returns a string where created_at belongs
}

var errFakeInjected = errors.New("fake sqlite: injected failure")

// errNoOrigin is what a real engine answers to a statement naming the
// origin column on a table no origin-scoped store has upgraded.
var errNoOrigin = errors.New("fake sqlite: no such column: origin")

// errOriginForbidden marks a statement that named origin on a fake that
// forbids it (see fakeSQLite.forbidOrigin).
var errOriginForbidden = errors.New("fake sqlite: statement names the origin column but the store is unscoped")

// checkOrigin vets a statement that names the origin column: forbidden
// outright when forbidOrigin is set, and a missing-column error until the
// column was added. Caller holds f.mu.
func (f *fakeSQLite) checkOrigin(query string) error {
	if !strings.Contains(query, "origin") {
		return nil
	}
	if f.forbidOrigin {
		return errOriginForbidden
	}
	if !f.hasOrigin && !strings.HasPrefix(query, "ALTER TABLE outbox ADD COLUMN origin") &&
		!strings.Contains(query, "pragma_table_info") {
		return errNoOrigin
	}
	return nil
}

// newFakeSQLite models a database whose outbox table (once created) has
// the current schema; legacy tests flip hasLeaseToken off explicitly.
func newFakeSQLite() *fakeSQLite {
	return &fakeSQLite{rows: map[string]*fakeRow{}, hasLeaseToken: true}
}

func (f *fakeSQLite) openDB(t *testing.T) *sql.DB {
	t.Helper()
	db := sql.OpenDB(fakeConnector{f: f})
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// fakeRowFromArgs builds the row the store's INSERT writes.
func fakeRowFromArgs(args []driver.NamedValue) *fakeRow {
	r := &fakeRow{
		id:           args[0].Value.(string),
		subject:      args[1].Value.(string),
		createdMicro: args[4].Value.(int64),
		attempts:     args[5].Value.(int64),
	}
	if b, ok := args[2].Value.([]byte); ok {
		r.payload = append([]byte(nil), b...)
	}
	if b, ok := args[3].Value.([]byte); ok {
		r.headers = append([]byte(nil), b...)
	}
	if len(args) > 6 {
		r.origin = args[6].Value.(string) // the scoped INSERT's seventh arg
	}
	return r
}

// applyInsert commits the store's INSERT: an existing row is left as it is
// (the ON CONFLICT update changes no value).
func (f *fakeSQLite) applyInsert(args []driver.NamedValue) {
	r := fakeRowFromArgs(args)
	if _, ok := f.rows[r.id]; !ok {
		f.rows[r.id] = r
	}
}

// upsert runs the store's INSERT … RETURNING on c and returns the row the
// statement hands back: the one already committed or buffered in c's
// transaction under the ID, else the new one. Caller holds f.mu.
func (c *fakeConn) upsert(args []driver.NamedValue) *fakeRow {
	f := c.f
	r := fakeRowFromArgs(args)
	if c.tx == nil {
		f.poolExecs++
		f.applyInsert(args)
		return f.rows[r.id]
	}
	f.txExecs++
	if have, ok := f.rows[r.id]; ok {
		return have
	}
	for _, buffered := range c.tx.inserts {
		if buffered[0].Value.(string) == r.id {
			return fakeRowFromArgs(buffered)
		}
	}
	c.tx.inserts = append(c.tx.inserts, args)
	return r
}

// errNoLeaseToken is what a real engine answers to a statement naming the
// lease_token column on a pre-#5439 table EnsureSchema has not upgraded.
var errNoLeaseToken = errors.New("fake sqlite: no such column: lease_token")

type fakeConnector struct{ f *fakeSQLite }

func (c fakeConnector) Connect(context.Context) (driver.Conn, error) { return &fakeConn{f: c.f}, nil }
func (c fakeConnector) Driver() driver.Driver                        { return nil }

// fakeConn implements ExecerContext + QueryerContext (so database/sql
// never calls Prepare for our statements) and ConnBeginTx for the
// ambient-transaction buffering.
type fakeConn struct {
	f  *fakeSQLite
	tx *fakeTx
}

func (c *fakeConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("fake sqlite: Prepare not supported")
}
func (c *fakeConn) Close() error { return nil }
func (c *fakeConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *fakeConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	c.tx = &fakeTx{c: c}
	return c.tx, nil
}

type fakeTx struct {
	c       *fakeConn
	inserts [][]driver.NamedValue
}

func (t *fakeTx) Commit() error {
	f := t.c.f
	f.mu.Lock()
	for _, args := range t.inserts {
		f.applyInsert(args)
	}
	f.mu.Unlock()
	t.c.tx = nil
	return nil
}

func (t *fakeTx) Rollback() error {
	t.c.tx = nil
	return nil
}

func (c *fakeConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failExecContains != "" && strings.Contains(query, f.failExecContains) {
		return nil, errFakeInjected
	}
	if err := f.checkOrigin(query); err != nil {
		return nil, err
	}
	switch {
	case strings.HasPrefix(query, "ALTER TABLE outbox ADD COLUMN origin TEXT NOT NULL DEFAULT ''"):
		f.originAlterExecs++
		if f.originAlterRaceAdds {
			f.hasOrigin = true
			return nil, errors.New("fake sqlite: duplicate column name: origin")
		}
		if f.hasOrigin {
			return nil, errors.New("fake sqlite: duplicate column name: origin")
		}
		f.hasOrigin = true
		for _, r := range f.rows {
			r.origin = "" // the column DEFAULT
		}
		return driver.RowsAffected(0), nil
	case strings.HasPrefix(query, "CREATE TABLE IF NOT EXISTS outbox"):
		f.schemaExecs++
		if !f.tableExists {
			f.tableExists = true
			f.hasLeaseToken = strings.Contains(query, "lease_token")
		}
		return driver.RowsAffected(0), nil
	case strings.HasPrefix(query, "ALTER TABLE outbox ADD COLUMN lease_token TEXT NOT NULL DEFAULT ''"):
		f.alterExecs++
		if f.alterRaceAdds {
			f.hasLeaseToken = true
			return nil, errors.New("fake sqlite: duplicate column name: lease_token")
		}
		if f.hasLeaseToken {
			return nil, errors.New("fake sqlite: duplicate column name: lease_token")
		}
		f.hasLeaseToken = true
		for _, r := range f.rows {
			r.leaseToken = "" // the column DEFAULT
		}
		return driver.RowsAffected(0), nil
	case strings.HasPrefix(query, "DELETE FROM outbox WHERE lease_token = ? AND id IN"):
		if !f.hasLeaseToken {
			return nil, errNoLeaseToken
		}
		token := args[0].Value.(string)
		var n int64
		for _, a := range args[1:] {
			if r, ok := f.rows[a.Value.(string)]; ok && r.leaseToken == token {
				delete(f.rows, r.id)
				n++
			}
		}
		return driver.RowsAffected(n), nil
	case strings.HasPrefix(query, "UPDATE outbox SET leased_until = 0, lease_token = '' WHERE lease_token = ? AND id IN"):
		// Release (#5442): clear the lease, keep Attempts.
		if !f.hasLeaseToken {
			return nil, errNoLeaseToken
		}
		token := args[0].Value.(string)
		var n int64
		for _, a := range args[1:] {
			if r, ok := f.rows[a.Value.(string)]; ok && r.leaseToken == token {
				r.leasedUntil = 0
				r.leaseToken = ""
				n++
			}
		}
		return driver.RowsAffected(n), nil
	case strings.HasPrefix(query, "UPDATE outbox SET leased_until = ?, lease_token = '', attempts = attempts + 1 WHERE lease_token = ? AND id IN"):
		if !f.hasLeaseToken {
			return nil, errNoLeaseToken
		}
		// Args: next-attempt leased_until (0 = now), token, ids (#5440).
		retryAt := args[0].Value.(int64)
		token := args[1].Value.(string)
		var n int64
		for _, a := range args[2:] {
			if r, ok := f.rows[a.Value.(string)]; ok && r.leaseToken == token {
				r.leasedUntil = retryAt
				r.leaseToken = ""
				r.attempts++
				n++
			}
		}
		return driver.RowsAffected(n), nil
	case strings.HasPrefix(query, "UPDATE outbox SET attempts = 0, leased_until = 0, lease_token = '' WHERE attempts >= ? AND (lease_token = '' OR leased_until <= ?) AND id IN"):
		// Unpark (#5593, B19): args are [parkAfter, now, ids...]; a row
		// holding a live lease is left alone.
		park := args[0].Value.(int64)
		now := args[1].Value.(int64)
		var n int64
		for _, a := range args[2:] {
			if r, ok := f.rows[a.Value.(string)]; ok && r.attempts >= park && (r.leaseToken == "" || r.leasedUntil <= now) {
				r.attempts = 0
				r.leasedUntil = 0
				r.leaseToken = ""
				n++
			}
		}
		return driver.RowsAffected(n), nil
	default:
		return nil, errors.New("fake sqlite: unexpected exec: " + query)
	}
}

func (c *fakeConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failQueryContains != "" && strings.Contains(query, f.failQueryContains) {
		return nil, errFakeInjected
	}
	if err := f.checkOrigin(query); err != nil {
		return nil, err
	}
	if strings.HasPrefix(query, "INSERT INTO outbox") {
		if !strings.HasSuffix(query, "ON CONFLICT(id) DO UPDATE SET subject = outbox.subject\nRETURNING subject, payload, headers") {
			return nil, errors.New("fake sqlite: unexpected insert: " + query)
		}
		r := c.upsert(args)
		return &fakeRows{
			cols:          []string{"subject", "payload", "headers"},
			data:          [][]driver.Value{{r.subject, r.payload, r.headers}},
			errAfterFirst: f.upsertErrAfterRow,
		}, nil
	}
	if query == "SELECT COUNT(*) FROM pragma_table_info('outbox') WHERE name = 'origin'" {
		var n int64
		if f.hasOrigin {
			n = 1
		}
		return &fakeRows{cols: []string{"COUNT(*)"}, data: [][]driver.Value{{n}}}, nil
	}
	if query == "SELECT COUNT(*) FROM outbox WHERE attempts >= ? AND origin IN (?, '')" {
		// Scoped ParkedCount: args are [parkAfter, origin].
		park := args[0].Value.(int64)
		origin := args[1].Value.(string)
		var n int64
		for _, r := range f.rows {
			if r.attempts >= park && (r.origin == "" || r.origin == origin) {
				n++
			}
		}
		return &fakeRows{cols: []string{"COUNT(*)"}, data: [][]driver.Value{{n}}}, nil
	}
	if query == "SELECT COUNT(*) FROM pragma_table_info('outbox') WHERE name = 'lease_token'" {
		var n int64
		if f.hasLeaseToken {
			n = 1
		}
		return &fakeRows{cols: []string{"COUNT(*)"}, data: [][]driver.Value{{n}}}, nil
	}
	if query == "SELECT COUNT(*) FROM outbox WHERE attempts >= ?" {
		// ParkedCount (#5593): args are [parkAfter].
		park := args[0].Value.(int64)
		var n int64
		for _, r := range f.rows {
			if r.attempts >= park {
				n++
			}
		}
		return &fakeRows{cols: []string{"COUNT(*)"}, data: [][]driver.Value{{n}}}, nil
	}
	if !strings.HasPrefix(query, "UPDATE outbox SET leased_until = ?, lease_token = ?") {
		return nil, errors.New("fake sqlite: unexpected query: " + query)
	}
	if !f.hasLeaseToken {
		return nil, errNoLeaseToken
	}
	// Claim semantics: args are [until, token, now, park, park, limit], or
	// for the origin-scoped statement [until, token, now, park, park, origin,
	// limit] (own-or-legacy rows only, seven RETURNING columns).
	until := args[0].Value.(int64)
	token := args[1].Value.(string)
	now := args[2].Value.(int64)
	park := args[3].Value.(int64)
	scoped := strings.Contains(query, "origin IN")
	var limit int
	origin := ""
	if scoped {
		origin = args[5].Value.(string)
		limit = int(args[6].Value.(int64))
	} else {
		limit = int(args[5].Value.(int64))
	}

	var claimable []*fakeRow
	for _, r := range f.rows {
		if r.leasedUntil > now {
			continue
		}
		if scoped && r.origin != "" && r.origin != origin {
			continue // another binary's record
		}
		if park > 0 && r.attempts >= park {
			continue
		}
		claimable = append(claimable, r)
	}
	sort.Slice(claimable, func(i, j int) bool { return claimable[i].id < claimable[j].id })
	if len(claimable) > limit {
		claimable = claimable[:limit]
	}
	out := make([][]driver.Value, 0, len(claimable))
	for _, r := range claimable {
		r.leasedUntil = until
		r.leaseToken = token
		created := driver.Value(r.createdMicro)
		if f.corruptCreatedAt {
			created = "not-a-number"
		}
		row := []driver.Value{r.id, r.subject, r.payload, r.headers, created, r.attempts}
		if scoped {
			row = append(row, r.origin)
		}
		out = append(out, row)
	}
	// Return rows in REVERSE id order: RETURNING order is unspecified in
	// real SQLite, and the store contract requires ascending — so this
	// deliberately exercises the store's own Go-side sort.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return &fakeRows{data: out, errAfterFirst: f.rowErrAfterFirst, withOrigin: scoped}, nil
}

type fakeRows struct {
	cols          []string // nil = the claim's RETURNING columns
	data          [][]driver.Value
	i             int
	errAfterFirst bool
	withOrigin    bool // the origin-scoped claim's seventh column
}

func (r *fakeRows) Columns() []string {
	if r.cols != nil {
		return r.cols
	}
	cols := []string{"id", "subject", "payload", "headers", "created_at", "attempts"}
	if r.withOrigin {
		cols = append(cols, "origin")
	}
	return cols
}
func (r *fakeRows) Close() error { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if r.errAfterFirst && r.i == 1 {
		return errFakeInjected
	}
	if r.i >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.i])
	r.i++
	return nil
}

// sqliteFakeHarness wires the contract suite to SQLiteStore instances
// over fresh fake databases, remembering each store's DB so WithTx can
// open a real txmanager transaction on the same database.
type sqliteFakeHarness struct {
	mu  sync.Mutex
	dbs map[outbox.Store]*sql.DB
	// forbidOrigin makes every fake DB the harness opens reject any
	// statement naming the origin column (proves unscoped = zero SQL change).
	forbidOrigin bool
}

func (h *sqliteFakeHarness) newStore(t *testing.T, ttl time.Duration, opts ...outbox.StoreOption) outbox.Store {
	t.Helper()
	f := newFakeSQLite()
	f.forbidOrigin = h.forbidOrigin
	db := f.openDB(t)
	s := outbox.NewSQLiteStore(db, append([]outbox.StoreOption{outbox.WithStoreLeaseTTL(ttl)}, opts...)...)
	if err := s.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	h.mu.Lock()
	h.dbs[s] = db
	h.mu.Unlock()
	return s
}

// newScopedStores opens ONE fake database and builds the origin teeth's three
// stores over it: scoped A, scoped B and an unscoped one (which writes legacy
// rows). Each runs EnsureSchema, as a booting binary would.
func (h *sqliteFakeHarness) newScopedStores(t *testing.T, ttl time.Duration, parkAfter int, originA, originB string) (outbox.Store, outbox.Store, outbox.Store) {
	t.Helper()
	db := newFakeSQLite().openDB(t)
	build := func(origin string) outbox.Store {
		opts := []outbox.StoreOption{outbox.WithStoreLeaseTTL(ttl)}
		if parkAfter > 0 {
			opts = append(opts, outbox.WithStoreParkAfter(parkAfter))
		}
		if origin != "" {
			opts = append(opts, outbox.WithStoreOrigin(origin))
		}
		s := outbox.NewSQLiteStore(db, opts...)
		if err := s.EnsureSchema(context.Background()); err != nil {
			t.Fatalf("EnsureSchema (origin %q): %v", origin, err)
		}
		h.mu.Lock()
		h.dbs[s] = db
		h.mu.Unlock()
		return s
	}
	return build(originA), build(originB), build("")
}

// TestSQLiteStore_ContractAgainstFakeDriver runs the full exported
// store-contract suite (the same one the live e2e runs against real
// SQLite) with the ambient transaction supplied by a REAL
// txmanager.NewSQLiteTxManager over the fake driver — proving the
// enqueue genuinely routes through the *sql.Tx (rollback discards it)
// rather than the pool.
func TestSQLiteStore_ContractAgainstFakeDriver(t *testing.T) {
	h := &sqliteFakeHarness{dbs: map[outbox.Store]*sql.DB{}}
	// A second database, for the #5916 ownership teeth.
	foreign := newFakeSQLite().openDB(t)
	outboxtest.Run(t, outboxtest.Harness{
		NewStore: func(t *testing.T, ttl time.Duration) outbox.Store {
			return h.newStore(t, ttl)
		},
		WithTx: func(ctx context.Context, s outbox.Store, fn func(ctx context.Context) error) error {
			h.mu.Lock()
			db := h.dbs[s]
			h.mu.Unlock()
			return txmanager.NewSQLiteTxManager(db).WithTransaction(ctx, fn)
		},
		NewParkingStore: func(t *testing.T, ttl time.Duration, parkAfter int) outbox.Store {
			return h.newStore(t, ttl, outbox.WithStoreParkAfter(parkAfter))
		},
		NewScopedStores: h.newScopedStores,
		RequireScoped:   true,
		WithForeignTx: func(ctx context.Context, _ outbox.Store, fn func(ctx context.Context) error) error {
			return txmanager.NewSQLiteTxManager(foreign).WithTransaction(ctx, fn)
		},
	})
}

// TestSQLiteStore_UnscopedStoreIssuesNoOriginSQL is the mechanical proof of
// "a project that only bumps hexago behaves exactly as today": the whole
// contract suite, on UNSCOPED stores over fakes that fail any statement
// naming the origin column (EnsureSchema, INSERT, claim, scan and
// ParkedCount included).
func TestSQLiteStore_UnscopedStoreIssuesNoOriginSQL(t *testing.T) {
	h := &sqliteFakeHarness{dbs: map[outbox.Store]*sql.DB{}, forbidOrigin: true}
	outboxtest.Run(t, outboxtest.Harness{
		NewStore: func(t *testing.T, ttl time.Duration) outbox.Store {
			return h.newStore(t, ttl)
		},
		WithTx: func(ctx context.Context, s outbox.Store, fn func(ctx context.Context) error) error {
			h.mu.Lock()
			db := h.dbs[s]
			h.mu.Unlock()
			return txmanager.NewSQLiteTxManager(db).WithTransaction(ctx, fn)
		},
		NewParkingStore: func(t *testing.T, ttl time.Duration, parkAfter int) outbox.Store {
			return h.newStore(t, ttl, outbox.WithStoreParkAfter(parkAfter))
		},
	})
}

// TestSQLiteStore_EnqueueRoutesThroughAmbientTx pins the routing choice
// itself: inside a txmanager transaction the INSERT goes through the
// *sql.Tx (buffered by the fake), outside it goes through the pool.
func TestSQLiteStore_EnqueueRoutesThroughAmbientTx(t *testing.T) {
	f := newFakeSQLite()
	db := f.openDB(t)
	s := outbox.NewSQLiteStore(db)
	ctx := context.Background()

	if err := s.Enqueue(ctx, outbox.Record{ID: "pool-1", Subject: "e", CreatedAt: time.Now()}); err != nil {
		t.Fatalf("pool Enqueue: %v", err)
	}
	err := txmanager.NewSQLiteTxManager(db).WithTransaction(ctx, func(ctx context.Context) error {
		return s.Enqueue(ctx, outbox.Record{ID: "tx-1", Subject: "e", CreatedAt: time.Now()})
	})
	if err != nil {
		t.Fatalf("tx Enqueue: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.poolExecs != 1 || f.txExecs != 1 {
		t.Fatalf("exec routing: pool=%d tx=%d, want 1 and 1", f.poolExecs, f.txExecs)
	}
	if _, ok := f.rows["tx-1"]; !ok {
		t.Fatal("committed tx enqueue never applied")
	}
}

// TestSQLiteStore_NilDBPanicsActionably mirrors the txmanager loud-boot
// discipline: a nil pool is a wiring bug that must fail at construction.
func TestSQLiteStore_NilDBPanicsActionably(t *testing.T) {
	defer func() {
		p := recover()
		if p == nil {
			t.Fatal("NewSQLiteStore(nil) did not panic")
			return
		}
		if msg, ok := p.(string); !ok || !strings.Contains(msg, "non-nil *sql.DB") {
			t.Fatalf("panic message %v not actionable", p)
		}
	}()
	outbox.NewSQLiteStore(nil)
}

// TestSQLiteStore_ErrorPathsWrapAndSurface fault-injects each statement
// and asserts the store surfaces (never swallows) the driver error with
// an operation-identifying wrap.
func TestSQLiteStore_ErrorPathsWrapAndSurface(t *testing.T) {
	ctx := context.Background()
	newStore := func(t *testing.T) (*fakeSQLite, outbox.Store) {
		f := newFakeSQLite()
		return f, outbox.NewSQLiteStore(f.openDB(t))
	}
	seed := func(t *testing.T, s outbox.Store) {
		t.Helper()
		if err := s.Enqueue(ctx, outbox.Record{ID: "r1", Subject: "e", CreatedAt: time.Now()}); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	t.Run("EnsureSchema", func(t *testing.T) {
		f, s := newStore(t)
		f.failExecContains = "CREATE TABLE"
		err := s.(*outbox.SQLiteStore).EnsureSchema(ctx)
		if !errors.Is(err, errFakeInjected) || !strings.Contains(err.Error(), "ensure schema") {
			t.Fatalf("EnsureSchema error = %v", err)
		}
	})
	t.Run("Enqueue", func(t *testing.T) {
		f, s := newStore(t)
		f.failQueryContains = "INSERT INTO outbox"
		err := s.Enqueue(ctx, outbox.Record{ID: "r1", CreatedAt: time.Now()})
		if !errors.Is(err, errFakeInjected) || !strings.Contains(err.Error(), "enqueue r1") {
			t.Fatalf("Enqueue error = %v", err)
		}
	})
	t.Run("ClaimQuery", func(t *testing.T) {
		f, s := newStore(t)
		f.failQueryContains = "UPDATE outbox SET leased_until = ?"
		if _, err := s.Claim(ctx, 1); !errors.Is(err, errFakeInjected) || !strings.Contains(err.Error(), "claim") {
			t.Fatalf("Claim error = %v", err)
		}
	})
	t.Run("ClaimScan", func(t *testing.T) {
		f, s := newStore(t)
		seed(t, s)
		f.corruptCreatedAt = true
		if _, err := s.Claim(ctx, 1); err == nil || !strings.Contains(err.Error(), "claim scan") {
			t.Fatalf("Claim scan error = %v", err)
		}
	})
	t.Run("ClaimRowsErr", func(t *testing.T) {
		f, s := newStore(t)
		seed(t, s)
		if err := s.Enqueue(ctx, outbox.Record{ID: "r2", Subject: "e", CreatedAt: time.Now()}); err != nil {
			t.Fatalf("seed r2: %v", err)
		}
		f.rowErrAfterFirst = true
		if _, err := s.Claim(ctx, 2); !errors.Is(err, errFakeInjected) || !strings.Contains(err.Error(), "claim rows") {
			t.Fatalf("Claim rows error = %v", err)
		}
	})
	t.Run("ClaimBadHeaders", func(t *testing.T) {
		f, s := newStore(t)
		f.mu.Lock()
		f.rows["bad"] = &fakeRow{id: "bad", subject: "e", headers: []byte("{not json")}
		f.mu.Unlock()
		if _, err := s.Claim(ctx, 1); err == nil || !strings.Contains(err.Error(), "decode headers") {
			t.Fatalf("Claim bad-headers error = %v", err)
		}
	})
	t.Run("MarkDelivered", func(t *testing.T) {
		f, s := newStore(t)
		f.failExecContains = "DELETE FROM outbox"
		if err := s.MarkDelivered(ctx, "tok", []string{"r1"}); !errors.Is(err, errFakeInjected) || !strings.Contains(err.Error(), "mark delivered") {
			t.Fatalf("MarkDelivered error = %v", err)
		}
	})
	t.Run("Requeue", func(t *testing.T) {
		f, s := newStore(t)
		f.failExecContains = "attempts = attempts + 1"
		if err := s.Requeue(ctx, "tok", []string{"r1"}, 0); !errors.Is(err, errFakeInjected) || !strings.Contains(err.Error(), "requeue") {
			t.Fatalf("Requeue error = %v", err)
		}
	})
	t.Run("Release", func(t *testing.T) {
		f, s := newStore(t)
		f.failExecContains = "SET leased_until = 0, lease_token = ''"
		if err := s.Release(ctx, "tok", []string{"r1"}); !errors.Is(err, errFakeInjected) || !strings.Contains(err.Error(), "release") {
			t.Fatalf("Release error = %v", err)
		}
	})
	t.Run("EnsureSchemaProbe", func(t *testing.T) {
		f, s := newStore(t)
		f.failQueryContains = "pragma_table_info"
		err := s.(*outbox.SQLiteStore).EnsureSchema(ctx)
		if !errors.Is(err, errFakeInjected) || !strings.Contains(err.Error(), "add lease_token") {
			t.Fatalf("EnsureSchema probe error = %v", err)
		}
	})
	t.Run("EnsureSchemaAddColumn", func(t *testing.T) {
		f, s := newStore(t)
		f.tableExists = true // a pre-#5439 table: no lease_token column
		f.hasLeaseToken = false
		f.failExecContains = "ALTER TABLE"
		err := s.(*outbox.SQLiteStore).EnsureSchema(ctx)
		if !errors.Is(err, errFakeInjected) || !strings.Contains(err.Error(), "add lease_token") {
			t.Fatalf("EnsureSchema add-column error = %v", err)
		}
	})
}

// TestSQLiteStore_EnsureSchemaAddsLeaseTokenToLegacyTable pins the
// in-place upgrade of an outbox table an older hexago runtime created
// (#5439): the table has no lease_token column and holds a pending row.
// Until EnsureSchema runs, every lease-token statement fails the way a
// real engine fails; EnsureSchema adds the column exactly once (idempotent
// across boots), and the old row is then claimable and markable.
func TestSQLiteStore_EnsureSchemaAddsLeaseTokenToLegacyTable(t *testing.T) {
	ctx := context.Background()
	f := newFakeSQLite()
	f.tableExists = true
	f.hasLeaseToken = false
	f.rows["legacy-1"] = &fakeRow{id: "legacy-1", subject: "e", createdMicro: time.Now().UnixMicro()}
	s := outbox.NewSQLiteStore(f.openDB(t))

	if _, err := s.Claim(ctx, 1); !errors.Is(err, errNoLeaseToken) {
		t.Fatalf("Claim on the un-upgraded legacy table = %v, want the missing-column error", err)
	}
	for i := range 2 {
		if err := s.EnsureSchema(ctx); err != nil {
			t.Fatalf("EnsureSchema (call %d): %v", i+1, err)
		}
	}
	f.mu.Lock()
	alters, has := f.alterExecs, f.hasLeaseToken
	f.mu.Unlock()
	if !has || alters != 1 {
		t.Fatalf("after two EnsureSchema calls: column present=%v, ALTERs=%d; want true and exactly 1", has, alters)
	}
	got, err := s.Claim(ctx, 1)
	if err != nil || len(got) != 1 || got[0].ID != "legacy-1" || got[0].LeaseToken == "" {
		t.Fatalf("Claim of the legacy row = (%v, %v), want legacy-1 with a lease token", got, err)
	}
	if err := s.MarkDelivered(ctx, got[0].LeaseToken, []string{"legacy-1"}); err != nil {
		t.Fatalf("MarkDelivered: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.rows["legacy-1"]; ok {
		t.Fatal("the legacy row survived MarkDelivered under its claim's token")
	}
}

// TestSQLiteStore_EnsureSchemaToleratesConcurrentColumnAdd pins the
// boot race: two replicas both probe a legacy table, both see no
// lease_token, and the slower ALTER fails because the faster one added
// it. EnsureSchema re-probes and treats that as success.
func TestSQLiteStore_EnsureSchemaToleratesConcurrentColumnAdd(t *testing.T) {
	f := newFakeSQLite()
	f.tableExists = true
	f.hasLeaseToken = false
	f.alterRaceAdds = true
	s := outbox.NewSQLiteStore(f.openDB(t))
	if err := s.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema after a concurrent column add: %v", err)
	}
}

// TestSQLiteStore_OptionGuards pins the option contracts: a non-positive
// lease TTL is ignored (the default stands, so a fresh claim stays
// leased) and a non-positive park threshold disables parking.
func TestSQLiteStore_OptionGuards(t *testing.T) {
	ctx := context.Background()
	f := newFakeSQLite()
	s := outbox.NewSQLiteStore(f.openDB(t),
		outbox.WithStoreLeaseTTL(-time.Second), outbox.WithStoreParkAfter(0))
	if err := s.Enqueue(ctx, outbox.Record{ID: "r1", Subject: "e", Attempts: 99, CreatedAt: time.Now()}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	// parkAfter 0 => the 99-attempt record is still served.
	got, err := s.Claim(ctx, 1)
	if err != nil || len(got) != 1 {
		t.Fatalf("Claim = (%v, %v), want the record (parking disabled)", got, err)
	}
	// TTL guard: the ignored -1s left DefaultLeaseTTL in force, so the
	// record is still leased on an immediate re-claim.
	again, err := s.Claim(ctx, 1)
	if err != nil || len(again) != 0 {
		t.Fatalf("re-Claim = (%v, %v), want empty (default lease in force)", again, err)
	}
}
