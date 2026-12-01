package outbox

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// sqliteSchemaSQL is the outbox table DDL for SQLite — applied by
// [SQLiteStore.EnsureSchema] at boot before the relay starts, exactly
// like the `auto_fill: sequence` side-table precedent (idempotent
// CREATE TABLE IF NOT EXISTS on first boot; no migration file). No
// secondary index: claims order by the `id` primary key, and the table
// stays near-empty by design (delivered rows are deleted).
const sqliteSchemaSQL = `CREATE TABLE IF NOT EXISTS outbox (
	id           TEXT PRIMARY KEY,
	subject      TEXT NOT NULL,
	payload      BLOB,
	headers      BLOB,
	created_at   INTEGER NOT NULL,
	attempts     INTEGER NOT NULL DEFAULT 0,
	leased_until INTEGER NOT NULL DEFAULT 0,
	lease_token  TEXT NOT NULL DEFAULT ''
)`

// sqliteLeaseTokenProbeSQL counts the lease_token column on an existing
// outbox table: 0 on a table created before #5439.
const sqliteLeaseTokenProbeSQL = `SELECT COUNT(*) FROM pragma_table_info('outbox') WHERE name = 'lease_token'`

// sqliteAddLeaseTokenSQL adds the #5439 lease_token column to a
// pre-#5439 outbox table in place; the literal DEFAULT gives every
// existing row the "never claimed" token.
const sqliteAddLeaseTokenSQL = `ALTER TABLE outbox ADD COLUMN lease_token TEXT NOT NULL DEFAULT ''`

// sqliteInsertSQL is the enqueue: it inserts the record or, when the ID
// exists, rewrites subject with its own value, which changes nothing but makes
// RETURNING hand back the stored row for Enqueue to compare (#5930). A new row
// takes the lease columns' defaults.
const sqliteInsertSQL = `INSERT INTO outbox (id, subject, payload, headers, created_at, attempts, leased_until)
VALUES (?, ?, ?, ?, ?, ?, 0)
ON CONFLICT(id) DO UPDATE SET subject = outbox.subject
RETURNING subject, payload, headers`

// sqliteClaimSQL leases up to LIMIT pending rows in one atomic
// statement: the IN-subquery selects the claimable ids (unleased or
// lease-expired, not parked) in ascending id order, the UPDATE stamps
// the new lease, and RETURNING hands back the claimed rows — no
// SELECT-then-UPDATE window, so there is nothing for a concurrent
// claimer to race even without SKIP LOCKED (which SQLite does not have
// and, being single-writer, does not need: concurrent claim UPDATEs
// serialize at the driver). The UPDATE also stamps this claim's lease
// token (#5439), which the caller's MarkDelivered/Requeue must present.
//
// Args: new leased_until, lease token, now, parkAfter, parkAfter, limit.
const sqliteClaimSQL = `UPDATE outbox SET leased_until = ?, lease_token = ?
WHERE id IN (
	SELECT id FROM outbox
	WHERE leased_until <= ? AND (? <= 0 OR attempts < ?)
	ORDER BY id
	LIMIT ?
)
RETURNING id, subject, payload, headers, created_at, attempts`

// sqliteOriginProbeSQL counts the origin column on an existing outbox
// table: 0 until an origin-scoped store ([WithStoreOrigin]) has upgraded it.
// An unscoped store never runs it.
const sqliteOriginProbeSQL = `SELECT COUNT(*) FROM pragma_table_info('outbox') WHERE name = 'origin'`

// sqliteAddOriginSQL adds the origin column in place; the literal DEFAULT
// gives every existing row the unstamped "legacy" origin a scoped store may
// claim.
const sqliteAddOriginSQL = `ALTER TABLE outbox ADD COLUMN origin TEXT NOT NULL DEFAULT ''`

// sqliteScopedInsertSQL is the origin-scoped enqueue: sqliteInsertSQL plus
// the origin, written at INSERT only, so an existing id keeps the origin of
// its first insert.
const sqliteScopedInsertSQL = `INSERT INTO outbox (id, subject, payload, headers, created_at, attempts, leased_until, origin)
VALUES (?, ?, ?, ?, ?, ?, 0, ?)
ON CONFLICT(id) DO UPDATE SET subject = outbox.subject
RETURNING subject, payload, headers`

// sqliteScopedClaimSQL is sqliteClaimSQL for an origin-scoped store: the
// subquery adds an origin IN (own, empty) predicate (own records plus unstamped legacy ones)
// and RETURNING adds origin.
//
// Args: new leased_until, lease token, now, parkAfter, parkAfter, origin, limit.
const sqliteScopedClaimSQL = `UPDATE outbox SET leased_until = ?, lease_token = ?
WHERE id IN (
	SELECT id FROM outbox
	WHERE leased_until <= ? AND (? <= 0 OR attempts < ?) AND origin IN (?, '')
	ORDER BY id
	LIMIT ?
)
RETURNING id, subject, payload, headers, created_at, attempts, origin`

// SQLiteStore is the SQLite-backed [Store]. It persists outbox records
// in an `outbox` table inside the service's own SQLite database, so an
// enqueue on the ambient transaction of the store's own *sql.DB (via
// [txmanager.SQLTxFor]) commits or rolls back atomically with the business
// write. Under only another database's transaction Enqueue writes nothing
// and returns [ErrForeignTx] (#5916).
//
// Claim is a single UPDATE … RETURNING statement (see the concurrency
// note on the claim SQL above): SQLite's single-writer model makes the
// lease-column UPDATE atomic without `FOR UPDATE SKIP LOCKED`, which
// SQLite does not support. Under a busy database a claim can surface
// SQLITE_BUSY like any other write — configure the driver's
// busy-timeout pragma (the generated projects do) so claims wait
// instead of failing.
//
// Times are compared against the Go clock (unix microseconds), never
// SQLite's — see the column-encoding note on the shared SQL core.
type SQLiteStore struct {
	core sqlCore
}

var _ Store = (*SQLiteStore)(nil)

// NewSQLiteStore builds a [SQLiteStore] over the service's database/sql
// pool (modernc.org/sqlite in Hexago-generated projects — the driver is
// the generated project's dependency; this package speaks only
// database/sql). Call [SQLiteStore.EnsureSchema] once at boot, before
// the relay starts. Panics with an actionable message when db is nil.
func NewSQLiteStore(db *sql.DB, opts ...StoreOption) *SQLiteStore {
	return &SQLiteStore{core: newSQLCore(db, sqliteInsertSQL, sqliteScopedInsertSQL, opts)}
}

// EnsureSchema creates the outbox table if it does not exist yet, and
// adds the lease_token column (#5439) to a table an older hexago runtime
// created — idempotent, called at boot before the relay starts (the
// `auto_fill: sequence` side-table precedent). An existing project picks
// the column up on its first boot after bumping the hexago module; no
// regeneration or migration file is involved. A store built with
// [WithStoreOrigin] also adds the origin column (probe, then ALTER, the same
// concurrent-replica-safe way); an unscoped store issues no origin statement
// at all.
func (s *SQLiteStore) EnsureSchema(ctx context.Context) error {
	if _, err := s.core.db.ExecContext(ctx, sqliteSchemaSQL); err != nil {
		return fmt.Errorf("outbox: sqlite ensure schema: %w", err)
	}
	if err := s.core.ensureColumn(ctx, sqliteLeaseTokenProbeSQL, sqliteAddLeaseTokenSQL); err != nil {
		return fmt.Errorf("outbox: sqlite ensure schema: add lease_token: %w", err)
	}
	if s.core.origin != "" {
		if err := s.core.ensureColumn(ctx, sqliteOriginProbeSQL, sqliteAddOriginSQL); err != nil {
			return fmt.Errorf("outbox: sqlite ensure schema: add origin: %w", err)
		}
	}
	return nil
}

// Enqueue persists rec on the transaction of the store's own *sql.DB when
// ctx carries one (read back via [txmanager.SQLTxFor], even below another
// database's scope), so a rolled-back business transaction erases the
// record and a committed one leaves exactly one row. It writes on the bare
// pool only when ctx carries no database/sql transaction at all. When ctx
// carries only another database's transaction it writes nothing and returns
// an error wrapping [ErrForeignTx] (#5916). A pending record is immutable: an
// identical re-enqueue of its ID changes nothing, and different content
// returns an error wrapping [ErrRecordConflict] (#5930, see [Store.Enqueue]).
// The statement needs RETURNING (SQLite 3.35+).
func (s *SQLiteStore) Enqueue(ctx context.Context, rec Record) error {
	if err := s.enqueue(ctx, rec); err != nil {
		return fmt.Errorf("outbox: enqueue %s: %w", rec.ID, err)
	}
	return nil
}

// enqueue runs the one-statement insert-and-read-back of [SQLiteStore.Enqueue].
func (s *SQLiteStore) enqueue(ctx context.Context, rec Record) error {
	args, headers, err := s.core.insertArgs(rec)
	if err != nil {
		return err
	}
	tx, err := s.core.ambientTx(ctx)
	if err != nil {
		return err
	}
	query := s.core.db.QueryContext
	if tx != nil {
		query = tx.QueryContext
	}
	rows, err := query(ctx, s.core.insertSQL, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	return checkUpsertedRow(rows, rec, headers)
}

// Claim leases up to n pending records under a fresh lease token and
// returns them in ascending ID order, each carrying the token — one
// atomic UPDATE … RETURNING per call. Returns an empty slice when
// nothing is claimable.
func (s *SQLiteStore) Claim(ctx context.Context, n int) ([]Record, error) {
	if n <= 0 {
		return nil, nil
	}
	now := s.core.now()
	token := newLeaseToken()
	if s.core.origin != "" {
		rows, err := s.core.db.QueryContext(ctx, sqliteScopedClaimSQL,
			now.Add(s.core.leaseTTL).UnixMicro(), token, now.UnixMicro(),
			s.core.parkAfter, s.core.parkAfter, s.core.origin, n)
		if err != nil {
			return nil, fmt.Errorf("outbox: sqlite claim: %w", err)
		}
		return scanClaimRowsOrigin(rows, token)
	}
	rows, err := s.core.db.QueryContext(ctx, sqliteClaimSQL,
		now.Add(s.core.leaseTTL).UnixMicro(), token, now.UnixMicro(),
		s.core.parkAfter, s.core.parkAfter, n)
	if err != nil {
		return nil, fmt.Errorf("outbox: sqlite claim: %w", err)
	}
	return scanClaimRows(rows, token)
}

// MarkDelivered terminally removes the records with these ids still
// leased under leaseToken (idempotent; unknown or no-longer-owned ids
// are ignored).
func (s *SQLiteStore) MarkDelivered(ctx context.Context, leaseToken string, ids []string) error {
	return s.core.MarkDelivered(ctx, leaseToken, ids)
}

// Requeue releases the ids still leased under leaseToken, bumps their
// Attempts and hides them until retryAfter has passed (#5440; unknown,
// delivered or no-longer-owned ids are ignored).
func (s *SQLiteStore) Requeue(ctx context.Context, leaseToken string, ids []string, retryAfter time.Duration) error {
	return s.core.Requeue(ctx, leaseToken, ids, retryAfter)
}

// Release clears the lease on the ids still leased under leaseToken
// without bumping their Attempts (#5442; unknown, delivered or
// no-longer-owned ids are ignored).
func (s *SQLiteStore) Release(ctx context.Context, leaseToken string, ids []string) error {
	return s.core.Release(ctx, leaseToken, ids)
}
