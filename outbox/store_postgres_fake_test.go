package outbox_test

// store_postgres_fake_test.go — in-repo behavioral tests for
// PostgresStore against a SEMANTIC fake of the PgExecFunc/PgQueryFunc
// seams: the fake implements the meaning of exactly the statements the
// store issues (CREATE TABLE, the lease_token pg_attribute probe and
// ADD COLUMN IF NOT EXISTS, the INSERT … RETURNING enqueue, the single-statement claim
// UPDATE … SKIP LOCKED … RETURNING, the lease-scoped DELETE … ANY and
// requeue UPDATE … ANY) over a shared in-memory table — modelling a
// pre-#5439 table without the lease_token column, on which every
// statement naming it fails, and likewise a table no origin-scoped store has
// upgraded (the origin probe, ADD COLUMN IF NOT EXISTS, the scoped INSERT,
// claim and parked count) — and the harness's
// closures follow the CANONICAL composition-root shape — routing
// through txmanager.PgxTxFromContext when the ambient transaction is
// present (a fake PgxTx buffering inserts: commit-applies /
// rollback-discards) and the "pool" otherwise — so the full outboxtest
// contract suite runs here without any pgx dependency. The live-dialect
// proof (real PostgreSQL parsing the real SQL, real SKIP LOCKED) is the
// DSN-gated e2e in
// the code generator's own test suite.

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/outbox"
	"github.com/inxpired/hexago-runtime/outbox/outboxtest"
	"github.com/inxpired/hexago-runtime/txmanager"
)

// inSubquery matches an IN (SELECT …) form but not JOIN (.
var inSubquery = regexp.MustCompile(`\bIN\s*\(`)

var errPgFakeInjected = errors.New("fake postgres: injected failure")

// pgFakeRow mirrors one outbox table row.
type pgFakeRow struct {
	id, subject  string
	payload      []byte
	headers      []byte
	createdMicro int64
	attempts     int
	leasedUntil  int64
	leaseToken   string
	origin       string // "" unless an origin-scoped store inserted the row
}

// pgFake is the shared table + fault-injection knobs behind the
// exec/query closures.
type pgFake struct {
	mu   sync.Mutex
	rows map[string]*pgFakeRow

	// tableExists / hasLeaseToken model the table's DDL state: a
	// legacy (pre-#5439) table exists without the lease_token column.
	tableExists   bool
	hasLeaseToken bool
	alterExecs    int

	// hasOrigin models the origin column, which exists only after an
	// origin-scoped store's EnsureSchema added it; originAlterExecs counts
	// those ADD COLUMNs; forbidOrigin makes ANY statement naming origin fail,
	// proving an unscoped store issues no origin SQL at all.
	hasOrigin        bool
	originAlterExecs int
	forbidOrigin     bool

	execCalls int

	failExecContains  string
	failQueryContains string
	failCommit        bool
	scanErr           bool // claim rows fail at Scan
	rowsErr           bool // claim rows fail at Err after the first row
	// upsertErrAfterRow makes the INSERT … RETURNING result fail after its
	// row, as a statement that cannot commit does.
	upsertErrAfterRow bool
}

// newPgFake models a database whose outbox table (once created) has the
// current schema; legacy tests flip hasLeaseToken off explicitly.
func newPgFake() *pgFake { return &pgFake{rows: map[string]*pgFakeRow{}, hasLeaseToken: true} }

// pgFakeRowFromArgs builds the row the store's INSERT writes.
func pgFakeRowFromArgs(args []any) *pgFakeRow {
	r := &pgFakeRow{
		id:           args[0].(string),
		subject:      args[1].(string),
		createdMicro: args[4].(int64),
		attempts:     args[5].(int),
	}
	if b, ok := args[2].([]byte); ok {
		r.payload = append([]byte(nil), b...)
	}
	if b, ok := args[3].([]byte); ok {
		r.headers = append([]byte(nil), b...)
	}
	if len(args) > 6 {
		r.origin = args[6].(string) // the scoped INSERT's seventh arg
	}
	return r
}

// applyInsert commits the store's INSERT: an existing row is left as it is
// (the ON CONFLICT update changes no value).
func (f *pgFake) applyInsert(args []any) {
	r := pgFakeRowFromArgs(args)
	if _, ok := f.rows[r.id]; !ok {
		f.rows[r.id] = r
	}
}

// upsert runs the store's INSERT … RETURNING, on tx when non-nil, and returns
// the row the statement hands back. Caller holds f.mu.
func (f *pgFake) upsert(tx *pgFakeTx, args []any) *pgFakeRow {
	r := pgFakeRowFromArgs(args)
	if tx == nil {
		f.applyInsert(args)
		return f.rows[r.id]
	}
	if have, ok := f.rows[r.id]; ok {
		return have
	}
	for _, buffered := range tx.inserts {
		if buffered[0].(string) == r.id {
			return pgFakeRowFromArgs(buffered)
		}
	}
	tx.inserts = append(tx.inserts, args)
	return r
}

// pgFakeStoredRows is the one-row result of the enqueue's RETURNING.
type pgFakeStoredRows struct {
	row      pgFakeRow
	errAfter bool
	n        int
}

func (r *pgFakeStoredRows) Next() bool {
	r.n++
	return r.n == 1
}

func (r *pgFakeStoredRows) Scan(dest ...any) error {
	if len(dest) != 3 {
		return errors.New("fake postgres: the enqueue scans exactly three columns")
	}
	*dest[0].(*string) = r.row.subject
	*dest[1].(*[]byte) = r.row.payload
	*dest[2].(*[]byte) = r.row.headers
	return nil
}

func (r *pgFakeStoredRows) Err() error {
	if r.errAfter && r.n > 1 {
		return errPgFakeInjected
	}
	return nil
}

func (r *pgFakeStoredRows) Close() {}

// errPgNoOrigin is what PostgreSQL answers to a statement naming the origin
// column on a table no origin-scoped store has upgraded.
var errPgNoOrigin = errors.New(`fake postgres: column "origin" does not exist`)

// errPgOriginForbidden marks a statement that named origin on a fake that
// forbids it (see pgFake.forbidOrigin).
var errPgOriginForbidden = errors.New("fake postgres: statement names origin but the store is unscoped")

// checkOrigin vets a statement that names the origin column: forbidden
// outright when forbidOrigin is set, and a missing-column error until the
// column was added (the probe and the ADD COLUMN itself are the exceptions).
// Caller holds f.mu.
func (f *pgFake) checkOrigin(q string) error {
	if !strings.Contains(q, "origin") {
		return nil
	}
	if f.forbidOrigin {
		return errPgOriginForbidden
	}
	if !f.hasOrigin && !strings.HasPrefix(q, "ALTER TABLE outbox ADD COLUMN IF NOT EXISTS origin") &&
		!strings.Contains(q, "pg_attribute") {
		return errPgNoOrigin
	}
	return nil
}

// errPgNoLeaseToken is what PostgreSQL answers to a statement naming the
// lease_token column on a pre-#5439 table EnsureSchema has not upgraded.
var errPgNoLeaseToken = errors.New(`fake postgres: column "lease_token" does not exist`)

// pgFakeTx is the fake ambient pgx transaction: it satisfies
// txmanager.PgxTx and buffers enqueue INSERTs until Commit — the same
// role the concrete pgx.Tx plays in the generated closure.
type pgFakeTx struct {
	f       *pgFake
	inserts [][]any
}

func (t *pgFakeTx) Commit(context.Context) error {
	t.f.mu.Lock()
	defer t.f.mu.Unlock()
	if t.f.failCommit {
		return errPgFakeInjected
	}
	for _, args := range t.inserts {
		t.f.applyInsert(args)
	}
	return nil
}

func (t *pgFakeTx) Rollback(context.Context) error {
	t.inserts = nil
	return nil
}

// exec is the canonical PgExecFunc over the fake. The store runs nothing
// through it inside a transaction (the enqueue is a query), so an ambient one
// is a store bug.
func (f *pgFake) exec(ctx context.Context, q string, args ...any) error {
	if _, ok := txmanager.PgxTxFromContext(ctx); ok {
		return errors.New("fake postgres: unexpected in-tx exec: " + q)
	}
	return f.execPool(q, args)
}

func (f *pgFake) execPool(q string, args []any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execCalls++
	if f.failExecContains != "" && strings.Contains(q, f.failExecContains) {
		return errPgFakeInjected
	}
	if err := f.checkOrigin(q); err != nil {
		return err
	}
	switch {
	case q == "ALTER TABLE outbox ADD COLUMN IF NOT EXISTS origin TEXT NOT NULL DEFAULT ''":
		f.originAlterExecs++
		if !f.hasOrigin { // IF NOT EXISTS: a present column is a no-op
			f.hasOrigin = true
			for _, r := range f.rows {
				r.origin = "" // the column DEFAULT
			}
		}
		return nil
	case strings.HasPrefix(q, "CREATE TABLE IF NOT EXISTS outbox"):
		if !f.tableExists {
			f.tableExists = true
			f.hasLeaseToken = strings.Contains(q, "lease_token")
		}
		return nil
	case q == "ALTER TABLE outbox ADD COLUMN IF NOT EXISTS lease_token TEXT NOT NULL DEFAULT ''":
		f.alterExecs++
		if !f.hasLeaseToken { // IF NOT EXISTS: a present column is a no-op
			f.hasLeaseToken = true
			for _, r := range f.rows {
				r.leaseToken = "" // the column DEFAULT
			}
		}
		return nil
	case strings.HasPrefix(q, "DELETE FROM outbox WHERE id = ANY($1) AND lease_token = $2"):
		if !f.hasLeaseToken {
			return errPgNoLeaseToken
		}
		token := args[1].(string)
		for _, id := range args[0].([]string) {
			if r, ok := f.rows[id]; ok && r.leaseToken == token {
				delete(f.rows, id)
			}
		}
		return nil
	case strings.HasPrefix(q, "UPDATE outbox SET leased_until = 0, lease_token = '' WHERE id = ANY($1) AND lease_token = $2"):
		// Release (#5442): clear the lease, keep Attempts.
		if !f.hasLeaseToken {
			return errPgNoLeaseToken
		}
		token := args[1].(string)
		for _, id := range args[0].([]string) {
			if r, ok := f.rows[id]; ok && r.leaseToken == token {
				r.leasedUntil = 0
				r.leaseToken = ""
			}
		}
		return nil
	case strings.HasPrefix(q, "UPDATE outbox SET leased_until = $3, lease_token = '', attempts = attempts + 1 WHERE id = ANY($1) AND lease_token = $2"):
		if !f.hasLeaseToken {
			return errPgNoLeaseToken
		}
		token := args[1].(string)
		retryAt := args[2].(int64) // next-attempt leased_until, 0 = now (#5440)
		for _, id := range args[0].([]string) {
			if r, ok := f.rows[id]; ok && r.leaseToken == token {
				r.leasedUntil = retryAt
				r.leaseToken = ""
				r.attempts++
			}
		}
		return nil
	case q == "UPDATE outbox SET attempts = 0, leased_until = 0, lease_token = '' WHERE attempts >= $1 AND (lease_token = '' OR leased_until <= $3) AND id = ANY($2)":
		// Unpark (#5593, B19): args are [parkAfter, ids, now]; a row
		// holding a live lease is left alone.
		park := args[0].(int)
		now := args[2].(int64)
		for _, id := range args[1].([]string) {
			if r, ok := f.rows[id]; ok && r.attempts >= park && (r.leaseToken == "" || r.leasedUntil <= now) {
				r.attempts = 0
				r.leasedUntil = 0
				r.leaseToken = ""
			}
		}
		return nil
	default:
		return errors.New("fake postgres: unexpected exec: " + q)
	}
}

// query is the canonical PgQueryFunc over the fake: the enqueue's INSERT
// routes through the ambient transaction; the probes, counts and the claim
// run on the pool. The claim is a single autocommit statement, so the fake
// applies its full semantics atomically under the table lock — exactly
// the atomicity the real UPDATE … SKIP LOCKED … RETURNING has.
func (f *pgFake) query(ctx context.Context, q string, args ...any) (outbox.PgRows, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failQueryContains != "" && strings.Contains(q, f.failQueryContains) {
		return nil, errPgFakeInjected
	}
	if err := f.checkOrigin(q); err != nil {
		return nil, err
	}
	if strings.HasPrefix(q, "INSERT INTO outbox") {
		if !strings.HasSuffix(q, "ON CONFLICT (id) DO UPDATE SET subject = outbox.subject\nRETURNING subject, payload, headers") {
			return nil, errors.New("fake postgres: unexpected insert: " + q)
		}
		var tx *pgFakeTx
		if t, ok := txmanager.PgxTxFromContext(ctx); ok {
			tx, _ = t.(*pgFakeTx)
		}
		return &pgFakeStoredRows{row: *f.upsert(tx, args), errAfter: f.upsertErrAfterRow}, nil
	}
	if q == "SELECT COUNT(*) FROM pg_attribute WHERE attrelid = to_regclass('outbox') AND attname = 'origin' AND NOT attisdropped" {
		var n int64
		if f.hasOrigin {
			n = 1
		}
		return &pgFakeCountRows{n: n}, nil
	}
	if q == "SELECT COUNT(*) FROM outbox WHERE attempts >= $1 AND origin IN ($2, '')" {
		// Scoped ParkedCount: args are [parkAfter, origin].
		park := args[0].(int)
		origin := args[1].(string)
		var n int64
		for _, r := range f.rows {
			if r.attempts >= park && (r.origin == "" || r.origin == origin) {
				n++
			}
		}
		return &pgFakeCountRows{n: n}, nil
	}
	if q == "SELECT COUNT(*) FROM pg_attribute WHERE attrelid = to_regclass('outbox') AND attname = 'lease_token' AND NOT attisdropped" {
		var n int64
		if f.hasLeaseToken {
			n = 1
		}
		return &pgFakeCountRows{n: n}, nil
	}
	if q == "SELECT COUNT(*) FROM outbox WHERE attempts >= $1" {
		// ParkedCount (#5593): args are [parkAfter].
		park := args[0].(int)
		var n int64
		for _, r := range f.rows {
			if r.attempts >= park {
				n++
			}
		}
		return &pgFakeCountRows{n: n}, nil
	}
	if !strings.HasPrefix(q, "WITH picked AS MATERIALIZED (") {
		return nil, errors.New("fake postgres: unexpected query: " + q)
	}
	if !f.hasLeaseToken {
		return nil, errPgNoLeaseToken
	}
	until := args[0].(int64)
	token := args[1].(string)
	now := args[2].(int64)
	park := args[3].(int)
	limit := args[4].(int)
	// The origin-scoped claim adds the origin as $6: own-or-legacy rows only,
	// seven RETURNING columns.
	scoped := strings.Contains(q, "origin = $6")
	origin := ""
	if scoped {
		origin = args[5].(string)
	}

	var claimable []*pgFakeRow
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
	data := make([]pgFakeRow, 0, len(claimable))
	for _, r := range claimable {
		r.leasedUntil = until
		r.leaseToken = token
		data = append(data, *r)
	}
	// Return rows in REVERSE id order: RETURNING order is unspecified in
	// real PostgreSQL, and the store contract requires ascending — so
	// this deliberately exercises the store's own Go-side sort.
	for i, j := 0, len(data)-1; i < j; i, j = i+1, j-1 {
		data[i], data[j] = data[j], data[i]
	}
	return &pgFakeRows{data: data, scanErr: f.scanErr, rowsErr: f.rowsErr, withOrigin: scoped}, nil
}

// pgFakeRows implements outbox.PgRows over copied row values.
type pgFakeRows struct {
	data    []pgFakeRow
	i       int
	closed  bool
	scanErr bool
	rowsErr bool
	// withOrigin: the origin-scoped claim's seventh column.
	withOrigin bool
}

func (r *pgFakeRows) Next() bool {
	if r.rowsErr && r.i == 1 {
		return false
	}
	return r.i < len(r.data)
}

func (r *pgFakeRows) Scan(dest ...any) error {
	if r.scanErr {
		return errPgFakeInjected
	}
	row := r.data[r.i]
	*dest[0].(*string) = row.id
	*dest[1].(*string) = row.subject
	*dest[2].(*[]byte) = row.payload
	*dest[3].(*[]byte) = row.headers
	*dest[4].(*int64) = row.createdMicro
	*dest[5].(*int) = row.attempts
	if r.withOrigin {
		*dest[6].(*string) = row.origin
	} else if len(dest) != 6 {
		return errors.New("fake postgres: an unscoped claim scans exactly six columns")
	}
	r.i++
	return nil
}

func (r *pgFakeRows) Err() error {
	if r.rowsErr && r.i == 1 {
		return errPgFakeInjected
	}
	return nil
}

func (r *pgFakeRows) Close() { r.closed = true }

// pgFakeCountRows is the one-row, one-column result of the lease_token
// column probe.
type pgFakeCountRows struct {
	n    int64
	done bool
}

func (r *pgFakeCountRows) Next() bool {
	if r.done {
		return false
	}
	r.done = true
	return true
}

func (r *pgFakeCountRows) Scan(dest ...any) error {
	*dest[0].(*int64) = r.n
	return nil
}

func (r *pgFakeCountRows) Err() error { return nil }
func (r *pgFakeCountRows) Close()     {}

// pgFakeHarness wires the contract suite to PostgresStore instances over
// fresh fakes, remembering each store's fake so WithTx can open a real
// txmanager transaction whose fake PgxTx the closures route to.
type pgFakeHarness struct {
	mu    sync.Mutex
	fakes map[outbox.Store]*pgFake
	// forbidOrigin makes every fake the harness opens reject any statement
	// naming origin (proves unscoped = zero SQL change).
	forbidOrigin bool
}

func (h *pgFakeHarness) newStore(t *testing.T, ttl time.Duration, opts ...outbox.StoreOption) outbox.Store {
	t.Helper()
	f := newPgFake()
	f.forbidOrigin = h.forbidOrigin
	s := outbox.NewPostgresStore(f.exec, f.query,
		append([]outbox.StoreOption{outbox.WithStoreLeaseTTL(ttl)}, opts...)...)
	if err := s.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	h.mu.Lock()
	h.fakes[s] = f
	h.mu.Unlock()
	return s
}

// newScopedStores opens ONE fake database and builds the origin teeth's three
// stores over it (scoped A, scoped B, unscoped), each running EnsureSchema as
// a booting binary would.
func (h *pgFakeHarness) newScopedStores(t *testing.T, ttl time.Duration, parkAfter int, originA, originB string) (outbox.Store, outbox.Store, outbox.Store) {
	t.Helper()
	f := newPgFake()
	build := func(origin string) outbox.Store {
		opts := []outbox.StoreOption{outbox.WithStoreLeaseTTL(ttl)}
		if parkAfter > 0 {
			opts = append(opts, outbox.WithStoreParkAfter(parkAfter))
		}
		if origin != "" {
			opts = append(opts, outbox.WithStoreOrigin(origin))
		}
		s := outbox.NewPostgresStore(f.exec, f.query, opts...)
		if err := s.EnsureSchema(context.Background()); err != nil {
			t.Fatalf("EnsureSchema (origin %q): %v", origin, err)
		}
		h.mu.Lock()
		h.fakes[s] = f
		h.mu.Unlock()
		return s
	}
	return build(originA), build(originB), build("")
}

// TestPostgresStore_ContractAgainstFakeSeams runs the full exported
// store-contract suite (the same one the live e2e runs against real
// PostgreSQL) with the ambient transaction supplied by a REAL
// txmanager.NewPostgresTxManager whose begin yields the fake PgxTx the
// canonical closures route to — proving the enqueue genuinely joins the
// ambient transaction (rollback discards it).
func TestPostgresStore_ContractAgainstFakeSeams(t *testing.T) {
	h := &pgFakeHarness{fakes: map[outbox.Store]*pgFake{}}
	outboxtest.Run(t, outboxtest.Harness{
		NewStore: func(t *testing.T, ttl time.Duration) outbox.Store {
			return h.newStore(t, ttl)
		},
		WithTx: func(ctx context.Context, s outbox.Store, fn func(ctx context.Context) error) error {
			h.mu.Lock()
			f := h.fakes[s]
			h.mu.Unlock()
			txm := txmanager.NewPostgresTxManager(func(context.Context) (txmanager.PgxTx, error) {
				return &pgFakeTx{f: f}, nil
			})
			return txm.WithTransaction(ctx, fn)
		},
		NewParkingStore: func(t *testing.T, ttl time.Duration, parkAfter int) outbox.Store {
			return h.newStore(t, ttl, outbox.WithStoreParkAfter(parkAfter))
		},
		NewScopedStores: h.newScopedStores,
		RequireScoped:   true,
	})
}

// TestPostgresStore_UnscopedStoreIssuesNoOriginSQL is the mechanical proof of
// "a project that only bumps hexago behaves exactly as today": the whole
// contract suite on UNSCOPED stores over fakes that fail any statement
// naming origin (EnsureSchema, INSERT, claim, scan and ParkedCount).
func TestPostgresStore_UnscopedStoreIssuesNoOriginSQL(t *testing.T) {
	h := &pgFakeHarness{fakes: map[outbox.Store]*pgFake{}, forbidOrigin: true}
	outboxtest.Run(t, outboxtest.Harness{
		NewStore: func(t *testing.T, ttl time.Duration) outbox.Store {
			return h.newStore(t, ttl)
		},
		WithTx: func(ctx context.Context, s outbox.Store, fn func(ctx context.Context) error) error {
			h.mu.Lock()
			f := h.fakes[s]
			h.mu.Unlock()
			txm := txmanager.NewPostgresTxManager(func(context.Context) (txmanager.PgxTx, error) {
				return &pgFakeTx{f: f}, nil
			})
			return txm.WithTransaction(ctx, fn)
		},
		NewParkingStore: func(t *testing.T, ttl time.Duration, parkAfter int) outbox.Store {
			return h.newStore(t, ttl, outbox.WithStoreParkAfter(parkAfter))
		},
	})
}

// TestPostgresStore_NilClosuresPanicActionably mirrors the txmanager
// loud-boot discipline: a nil seam is a wiring bug that must fail at
// construction.
func TestPostgresStore_NilClosuresPanicActionably(t *testing.T) {
	f := newPgFake()
	for name, build := range map[string]func(){
		"nil exec":  func() { outbox.NewPostgresStore(nil, f.query) },
		"nil query": func() { outbox.NewPostgresStore(f.exec, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				p := recover()
				if p == nil {
					t.Fatal("NewPostgresStore did not panic")
					return
				}
				if msg, ok := p.(string); !ok || !strings.Contains(msg, "non-nil exec and query") {
					t.Fatalf("panic message %v not actionable", p)
				}
			}()
			build()
		})
	}
}

// TestPostgresStore_EmptyIDSlicesSkipTheRoundTrip pins the no-op fast
// path: MarkDelivered/Requeue with nothing to do — no ids, or the empty
// lease token no claim ever stamps (#5439) — must not call the database
// at all.
func TestPostgresStore_EmptyIDSlicesSkipTheRoundTrip(t *testing.T) {
	f := newPgFake()
	s := outbox.NewPostgresStore(f.exec, f.query)
	ctx := context.Background()
	if err := s.MarkDelivered(ctx, "tok", nil); err != nil {
		t.Fatalf("MarkDelivered(nil): %v", err)
	}
	if err := s.Requeue(ctx, "tok", nil, 0); err != nil {
		t.Fatalf("Requeue(nil): %v", err)
	}
	if err := s.MarkDelivered(ctx, "", []string{"r1"}); err != nil {
		t.Fatalf("MarkDelivered(empty token): %v", err)
	}
	if err := s.Requeue(ctx, "", []string{"r1"}, 0); err != nil {
		t.Fatalf("Requeue(empty token): %v", err)
	}
	if err := s.Release(ctx, "tok", nil); err != nil {
		t.Fatalf("Release(nil): %v", err)
	}
	if err := s.Release(ctx, "", []string{"r1"}); err != nil {
		t.Fatalf("Release(empty token): %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.execCalls != 0 {
		t.Fatalf("empty-id calls hit the database %d times, want 0", f.execCalls)
	}
}

// TestPostgresStore_ErrorPathsWrapAndSurface fault-injects each
// statement and asserts the store surfaces (never swallows) the seam
// error with an operation-identifying wrap.
func TestPostgresStore_ErrorPathsWrapAndSurface(t *testing.T) {
	ctx := context.Background()
	newStore := func(t *testing.T) (*pgFake, outbox.Store) {
		t.Helper()
		f := newPgFake()
		return f, outbox.NewPostgresStore(f.exec, f.query)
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
		err := s.(*outbox.PostgresStore).EnsureSchema(ctx)
		if !errors.Is(err, errPgFakeInjected) || !strings.Contains(err.Error(), "ensure schema") {
			t.Fatalf("EnsureSchema error = %v", err)
		}
	})
	t.Run("Enqueue", func(t *testing.T) {
		f, s := newStore(t)
		f.failQueryContains = "INSERT INTO outbox"
		err := s.Enqueue(ctx, outbox.Record{ID: "r1", CreatedAt: time.Now()})
		if !errors.Is(err, errPgFakeInjected) || !strings.Contains(err.Error(), "enqueue r1") {
			t.Fatalf("Enqueue error = %v", err)
		}
	})
	t.Run("ClaimQuery", func(t *testing.T) {
		f, s := newStore(t)
		f.failQueryContains = "SKIP LOCKED"
		if _, err := s.Claim(ctx, 1); !errors.Is(err, errPgFakeInjected) || !strings.Contains(err.Error(), "postgres claim") {
			t.Fatalf("Claim error = %v", err)
		}
	})
	t.Run("ClaimScan", func(t *testing.T) {
		f, s := newStore(t)
		seed(t, s)
		f.scanErr = true
		if _, err := s.Claim(ctx, 1); !errors.Is(err, errPgFakeInjected) || !strings.Contains(err.Error(), "claim scan") {
			t.Fatalf("Claim scan error = %v", err)
		}
	})
	t.Run("ClaimRowsErr", func(t *testing.T) {
		f, s := newStore(t)
		seed(t, s)
		if err := s.Enqueue(ctx, outbox.Record{ID: "r2", Subject: "e", CreatedAt: time.Now()}); err != nil {
			t.Fatalf("seed r2: %v", err)
		}
		f.rowsErr = true
		if _, err := s.Claim(ctx, 2); !errors.Is(err, errPgFakeInjected) || !strings.Contains(err.Error(), "claim rows") {
			t.Fatalf("Claim rows error = %v", err)
		}
	})
	t.Run("ClaimBadHeaders", func(t *testing.T) {
		f, s := newStore(t)
		f.mu.Lock()
		f.rows["bad"] = &pgFakeRow{id: "bad", subject: "e", headers: []byte("{not json")}
		f.mu.Unlock()
		if _, err := s.Claim(ctx, 1); err == nil || !strings.Contains(err.Error(), "decode headers") {
			t.Fatalf("Claim bad-headers error = %v", err)
		}
	})
	t.Run("MarkDelivered", func(t *testing.T) {
		f, s := newStore(t)
		f.failExecContains = "DELETE FROM outbox"
		if err := s.MarkDelivered(ctx, "tok", []string{"r1"}); !errors.Is(err, errPgFakeInjected) || !strings.Contains(err.Error(), "mark delivered") {
			t.Fatalf("MarkDelivered error = %v", err)
		}
	})
	t.Run("Requeue", func(t *testing.T) {
		f, s := newStore(t)
		f.failExecContains = "attempts = attempts + 1"
		if err := s.Requeue(ctx, "tok", []string{"r1"}, 0); !errors.Is(err, errPgFakeInjected) || !strings.Contains(err.Error(), "requeue") {
			t.Fatalf("Requeue error = %v", err)
		}
	})
	t.Run("Release", func(t *testing.T) {
		f, s := newStore(t)
		f.failExecContains = "SET leased_until = 0, lease_token = ''"
		if err := s.Release(ctx, "tok", []string{"r1"}); !errors.Is(err, errPgFakeInjected) || !strings.Contains(err.Error(), "release") {
			t.Fatalf("Release error = %v", err)
		}
	})
	t.Run("EnsureSchemaProbe", func(t *testing.T) {
		f, s := newStore(t)
		f.failQueryContains = "pg_attribute"
		err := s.(*outbox.PostgresStore).EnsureSchema(ctx)
		if !errors.Is(err, errPgFakeInjected) || !strings.Contains(err.Error(), "probe lease_token") {
			t.Fatalf("EnsureSchema probe error = %v", err)
		}
	})
	t.Run("EnsureSchemaAddColumn", func(t *testing.T) {
		f, s := newStore(t)
		f.tableExists = true // a pre-#5439 table: no lease_token column
		f.hasLeaseToken = false
		f.failExecContains = "ALTER TABLE"
		err := s.(*outbox.PostgresStore).EnsureSchema(ctx)
		if !errors.Is(err, errPgFakeInjected) || !strings.Contains(err.Error(), "add lease_token") {
			t.Fatalf("EnsureSchema add-column error = %v", err)
		}
	})
}

// TestPostgresStore_EnsureSchemaAddsLeaseTokenToLegacyTable pins the
// in-place upgrade of an outbox table an older hexago runtime created
// (#5439): no lease_token column, one pending row. Claims fail on it until
// EnsureSchema adds the column; across two boots the ALTER runs only once
// (the probe keeps the steady-state boot free of the ALTER's ACCESS
// EXCLUSIVE lock), and the old row then claims and marks normally.
func TestPostgresStore_EnsureSchemaAddsLeaseTokenToLegacyTable(t *testing.T) {
	ctx := context.Background()
	f := newPgFake()
	f.tableExists = true
	f.hasLeaseToken = false
	f.rows["legacy-1"] = &pgFakeRow{id: "legacy-1", subject: "e", createdMicro: time.Now().UnixMicro()}
	s := outbox.NewPostgresStore(f.exec, f.query)

	if _, err := s.Claim(ctx, 1); !errors.Is(err, errPgNoLeaseToken) {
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

// TestPostgresStore_ClaimSQLPicksIdsOnce pins the #5728 design property
// at the SQL level: the claim must pick its ids in a MATERIALIZED CTE
// (the LIMIT subquery runs exactly once) and must NOT use the
// `id IN (SELECT … LIMIT … FOR UPDATE SKIP LOCKED)` form, whose
// nested-loop semi-join plan re-runs the subquery per outer row and
// updates more rows than LIMIT. This shape test is the regression pin and needs no
// database; the DSN-gated Postgres e2e is only a smoke check, since it
// does not force a nested-loop plan.
func TestPostgresStore_ClaimSQLPicksIdsOnce(t *testing.T) {
	// Both statements are pinned: the unscoped one and the origin-scoped one
	// (WithStoreOrigin), which carries the origin predicate inside the CTE.
	for _, tc := range []struct {
		name   string
		opts   []outbox.StoreOption
		scoped bool
	}{
		{"unscoped", nil, false},
		{"scoped", []outbox.StoreOption{outbox.WithStoreOrigin("svc-a")}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var claimSQL string
			query := func(_ context.Context, q string, _ ...any) (outbox.PgRows, error) {
				claimSQL = q
				return &pgFakeRows{}, nil
			}
			s := outbox.NewPostgresStore(newPgFake().exec, query, tc.opts...)
			if _, err := s.Claim(context.Background(), 2); err != nil {
				t.Fatalf("Claim: %v", err)
			}
			norm := strings.Join(strings.Fields(claimSQL), " ")
			if !strings.Contains(norm, "WITH picked AS MATERIALIZED (") {
				t.Fatalf("claim SQL must pick ids in a MATERIALIZED CTE, got: %s", norm)
			}
			if inSubquery.MatchString(norm) {
				t.Fatalf("claim SQL must not use an IN (SELECT … LIMIT …) subquery (#5728), got: %s", norm)
			}
			if tc.scoped {
				// The origin predicate belongs inside the CTE's WHERE, not in
				// the outer UPDATE: it is what bounds the picked set.
				cte, _, found := strings.Cut(norm, ") UPDATE outbox o")
				if !found || !strings.Contains(cte, "(origin = $6 OR origin = '')") {
					t.Fatalf("scoped claim SQL must filter origin inside the picked CTE, got: %s", norm)
				}
			}
		})
	}
}
