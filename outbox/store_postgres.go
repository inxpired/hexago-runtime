package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

// pgSchemaSQL is the outbox table DDL for PostgreSQL — applied by
// [PostgresStore.EnsureSchema] at boot before the relay starts,
// mirroring the `auto_fill: sequence` side-table precedent (idempotent
// CREATE TABLE IF NOT EXISTS; no migration file). No secondary index:
// claims order by the `id` primary key and the table stays near-empty
// by design (delivered rows are deleted).
const pgSchemaSQL = `CREATE TABLE IF NOT EXISTS outbox (
	id           TEXT PRIMARY KEY,
	subject      TEXT NOT NULL,
	payload      BYTEA,
	headers      BYTEA,
	created_at   BIGINT NOT NULL,
	attempts     INTEGER NOT NULL DEFAULT 0,
	leased_until BIGINT NOT NULL DEFAULT 0,
	lease_token  TEXT NOT NULL DEFAULT ''
)`

// pgLeaseTokenProbeSQL counts the lease_token column on the outbox table
// the unqualified name resolves to (to_regclass follows search_path
// exactly like the store's own statements): 0 on a table created before
// #5439.
const pgLeaseTokenProbeSQL = `SELECT COUNT(*) FROM pg_attribute WHERE attrelid = to_regclass('outbox') AND attname = 'lease_token' AND NOT attisdropped`

// pgAddLeaseTokenSQL adds the #5439 lease_token column to a pre-#5439
// outbox table in place (a metadata-only add on PostgreSQL 11+, the
// literal DEFAULT giving every existing row the "never claimed" token).
// IF NOT EXISTS makes a concurrent replica's simultaneous add a no-op.
// It runs only when the probe found the column missing: an ALTER takes
// an ACCESS EXCLUSIVE lock even when it has nothing to do, which on every
// boot would queue a peer replica's outbox writes behind it.
const pgAddLeaseTokenSQL = `ALTER TABLE outbox ADD COLUMN IF NOT EXISTS lease_token TEXT NOT NULL DEFAULT ''`

// pgOriginProbeSQL counts the origin column on the outbox table (same
// to_regclass resolution as pgLeaseTokenProbeSQL): 0 until an origin-scoped
// store ([WithStoreOrigin]) has upgraded it. An unscoped store never runs it.
const pgOriginProbeSQL = `SELECT COUNT(*) FROM pg_attribute WHERE attrelid = to_regclass('outbox') AND attname = 'origin' AND NOT attisdropped`

// pgAddOriginSQL adds the origin column in place (metadata-only on
// PostgreSQL 11+; the literal DEFAULT gives every existing row the unstamped
// "legacy" origin a scoped store may claim). IF NOT EXISTS makes a concurrent
// replica's simultaneous add a no-op; it runs only when the probe found the
// column missing, like pgAddLeaseTokenSQL.
const pgAddOriginSQL = `ALTER TABLE outbox ADD COLUMN IF NOT EXISTS origin TEXT NOT NULL DEFAULT ''`

// pgScopedInsertSQL is the origin-scoped enqueue: pgInsertSQL plus the origin
// ($7), written at INSERT only, so an existing id keeps the origin of its
// first insert.
const pgScopedInsertSQL = `INSERT INTO outbox (id, subject, payload, headers, created_at, attempts, leased_until, origin)
VALUES ($1, $2, $3, $4, $5, $6, 0, $7)
ON CONFLICT (id) DO UPDATE SET subject = outbox.subject
RETURNING subject, payload, headers`

// pgScopedClaimSQL is pgClaimSQL for an origin-scoped store: the picked CTE
// adds the own-or-legacy origin predicate and RETURNING adds origin. It keeps
// pgClaimSQL's MATERIALIZED-CTE shape (#5728: never an `id IN (SELECT … LIMIT
// … FOR UPDATE SKIP LOCKED)` subquery, whose semi-join plan can claim more
// than LIMIT rows); the predicate is two equality tests joined by OR rather
// than an origin-IN list, so the statement carries no `IN (` at all.
//
// Args: new leased_until, lease token, now, parkAfter, limit, origin.
const pgScopedClaimSQL = `WITH picked AS MATERIALIZED (
	SELECT id FROM outbox
	WHERE leased_until <= $3 AND ($4 <= 0 OR attempts < $4) AND (origin = $6 OR origin = '')
	ORDER BY id
	LIMIT $5
	FOR UPDATE SKIP LOCKED
)
UPDATE outbox o SET leased_until = $1, lease_token = $2
FROM picked
WHERE o.id = picked.id
RETURNING o.id, o.subject, o.payload, o.headers, o.created_at, o.attempts, o.origin`

// pgInsertSQL is the enqueue: it inserts the record or, when the ID exists,
// rewrites subject with its own value, which changes nothing but makes
// RETURNING hand back the stored row for Enqueue to compare (#5930). A new row
// takes the lease columns' defaults.
const pgInsertSQL = `INSERT INTO outbox (id, subject, payload, headers, created_at, attempts, leased_until)
VALUES ($1, $2, $3, $4, $5, $6, 0)
ON CONFLICT (id) DO UPDATE SET subject = outbox.subject
RETURNING subject, payload, headers`

// pgClaimSQL leases up to LIMIT pending rows in one atomic statement —
// the canonical PostgreSQL job-queue shape: the picked CTE selects the
// claimable ids ascending under FOR UPDATE SKIP LOCKED (a concurrent
// claimer skips — never blocks on or double-serves — rows this
// statement has locked), the UPDATE stamps the lease and this claim's
// lease token (#5439), and RETURNING hands back the claimed rows. One
// statement, autocommit: no explicit transaction to manage and no
// SELECT-then-UPDATE window.
//
// The ids are picked by a MATERIALIZED CTE joined with FROM, never an
// `id IN (SELECT … LIMIT … FOR UPDATE SKIP LOCKED)` subquery (#5728):
// the planner may turn that IN into a nested-loop semi-join that
// re-runs the LIMIT subquery per outer row, and on a re-run the rows
// this statement already updated are skipped, so a further row is
// picked and Claim(n) returns more than n records. MATERIALIZED
// (PostgreSQL 12+) guarantees the subquery runs exactly once.
//
// Args: new leased_until, lease token, now, parkAfter, limit.
const pgClaimSQL = `WITH picked AS MATERIALIZED (
	SELECT id FROM outbox
	WHERE leased_until <= $3 AND ($4 <= 0 OR attempts < $4)
	ORDER BY id
	LIMIT $5
	FOR UPDATE SKIP LOCKED
)
UPDATE outbox o SET leased_until = $1, lease_token = $2
FROM picked
WHERE o.id = picked.id
RETURNING o.id, o.subject, o.payload, o.headers, o.created_at, o.attempts`

// pgMarkDeliveredSQL terminally deletes delivered rows still leased
// under the caller's token; ids bind as one text-array argument (pgx
// encodes a Go []string natively), the token as the second.
const pgMarkDeliveredSQL = `DELETE FROM outbox WHERE id = ANY($1) AND lease_token = $2`

// pgRequeueSQL releases the rows still leased under the caller's token
// (clearing the token), bumps Attempts and stamps the next-attempt time
// (#5440); ids bind as one text-array argument, the token as the second,
// the next-attempt leased_until as the third.
const pgRequeueSQL = `UPDATE outbox SET leased_until = $3, lease_token = '', attempts = attempts + 1 WHERE id = ANY($1) AND lease_token = $2`

// pgReleaseSQL clears the lease and its token on the rows still leased
// under the caller's token, leaving Attempts untouched (#5442); ids bind
// as one text-array argument, the token as the second.
const pgReleaseSQL = `UPDATE outbox SET leased_until = 0, lease_token = '' WHERE id = ANY($1) AND lease_token = $2`

// PgRows is the minimal row-iteration contract [PgQueryFunc] returns.
// pgx.Rows satisfies it structurally (Next/Scan/Err/Close are a subset
// of the pgx.Rows interface with driver-free signatures), so the
// generated closure simply returns the pgx result — this package never
// imports pgx (the same module-boundary discipline as
// [txmanager.PgxBeginFunc]).
type PgRows interface {
	// Next advances to the next row, reporting false when none remain
	// (or on error — check Err after the loop).
	Next() bool
	// Scan copies the current row's columns into dest.
	Scan(dest ...any) error
	// Err returns the error, if any, that terminated iteration.
	Err() error
	// Close releases the result set. Safe to call multiple times.
	Close()
}

// PgExecFunc executes a statement with its args, discarding the result
// tag. The canonical closure the composition root supplies routes through
// the AMBIENT pgx transaction when ctx carries one (via
// [txmanager.PgxTxFromContext], type-asserted to the concrete pgx.Tx the
// generated project imports) and falls back to the bare *pgxpool.Pool
// otherwise:
//
//	exec := func(ctx context.Context, sql string, args ...any) error {
//		if t, ok := txmanager.PgxTxFromContext(ctx); ok {
//			if tx, ok := t.(pgx.Tx); ok {
//				_, err := tx.Exec(ctx, sql, args...)
//				return err
//			}
//		}
//		_, err := pool.Exec(ctx, sql, args...)
//		return err
//	}
type PgExecFunc func(ctx context.Context, sql string, args ...any) error

// PgQueryFunc runs a query with its args and returns the rows. It MUST route
// through the ambient transaction the way [PgExecFunc] does:
// [PostgresStore.Enqueue] writes through this closure (its INSERT returns the
// stored row), so that routing is what makes the enqueue atomic with the
// business write. A closure that always uses the pool commits the record even
// when the business transaction rolls back.
//
//	query := func(ctx context.Context, sql string, args ...any) (outbox.PgRows, error) {
//		if t, ok := txmanager.PgxTxFromContext(ctx); ok {
//			if tx, ok := t.(pgx.Tx); ok {
//				return tx.Query(ctx, sql, args...)
//			}
//		}
//		return pool.Query(ctx, sql, args...)
//	}
//
// (returning the pgx.Rows directly is legal — it satisfies [PgRows]).
type PgQueryFunc func(ctx context.Context, sql string, args ...any) (PgRows, error)

// PostgresStore is the PostgreSQL-backed [Store]. It persists outbox
// records in an `outbox` table inside the service's own database, so an
// enqueue on the ambient transaction (via the [PgQueryFunc] closure's
// [txmanager.PgxTxFromContext] routing) commits or rolls back atomically
// with the business write.
//
// It speaks to pgx only through the [PgExecFunc]/[PgQueryFunc]/[PgRows]
// seams so the hexago module never depends on pgx — the generated
// project (which imports pgx) supplies the two closures over its
// *pgxpool.Pool (mirrors the pgx-free [txmanager.PgxBeginFunc]
// discipline).
//
// Claim is a single autocommit UPDATE … FOR UPDATE SKIP LOCKED …
// RETURNING statement, so concurrent relay replicas partition the
// pending set without blocking or double-serving. Times are compared
// against the Go clock (unix microseconds), never the database
// server's — see the column-encoding note on the shared SQL core.
type PostgresStore struct {
	exec  PgExecFunc
	query PgQueryFunc
	storeConfig
}

var _ Store = (*PostgresStore)(nil)

// NewPostgresStore builds a [PostgresStore] over the exec/query closures
// the composition root supplies (see [PgExecFunc] and [PgQueryFunc] for
// the canonical pgxpool closures). Call [PostgresStore.EnsureSchema]
// once at boot, before the relay starts. Panics with an actionable
// message when either closure is nil.
func NewPostgresStore(exec PgExecFunc, query PgQueryFunc, opts ...StoreOption) *PostgresStore {
	if exec == nil || query == nil {
		panic("outbox: NewPostgresStore requires non-nil exec and query closures")
	}
	s := &PostgresStore{exec: exec, query: query, storeConfig: defaultStoreConfig()}
	for _, o := range opts {
		o(&s.storeConfig)
	}
	return s
}

// EnsureSchema creates the outbox table if it does not exist yet, and
// adds the lease_token column (#5439) to a table an older hexago runtime
// created — idempotent, called at boot before the relay starts (the
// `auto_fill: sequence` side-table precedent). An existing project picks
// the column up on its first boot after bumping the hexago module; no
// regeneration or migration file is involved. A store built with
// [WithStoreOrigin] also adds the origin column (probe, then ALTER ... IF
// NOT EXISTS); an unscoped store issues no origin statement at all.
func (s *PostgresStore) EnsureSchema(ctx context.Context) error {
	if err := s.exec(ctx, pgSchemaSQL); err != nil {
		return fmt.Errorf("outbox: postgres ensure schema: %w", err)
	}
	has, err := s.columnExists(ctx, pgLeaseTokenProbeSQL)
	if err != nil {
		return fmt.Errorf("outbox: postgres ensure schema: probe lease_token: %w", err)
	}
	if !has {
		if err := s.exec(ctx, pgAddLeaseTokenSQL); err != nil {
			return fmt.Errorf("outbox: postgres ensure schema: add lease_token: %w", err)
		}
	}
	if s.origin != "" {
		has, err := s.columnExists(ctx, pgOriginProbeSQL)
		if err != nil {
			return fmt.Errorf("outbox: postgres ensure schema: probe origin: %w", err)
		}
		if !has {
			if err := s.exec(ctx, pgAddOriginSQL); err != nil {
				return fmt.Errorf("outbox: postgres ensure schema: add origin: %w", err)
			}
		}
	}
	return nil
}

// columnExists runs a COUNT(*) column probe (pgLeaseTokenProbeSQL,
// pgOriginProbeSQL) and reports whether it counted the column.
func (s *PostgresStore) columnExists(ctx context.Context, probeSQL string) (bool, error) {
	rows, err := s.query(ctx, probeSQL)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var n int64
	if rows.Next() {
		if err := rows.Scan(&n); err != nil {
			return false, err
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return n > 0, nil
}

// Enqueue persists rec, writing on the ambient pgx transaction in ctx
// (through the QUERY closure's txmanager routing: the statement returns the
// stored row) and falling back to the bare pool outside one — so a
// rolled-back business transaction erases the record and a committed one
// leaves exactly one row. A pending record is immutable: an identical
// re-enqueue of its ID changes nothing, and different content returns an
// error wrapping [ErrRecordConflict] (#5930, see [Store.Enqueue]).
func (s *PostgresStore) Enqueue(ctx context.Context, rec Record) error {
	if err := s.enqueue(ctx, rec); err != nil {
		return fmt.Errorf("outbox: enqueue %s: %w", rec.ID, err)
	}
	return nil
}

// enqueue runs the one-statement insert-and-read-back of
// [PostgresStore.Enqueue].
func (s *PostgresStore) enqueue(ctx context.Context, rec Record) error {
	headers, err := marshalHeaders(rec.Headers)
	if err != nil {
		return fmt.Errorf("encode headers: %w", err)
	}
	args := []any{
		rec.ID, rec.Subject, rec.Payload, headers,
		rec.CreatedAt.UTC().UnixMicro(), rec.Attempts,
	}
	insert := pgInsertSQL
	if s.origin != "" {
		// A scoped store stamps ITS OWN origin and ignores rec.Origin (output
		// only), so a caller cannot write a record for another binary.
		insert = pgScopedInsertSQL
		args = append(args, s.origin)
	}
	rows, err := s.query(ctx, insert, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	return checkUpsertedRow(rows, rec, headers)
}

// Claim leases up to n pending records under a fresh lease token and
// returns them in ascending ID order, each carrying the token — one
// atomic UPDATE … SKIP LOCKED … RETURNING per call, on the bare pool.
// Returns an empty slice when nothing is claimable.
func (s *PostgresStore) Claim(ctx context.Context, n int) ([]Record, error) {
	if n <= 0 {
		return nil, nil
	}
	now := s.now()
	token := newLeaseToken()
	if s.origin != "" {
		rows, err := s.query(ctx, pgScopedClaimSQL,
			now.Add(s.leaseTTL).UnixMicro(), token, now.UnixMicro(), s.parkAfter, n, s.origin)
		if err != nil {
			return nil, fmt.Errorf("outbox: postgres claim: %w", err)
		}
		return pgScanClaim(rows, token, true)
	}
	rows, err := s.query(ctx, pgClaimSQL,
		now.Add(s.leaseTTL).UnixMicro(), token, now.UnixMicro(), s.parkAfter, n)
	if err != nil {
		return nil, fmt.Errorf("outbox: postgres claim: %w", err)
	}
	return pgScanClaimRows(rows, token)
}

// pgScanClaimRows drains a claim query's result set into Records stamped
// with the claim's leaseToken, sorted ascending by ID (the Store
// contract's return order; the SQL RETURNING row order is unspecified,
// so ordering is enforced here). It mirrors the database/sql
// scanClaimRows for the [PgRows] seam, reading the six columns of an
// UNSCOPED claim.
func pgScanClaimRows(rows PgRows, leaseToken string) ([]Record, error) {
	return pgScanClaim(rows, leaseToken, false)
}

// pgScanClaim is the shared body of the claim scans; withOrigin reads the
// seventh (origin) column of an origin-scoped claim into [Record.Origin].
func pgScanClaim(rows PgRows, leaseToken string, withOrigin bool) ([]Record, error) {
	defer rows.Close()
	var out []Record
	for rows.Next() {
		var (
			rec          Record
			headersRaw   []byte
			createdMicro int64
		)
		dest := []any{&rec.ID, &rec.Subject, &rec.Payload, &headersRaw, &createdMicro, &rec.Attempts}
		if withOrigin {
			dest = append(dest, &rec.Origin)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("outbox: claim scan: %w", err)
		}
		if len(headersRaw) > 0 {
			if err := json.Unmarshal(headersRaw, &rec.Headers); err != nil {
				return nil, fmt.Errorf("outbox: claim %s: decode headers: %w", rec.ID, err)
			}
		}
		rec.CreatedAt = time.UnixMicro(createdMicro).UTC()
		rec.LeaseToken = leaseToken
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("outbox: claim rows: %w", err)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// MarkDelivered terminally removes the records with these ids still
// leased under leaseToken (idempotent; unknown or no-longer-owned ids are
// ignored; an empty token or no ids skips the round trip). Runs on the
// bare pool.
func (s *PostgresStore) MarkDelivered(ctx context.Context, leaseToken string, ids []string) error {
	if leaseToken == "" || len(ids) == 0 {
		return nil
	}
	if err := s.exec(ctx, pgMarkDeliveredSQL, ids, leaseToken); err != nil {
		return fmt.Errorf("outbox: mark delivered: %w", err)
	}
	return nil
}

// Requeue releases the ids still leased under leaseToken, bumps their
// Attempts and hides them until retryAfter has passed (#5440; unknown,
// delivered or no-longer-owned ids are ignored; an empty token or no ids
// skips the round trip). Runs on the bare pool.
func (s *PostgresStore) Requeue(ctx context.Context, leaseToken string, ids []string, retryAfter time.Duration) error {
	if leaseToken == "" || len(ids) == 0 {
		return nil
	}
	if err := s.exec(ctx, pgRequeueSQL, ids, leaseToken, s.retryAt(retryAfter)); err != nil {
		return fmt.Errorf("outbox: requeue: %w", err)
	}
	return nil
}

// Release clears the lease on the ids still leased under leaseToken
// without bumping their Attempts (#5442; unknown, delivered or
// no-longer-owned ids are ignored; an empty token or no ids skips the
// round trip). Runs on the bare pool.
func (s *PostgresStore) Release(ctx context.Context, leaseToken string, ids []string) error {
	if leaseToken == "" || len(ids) == 0 {
		return nil
	}
	if err := s.exec(ctx, pgReleaseSQL, ids, leaseToken); err != nil {
		return fmt.Errorf("outbox: release: %w", err)
	}
	return nil
}
