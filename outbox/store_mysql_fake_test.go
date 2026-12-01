package outbox_test

// store_mysql_fake_test.go — in-repo behavioral tests for MySQLStore
// against a SEMANTIC fake database/sql driver. Unlike the SQLite fake
// (store_sqlite_fake_test.go), this one models the MySQL claim
// mechanism the store actually relies on: a short transaction whose
// SELECT … FOR UPDATE SKIP LOCKED row-locks the selected rows (a
// concurrent claim transaction SKIPS rows locked by another tx), whose
// lease UPDATE is buffered until COMMIT, and whose commit/rollback
// releases the locks. The txmanager enqueue path shares the same
// transaction machinery (buffered INSERTs, commit-applies /
// rollback-discards). The table's DDL state is modelled too: a pre-#5439
// table lacks the lease_token column, every statement naming it fails
// until EnsureSchema's information_schema probe + ADD COLUMN upgrade it,
// and MarkDelivered/Requeue match on the lease token. Origin scoping is
// modelled the same way: the origin column and the (origin, id) index exist
// only after an origin-scoped store's EnsureSchema added them, any statement
// naming them fails before that, and the scoped claim SELECT filters on
// own-or-legacy rows. The live-dialect proof (real MySQL parsing the
// real SQL, real InnoDB SKIP LOCKED) is the DSN-gated e2e in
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

var errMyFakeInjected = errors.New("fake mysql: injected failure")

// myFakeRow mirrors one outbox table row.
type myFakeRow struct {
	id, subject  string
	payload      []byte
	headers      []byte
	createdMicro int64
	attempts     int64
	leasedUntil  int64
	leaseToken   string
	origin       string // "" unless an origin-scoped store inserted the row
}

// myFakeDB is the shared table, the row-lock registry, and the
// fault-injection knobs. All conns of one fake DB share it.
type myFakeDB struct {
	mu    sync.Mutex
	rows  map[string]*myFakeRow
	locks map[string]*myFakeTx // row id → transaction holding its lock

	// tableExists / hasLeaseToken model the table's DDL state: a
	// legacy (pre-#5439) table exists without the lease_token column.
	tableExists   bool
	hasLeaseToken bool
	alterExecs    int
	// alterRaceAdds makes the ADD COLUMN fail as if a concurrently
	// booting replica added the column first.
	alterRaceAdds bool

	// hasOrigin / hasOriginIndex model the origin column and its
	// (origin, id) index, which exist only after an origin-scoped store's
	// EnsureSchema created them. originAlterExecs / indexExecs count those
	// DDL statements; originAlterRaceAdds / indexRaceAdds make them fail as
	// if a concurrently booting binary created the object first
	// (ER_DUP_FIELDNAME / ER_DUP_KEYNAME); forbidOrigin makes ANY statement
	// naming origin fail, proving an unscoped store issues no origin SQL.
	hasOrigin           bool
	hasOriginIndex      bool
	originAlterExecs    int
	indexExecs          int
	originAlterRaceAdds bool
	indexRaceAdds       bool
	forbidOrigin        bool

	failExecContains  string
	failQueryContains string
	failBegin         bool
	failCommit        bool
	corruptCreatedAt  bool

	// foldIDs models a case-insensitive collation on the id column.
	foldIDs bool
}

// errMyNoOrigin is what MySQL answers to a statement naming the origin column
// on a table no origin-scoped store has upgraded.
var errMyNoOrigin = errors.New("fake mysql: Unknown column 'origin'")

// errMyOriginForbidden marks a statement that named origin on a fake that
// forbids it (see myFakeDB.forbidOrigin).
var errMyOriginForbidden = errors.New("fake mysql: statement names origin but the store is unscoped")

// checkOrigin vets a statement that names the origin column or its index:
// forbidden outright when forbidOrigin is set, and a missing-column error
// until the column was added (the probes and the ADD COLUMN itself are the
// exceptions). Caller holds f.mu.
func (f *myFakeDB) checkOrigin(query string) error {
	if !strings.Contains(query, "origin") {
		return nil
	}
	if f.forbidOrigin {
		return errMyOriginForbidden
	}
	if !f.hasOrigin && !strings.HasPrefix(query, "ALTER TABLE `outbox` ADD COLUMN `origin`") &&
		!strings.Contains(query, "information_schema") {
		return errMyNoOrigin
	}
	return nil
}

func newMyFakeDB() *myFakeDB {
	return &myFakeDB{rows: map[string]*myFakeRow{}, locks: map[string]*myFakeTx{}, hasLeaseToken: true}
}

func (f *myFakeDB) openDB(t *testing.T) *sql.DB {
	t.Helper()
	db := sql.OpenDB(myFakeConnector{f: f})
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// myFakeRowFromArgs builds the row the store's INSERT writes.
func myFakeRowFromArgs(args []driver.NamedValue) *myFakeRow {
	r := &myFakeRow{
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

// sameID compares two ids under the fake's collation.
func (f *myFakeDB) sameID(a, b string) bool {
	return a == b || (f.foldIDs && strings.EqualFold(a, b))
}

// committedLocked returns the committed row matching id. Caller holds f.mu.
func (f *myFakeDB) committedLocked(id string) *myFakeRow {
	for key, r := range f.rows {
		if f.sameID(key, id) {
			return r
		}
	}
	return nil
}

// applyInsert commits the store's INSERT: ON DUPLICATE KEY UPDATE id = id
// leaves an existing row as it is.
func (f *myFakeDB) applyInsert(args []driver.NamedValue) {
	r := myFakeRowFromArgs(args)
	if f.committedLocked(r.id) == nil {
		f.rows[r.id] = r
	}
}

// readBack answers the enqueue's locking read: the committed row matching id,
// else the one buffered in c's transaction. Caller holds f.mu.
func (c *myFakeConn) readBack(id string) *myFakeRows {
	out := &myFakeRows{cols: []string{"id", "subject", "payload", "headers"}}
	r := c.f.committedLocked(id)
	for _, buffered := range c.tx.inserts {
		if r == nil && c.f.sameID(buffered[0].Value.(string), id) {
			r = myFakeRowFromArgs(buffered)
		}
	}
	if r != nil {
		out.data = [][]driver.Value{{r.id, r.subject, r.payload, r.headers}}
	}
	return out
}

// errMyNoLeaseToken is what MySQL answers to a statement naming the
// lease_token column on a pre-#5439 table EnsureSchema has not upgraded.
var errMyNoLeaseToken = errors.New("fake mysql: Unknown column 'lease_token'")

// myLease is one buffered claim lease stamp: the lease deadline and the
// claim's token, applied at COMMIT.
type myLease struct {
	until int64
	token string
}

// releaseLocksLocked drops every row lock held by tx. Caller holds f.mu.
func (f *myFakeDB) releaseLocksLocked(tx *myFakeTx) {
	for id, owner := range f.locks {
		if owner == tx {
			delete(f.locks, id)
		}
	}
}

type myFakeConnector struct{ f *myFakeDB }

func (c myFakeConnector) Connect(context.Context) (driver.Conn, error) {
	return &myFakeConn{f: c.f}, nil
}
func (c myFakeConnector) Driver() driver.Driver { return nil }

type myFakeConn struct {
	f  *myFakeDB
	tx *myFakeTx
}

func (c *myFakeConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("fake mysql: Prepare not supported")
}
func (c *myFakeConn) Close() error { return nil }
func (c *myFakeConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *myFakeConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	if c.f.failBegin {
		return nil, errMyFakeInjected
	}
	c.tx = &myFakeTx{c: c}
	return c.tx, nil
}

// myFakeTx buffers the writes issued inside one transaction (INSERTs
// from the enqueue path, lease-sets from the claim path) and holds row
// locks taken by SELECT … FOR UPDATE SKIP LOCKED until it resolves.
type myFakeTx struct {
	c         *myFakeConn
	inserts   [][]driver.NamedValue
	leaseSets map[string]myLease
}

func (t *myFakeTx) Commit() error {
	f := t.c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	t.c.tx = nil
	if f.failCommit {
		f.releaseLocksLocked(t)
		return errMyFakeInjected
	}
	for _, args := range t.inserts {
		f.applyInsert(args)
	}
	for id, l := range t.leaseSets {
		if r, ok := f.rows[id]; ok {
			r.leasedUntil = l.until
			r.leaseToken = l.token
		}
	}
	f.releaseLocksLocked(t)
	return nil
}

func (t *myFakeTx) Rollback() error {
	f := t.c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	t.c.tx = nil
	f.releaseLocksLocked(t)
	return nil
}

func (c *myFakeConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failExecContains != "" && strings.Contains(query, f.failExecContains) {
		return nil, errMyFakeInjected
	}
	if err := f.checkOrigin(query); err != nil {
		return nil, err
	}
	switch {
	case strings.HasPrefix(query, "ALTER TABLE `outbox` ADD COLUMN `origin` VARCHAR(191) NOT NULL DEFAULT ''"):
		f.originAlterExecs++
		if f.originAlterRaceAdds {
			f.hasOrigin = true
			return nil, errors.New("fake mysql: Duplicate column name 'origin'")
		}
		if f.hasOrigin {
			return nil, errors.New("fake mysql: Duplicate column name 'origin'")
		}
		f.hasOrigin = true
		for _, r := range f.rows {
			r.origin = "" // the column DEFAULT
		}
		return driver.RowsAffected(0), nil
	case strings.HasPrefix(query, "CREATE INDEX `outbox_origin_id` ON `outbox` (`origin`, `id`)"):
		f.indexExecs++
		if f.indexRaceAdds {
			f.hasOriginIndex = true
			return nil, errors.New("fake mysql: Duplicate key name 'outbox_origin_id'")
		}
		if f.hasOriginIndex {
			return nil, errors.New("fake mysql: Duplicate key name 'outbox_origin_id'")
		}
		f.hasOriginIndex = true
		return driver.RowsAffected(0), nil
	case strings.HasPrefix(query, "CREATE TABLE IF NOT EXISTS `outbox`"):
		if !f.tableExists {
			f.tableExists = true
			f.hasLeaseToken = strings.Contains(query, "lease_token")
		}
		return driver.RowsAffected(0), nil
	case strings.HasPrefix(query, "ALTER TABLE `outbox` ADD COLUMN `lease_token` VARCHAR(64) NOT NULL DEFAULT ''"):
		f.alterExecs++
		if f.alterRaceAdds {
			f.hasLeaseToken = true
			return nil, errors.New("fake mysql: Duplicate column name 'lease_token'")
		}
		if f.hasLeaseToken {
			return nil, errors.New("fake mysql: Duplicate column name 'lease_token'")
		}
		f.hasLeaseToken = true
		for _, r := range f.rows {
			r.leaseToken = "" // the column DEFAULT
		}
		return driver.RowsAffected(0), nil
	case strings.HasPrefix(query, "INSERT INTO `outbox`"):
		if !strings.HasSuffix(query, "ON DUPLICATE KEY UPDATE `id` = `id`") {
			return nil, errors.New("fake mysql: unexpected insert: " + query)
		}
		if c.tx != nil {
			c.tx.inserts = append(c.tx.inserts, args)
			return driver.RowsAffected(1), nil
		}
		f.applyInsert(args)
		return driver.RowsAffected(1), nil
	case strings.HasPrefix(query, "DELETE FROM outbox WHERE lease_token = ? AND id IN"):
		if !f.hasLeaseToken {
			return nil, errMyNoLeaseToken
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
			return nil, errMyNoLeaseToken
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
			return nil, errMyNoLeaseToken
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
	case strings.HasPrefix(query, "UPDATE `outbox` SET `leased_until` = ?, `lease_token` = ? WHERE `id` IN"):
		// The claim's lease stamp — MUST run inside the claim transaction;
		// visibility is deferred to Commit like a real engine.
		if c.tx == nil {
			return nil, errors.New("fake mysql: claim lease UPDATE outside a transaction")
		}
		if !f.hasLeaseToken {
			return nil, errMyNoLeaseToken
		}
		if c.tx.leaseSets == nil {
			c.tx.leaseSets = map[string]myLease{}
		}
		l := myLease{until: args[0].Value.(int64), token: args[1].Value.(string)}
		for _, a := range args[2:] {
			c.tx.leaseSets[a.Value.(string)] = l
		}
		return driver.RowsAffected(int64(len(args) - 2)), nil
	case strings.HasPrefix(query, "UPDATE outbox SET attempts = 0, leased_until = 0, lease_token = '' WHERE attempts >= ? AND (lease_token = '' OR leased_until <= ?) AND id IN"):
		// Unpark (#5593, B19): args are [parkAfter, now, ids...]; a row
		// holding a live lease is left alone.
		park := args[0].Value.(int64)
		now := args[1].Value.(int64)
		var n int64
		for _, a := range args[2:] {
			if r, ok := f.rows[a.Value.(string)]; ok && int64(r.attempts) >= park && (r.leaseToken == "" || r.leasedUntil <= now) {
				r.attempts = 0
				r.leasedUntil = 0
				r.leaseToken = ""
				n++
			}
		}
		return driver.RowsAffected(n), nil
	default:
		return nil, errors.New("fake mysql: unexpected exec: " + query)
	}
}

func (c *myFakeConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failQueryContains != "" && strings.Contains(query, f.failQueryContains) {
		return nil, errMyFakeInjected
	}
	if err := f.checkOrigin(query); err != nil {
		return nil, err
	}
	if query == "SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'outbox' AND COLUMN_NAME = 'origin'" {
		var n int64
		if f.hasOrigin {
			n = 1
		}
		return &myFakeRows{cols: []string{"COUNT(*)"}, data: [][]driver.Value{{n}}}, nil
	}
	if query == "SELECT COUNT(*) FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'outbox' AND INDEX_NAME = 'outbox_origin_id'" {
		var n int64
		if f.hasOriginIndex {
			n = 1
		}
		return &myFakeRows{cols: []string{"COUNT(*)"}, data: [][]driver.Value{{n}}}, nil
	}
	if query == "SELECT COUNT(*) FROM outbox WHERE attempts >= ? AND origin IN (?, '')" {
		// Scoped ParkedCount: args are [parkAfter, origin].
		park := args[0].Value.(int64)
		origin := args[1].Value.(string)
		var n int64
		for _, r := range f.rows {
			if int64(r.attempts) >= park && (r.origin == "" || r.origin == origin) {
				n++
			}
		}
		return &myFakeRows{cols: []string{"COUNT(*)"}, data: [][]driver.Value{{n}}}, nil
	}
	if query == "SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'outbox' AND COLUMN_NAME = 'lease_token'" {
		var n int64
		if f.hasLeaseToken {
			n = 1
		}
		return &myFakeRows{cols: []string{"COUNT(*)"}, data: [][]driver.Value{{n}}}, nil
	}
	if query == "SELECT COUNT(*) FROM outbox WHERE attempts >= ?" {
		// ParkedCount (#5593): args are [parkAfter].
		park := args[0].Value.(int64)
		var n int64
		for _, r := range f.rows {
			if int64(r.attempts) >= park {
				n++
			}
		}
		return &myFakeRows{cols: []string{"COUNT(*)"}, data: [][]driver.Value{{n}}}, nil
	}
	if query == "SELECT `id`, `subject`, `payload`, `headers` FROM `outbox`\nWHERE `id` = ?\nFOR UPDATE" {
		if c.tx == nil {
			return nil, errors.New("fake mysql: the enqueue read-back must run inside a transaction")
		}
		return c.readBack(args[0].Value.(string)), nil
	}
	scoped := strings.HasPrefix(query, "SELECT `id`, `subject`, `payload`, `headers`, `created_at`, `attempts`, `origin` FROM `outbox`")
	if !scoped && !strings.HasPrefix(query, "SELECT `id`, `subject`, `payload`, `headers`, `created_at`, `attempts` FROM `outbox`") {
		return nil, errors.New("fake mysql: unexpected query: " + query)
	}
	if c.tx == nil {
		return nil, errors.New("fake mysql: FOR UPDATE SKIP LOCKED outside a transaction")
	}
	// Claim SELECT semantics: args are [now, park, park, limit], or for the
	// origin-scoped statement [now, park, park, origin, limit] (own-or-legacy
	// rows only, seven columns).
	now := args[0].Value.(int64)
	park := args[1].Value.(int64)
	var limit int
	origin := ""
	if scoped {
		origin = args[3].Value.(string)
		limit = int(args[4].Value.(int64))
	} else {
		limit = int(args[3].Value.(int64))
	}

	var claimable []*myFakeRow
	for id, r := range f.rows {
		if owner, locked := f.locks[id]; locked && owner != c.tx {
			continue // SKIP LOCKED: another claim tx holds this row
		}
		if scoped && r.origin != "" && r.origin != origin {
			continue // another binary's record
		}
		if r.leasedUntil > now {
			continue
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
		f.locks[r.id] = c.tx // FOR UPDATE: lock until the tx resolves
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
	return &myFakeRows{data: out, withOrigin: scoped}, nil
}

type myFakeRows struct {
	cols       []string // nil = the claim SELECT's columns
	data       [][]driver.Value
	i          int
	withOrigin bool // the origin-scoped claim's seventh column
}

func (r *myFakeRows) Columns() []string {
	if r.cols != nil {
		return r.cols
	}
	cols := []string{"id", "subject", "payload", "headers", "created_at", "attempts"}
	if r.withOrigin {
		cols = append(cols, "origin")
	}
	return cols
}
func (r *myFakeRows) Close() error { return nil }
func (r *myFakeRows) Next(dest []driver.Value) error {
	if r.i >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.i])
	r.i++
	return nil
}

// mysqlFakeHarness wires the contract suite to MySQLStore instances over
// fresh fake databases, remembering each store's DB so WithTx can open a
// real txmanager transaction on the same database.
type mysqlFakeHarness struct {
	mu  sync.Mutex
	dbs map[outbox.Store]*sql.DB
	// forbidOrigin makes every fake DB the harness opens reject any
	// statement naming origin (proves unscoped = zero SQL change).
	forbidOrigin bool
}

func (h *mysqlFakeHarness) newStore(t *testing.T, ttl time.Duration, opts ...outbox.StoreOption) outbox.Store {
	t.Helper()
	f := newMyFakeDB()
	f.forbidOrigin = h.forbidOrigin
	db := f.openDB(t)
	s := outbox.NewMySQLStore(db, append([]outbox.StoreOption{outbox.WithStoreLeaseTTL(ttl)}, opts...)...)
	if err := s.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	h.mu.Lock()
	h.dbs[s] = db
	h.mu.Unlock()
	return s
}

// newScopedStores opens ONE fake database and builds the origin teeth's three
// stores over it (scoped A, scoped B, unscoped), each running EnsureSchema as
// a booting binary would.
func (h *mysqlFakeHarness) newScopedStores(t *testing.T, ttl time.Duration, parkAfter int, originA, originB string) (outbox.Store, outbox.Store, outbox.Store) {
	t.Helper()
	db := newMyFakeDB().openDB(t)
	build := func(origin string) outbox.Store {
		opts := []outbox.StoreOption{outbox.WithStoreLeaseTTL(ttl)}
		if parkAfter > 0 {
			opts = append(opts, outbox.WithStoreParkAfter(parkAfter))
		}
		if origin != "" {
			opts = append(opts, outbox.WithStoreOrigin(origin))
		}
		s := outbox.NewMySQLStore(db, opts...)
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

// TestMySQLStore_ContractAgainstFakeDriver runs the full exported
// store-contract suite (the same one the live e2e runs against real
// MySQL) with the ambient transaction supplied by a REAL
// txmanager.NewMySQLTxManager over the fake driver — including the
// concurrent-claim tooth, which exercises the modeled SKIP LOCKED
// row-lock partitioning across simultaneous claim transactions.
func TestMySQLStore_ContractAgainstFakeDriver(t *testing.T) {
	h := &mysqlFakeHarness{dbs: map[outbox.Store]*sql.DB{}}
	// A second database, for the #5916 ownership teeth.
	foreign := newMyFakeDB().openDB(t)
	outboxtest.Run(t, outboxtest.Harness{
		NewStore: func(t *testing.T, ttl time.Duration) outbox.Store {
			return h.newStore(t, ttl)
		},
		WithTx: func(ctx context.Context, s outbox.Store, fn func(ctx context.Context) error) error {
			h.mu.Lock()
			db := h.dbs[s]
			h.mu.Unlock()
			return txmanager.NewMySQLTxManager(db).WithTransaction(ctx, fn)
		},
		NewParkingStore: func(t *testing.T, ttl time.Duration, parkAfter int) outbox.Store {
			return h.newStore(t, ttl, outbox.WithStoreParkAfter(parkAfter))
		},
		NewScopedStores: h.newScopedStores,
		RequireScoped:   true,
		WithForeignTx: func(ctx context.Context, _ outbox.Store, fn func(ctx context.Context) error) error {
			return txmanager.NewMySQLTxManager(foreign).WithTransaction(ctx, fn)
		},
	})
}

// TestMySQLStore_UnscopedStoreIssuesNoOriginSQL is the mechanical proof of
// "a project that only bumps hexago behaves exactly as today": the whole
// contract suite on UNSCOPED stores over fakes that fail any statement
// naming origin (EnsureSchema with its index step, INSERT, claim, scan,
// ParkedCount).
func TestMySQLStore_UnscopedStoreIssuesNoOriginSQL(t *testing.T) {
	h := &mysqlFakeHarness{dbs: map[outbox.Store]*sql.DB{}, forbidOrigin: true}
	outboxtest.Run(t, outboxtest.Harness{
		NewStore: func(t *testing.T, ttl time.Duration) outbox.Store {
			return h.newStore(t, ttl)
		},
		WithTx: func(ctx context.Context, s outbox.Store, fn func(ctx context.Context) error) error {
			h.mu.Lock()
			db := h.dbs[s]
			h.mu.Unlock()
			return txmanager.NewMySQLTxManager(db).WithTransaction(ctx, fn)
		},
		NewParkingStore: func(t *testing.T, ttl time.Duration, parkAfter int) outbox.Store {
			return h.newStore(t, ttl, outbox.WithStoreParkAfter(parkAfter))
		},
	})
}

// TestMySQLStore_ConcurrentClaimTxsPartitionViaRowLocks pins the SKIP
// LOCKED mechanism directly: while claim tx A holds row locks (its
// transaction still open), a second claim must skip A's rows rather
// than double-serve them — even though A's lease UPDATE has not
// committed yet. This is the window where MySQL relies on row locks,
// not the lease column.
func TestMySQLStore_ConcurrentClaimTxsPartitionViaRowLocks(t *testing.T) {
	f := newMyFakeDB()
	db := f.openDB(t)
	s := outbox.NewMySQLStore(db)
	ctx := context.Background()
	for _, id := range []string{"a1", "a2"} {
		if err := s.Enqueue(ctx, outbox.Record{ID: id, Subject: "e", CreatedAt: time.Now()}); err != nil {
			t.Fatalf("Enqueue %s: %v", id, err)
		}
	}
	// Open a raw transaction and take the locks the way a claim does,
	// then HOLD it open while a real Claim runs.
	rawTx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	rows, err := rawTx.QueryContext(ctx,
		"SELECT `id`, `subject`, `payload`, `headers`, `created_at`, `attempts` FROM `outbox`\n"+
			"WHERE `leased_until` <= ? AND (? <= 0 OR `attempts` < ?)\nORDER BY `id`\nLIMIT ?\nFOR UPDATE SKIP LOCKED",
		time.Now().UnixMicro(), 0, 0, 1)
	if err != nil {
		t.Fatalf("lock-holding select: %v", err)
	}
	var got int
	for rows.Next() {
		got++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	_ = rows.Close()
	if got != 1 {
		t.Fatalf("lock-holding select locked %d rows, want 1", got)
	}

	claimed, err := s.Claim(ctx, 2)
	if err != nil {
		t.Fatalf("Claim while sibling tx holds a1's lock: %v", err)
	}
	if len(claimed) != 1 || claimed[0].ID != "a2" {
		t.Fatalf("Claim = %v, want just a2 (a1 is row-locked by the open sibling tx)", claimed)
	}
	if err := rawTx.Rollback(); err != nil {
		t.Fatalf("release sibling tx: %v", err)
	}
	// After the sibling rolls back (locks released, no lease stamped),
	// a1 is claimable again.
	claimed, err = s.Claim(ctx, 2)
	if err != nil {
		t.Fatalf("Claim after sibling rollback: %v", err)
	}
	if len(claimed) != 1 || claimed[0].ID != "a1" {
		t.Fatalf("Claim = %v, want a1 (lock released, never leased)", claimed)
	}
}

// TestMySQLStore_NilDBPanicsActionably mirrors the txmanager loud-boot
// discipline.
func TestMySQLStore_NilDBPanicsActionably(t *testing.T) {
	defer func() {
		p := recover()
		if p == nil {
			t.Fatal("NewMySQLStore(nil) did not panic")
			return
		}
		if msg, ok := p.(string); !ok || !strings.Contains(msg, "non-nil *sql.DB") {
			t.Fatalf("panic message %v not actionable", p)
		}
	}()
	outbox.NewMySQLStore(nil)
}

// TestMySQLStore_ErrorPathsWrapAndSurface fault-injects each stage of
// the claim transaction (begin, select, scan, lease update, commit) and
// the surrounding statements, asserting the store surfaces the driver
// error with an operation-identifying wrap and never leaves a
// transaction open (the fake releases locks on rollback, so a
// subsequent claim succeeding proves the rollback happened).
func TestMySQLStore_ErrorPathsWrapAndSurface(t *testing.T) {
	ctx := context.Background()
	newStore := func(t *testing.T) (*myFakeDB, outbox.Store) {
		f := newMyFakeDB()
		return f, outbox.NewMySQLStore(f.openDB(t))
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
		err := s.(*outbox.MySQLStore).EnsureSchema(ctx)
		if !errors.Is(err, errMyFakeInjected) || !strings.Contains(err.Error(), "ensure schema") {
			t.Fatalf("EnsureSchema error = %v", err)
		}
	})
	t.Run("ClaimBegin", func(t *testing.T) {
		f, s := newStore(t)
		f.failBegin = true
		if _, err := s.Claim(ctx, 1); !errors.Is(err, errMyFakeInjected) || !strings.Contains(err.Error(), "claim begin") {
			t.Fatalf("Claim begin error = %v", err)
		}
	})
	t.Run("ClaimSelect", func(t *testing.T) {
		f, s := newStore(t)
		f.failQueryContains = "FOR UPDATE SKIP LOCKED"
		if _, err := s.Claim(ctx, 1); !errors.Is(err, errMyFakeInjected) || !strings.Contains(err.Error(), "mysql claim") {
			t.Fatalf("Claim select error = %v", err)
		}
	})
	t.Run("ClaimScan", func(t *testing.T) {
		f, s := newStore(t)
		seed(t, s)
		f.corruptCreatedAt = true
		if _, err := s.Claim(ctx, 1); err == nil || !strings.Contains(err.Error(), "claim scan") {
			t.Fatalf("Claim scan error = %v", err)
		}
		// The failed claim's tx must have rolled back and released its
		// locks: with the corruption cleared, the row claims fine.
		f.mu.Lock()
		f.corruptCreatedAt = false
		f.mu.Unlock()
		if got, err := s.Claim(ctx, 1); err != nil || len(got) != 1 {
			t.Fatalf("post-rollback Claim = (%v, %v), want the seeded record", got, err)
		}
	})
	t.Run("ClaimLeaseUpdate", func(t *testing.T) {
		f, s := newStore(t)
		seed(t, s)
		f.failExecContains = "SET `leased_until` = ?"
		if _, err := s.Claim(ctx, 1); !errors.Is(err, errMyFakeInjected) || !strings.Contains(err.Error(), "claim lease") {
			t.Fatalf("Claim lease error = %v", err)
		}
		f.mu.Lock()
		f.failExecContains = ""
		f.mu.Unlock()
		if got, err := s.Claim(ctx, 1); err != nil || len(got) != 1 {
			t.Fatalf("post-rollback Claim = (%v, %v), want the seeded record (no lease stamped)", got, err)
		}
	})
	t.Run("ClaimCommit", func(t *testing.T) {
		f, s := newStore(t)
		seed(t, s)
		f.failCommit = true
		if _, err := s.Claim(ctx, 1); !errors.Is(err, errMyFakeInjected) || !strings.Contains(err.Error(), "claim commit") {
			t.Fatalf("Claim commit error = %v", err)
		}
	})
	t.Run("ClaimCommitEmpty", func(t *testing.T) {
		f, s := newStore(t)
		f.failCommit = true
		if _, err := s.Claim(ctx, 1); !errors.Is(err, errMyFakeInjected) || !strings.Contains(err.Error(), "claim commit") {
			t.Fatalf("empty-claim commit error = %v", err)
		}
	})
	t.Run("Enqueue", func(t *testing.T) {
		f, s := newStore(t)
		f.failExecContains = "INSERT INTO `outbox`"
		err := s.Enqueue(ctx, outbox.Record{ID: "r1", CreatedAt: time.Now()})
		if !errors.Is(err, errMyFakeInjected) || !strings.Contains(err.Error(), "enqueue r1") {
			t.Fatalf("Enqueue error = %v", err)
		}
	})
	t.Run("EnsureSchemaProbe", func(t *testing.T) {
		f, s := newStore(t)
		f.failQueryContains = "information_schema.COLUMNS"
		err := s.(*outbox.MySQLStore).EnsureSchema(ctx)
		if !errors.Is(err, errMyFakeInjected) || !strings.Contains(err.Error(), "add lease_token") {
			t.Fatalf("EnsureSchema probe error = %v", err)
		}
	})
	t.Run("EnsureSchemaAddColumn", func(t *testing.T) {
		f, s := newStore(t)
		f.tableExists = true // a pre-#5439 table: no lease_token column
		f.hasLeaseToken = false
		f.failExecContains = "ALTER TABLE"
		err := s.(*outbox.MySQLStore).EnsureSchema(ctx)
		if !errors.Is(err, errMyFakeInjected) || !strings.Contains(err.Error(), "add lease_token") {
			t.Fatalf("EnsureSchema add-column error = %v", err)
		}
	})
}

// TestMySQLStore_EnsureSchemaAddsLeaseTokenToLegacyTable pins the
// in-place upgrade of an outbox table an older hexago runtime created
// (#5439): no lease_token column, one pending row. The claim's lease
// UPDATE fails on it until EnsureSchema adds the column — exactly once
// across two boots — after which the old row claims and marks normally.
func TestMySQLStore_EnsureSchemaAddsLeaseTokenToLegacyTable(t *testing.T) {
	ctx := context.Background()
	f := newMyFakeDB()
	f.tableExists = true
	f.hasLeaseToken = false
	f.rows["legacy-1"] = &myFakeRow{id: "legacy-1", subject: "e", createdMicro: time.Now().UnixMicro()}
	s := outbox.NewMySQLStore(f.openDB(t))

	if _, err := s.Claim(ctx, 1); !errors.Is(err, errMyNoLeaseToken) {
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

// TestMySQLStore_EnsureSchemaToleratesConcurrentColumnAdd pins the boot
// race: the ADD COLUMN fails because a concurrently booting replica added
// the column first; EnsureSchema re-probes and treats that as success.
func TestMySQLStore_EnsureSchemaToleratesConcurrentColumnAdd(t *testing.T) {
	f := newMyFakeDB()
	f.tableExists = true
	f.hasLeaseToken = false
	f.alterRaceAdds = true
	s := outbox.NewMySQLStore(f.openDB(t))
	if err := s.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema after a concurrent column add: %v", err)
	}
}
