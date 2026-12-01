package outbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/inxpired/hexago-runtime/txmanager"
)

// ErrForeignTx is returned (wrapped) by the Enqueue of the database/sql
// stores ([SQLiteStore], [MySQLStore]) when ctx carries a database/sql
// transaction scoped by txmanager but none of it belongs to the store's own
// *sql.DB (#5916). Nothing is written: a row on the other database's tx is
// one this store's relay never sees, and a row on the bare pool would
// survive a rollback of the caller's change. Ownership is pointer identity,
// so build the store and the transaction manager over the SAME *sql.DB
// value (see [txmanager.SQLTxFor]).
var ErrForeignTx = errors.New("outbox: ctx carries a transaction of another database, not of the store's *sql.DB")

// sqlCore is the shared database/sql half of the SQL-backed stores
// (SQLite via [SQLiteStore]; MySQL follows in its own adapter). It owns
// everything the standard library expresses identically across those
// drivers — the ambient-tx Enqueue routing, MarkDelivered, Requeue, the
// claim-row scan, and the lease/park bookkeeping — while the dialect
// files own the DDL and the Claim strategy (the one place the engines
// genuinely differ: SKIP LOCKED vs a single-writer lease UPDATE).
//
// Column encoding, shared by every SQL dialect (and mirrored by the
// Mongo adapter) so the drain semantics never depend on per-engine
// time/zone handling:
//
//   - created_at and leased_until are stored as int64 unix MICROSECONDS
//     (UTC). Lease comparisons happen against the Go clock, never the
//     database server clock, so a skewed DB host cannot corrupt leases.
//   - headers is the JSON encoding of Record.Headers; a nil map is
//     stored as NULL and round-trips back to nil.
//   - a pending row is immutable (#5930): the dialect's INSERT leaves an
//     existing row's values alone, and Enqueue reads them back to compare.
//   - payload is stored verbatim (nullable, so a nil payload round-trips
//     to nil like the MemStore reference behavior).
//   - leased_until = 0 means "never leased / lease cleared". A requeued
//     row's leased_until is its next-attempt time (#5440): Claim skips it
//     until then, exactly like a live lease, and its lease_token is empty.
//   - lease_token holds the token of the Claim that leased the row
//     (#5439); the empty string means "never claimed / lease cleared".
//     MarkDelivered and Requeue match on it, so they act only on rows
//     the caller still owns. The column is added in place to an outbox table created
//     before #5439 by EnsureSchema (see [sqlCore.ensureColumn]).
//   - origin (only on a table an origin-SCOPED store has upgraded; see
//     [WithStoreOrigin]) holds the writing binary's identity, "" for a
//     record an unscoped store wrote. An UNSCOPED store never names the
//     column in any statement.
type sqlCore struct {
	db *sql.DB
	// insertSQL is the dialect's insert-if-absent INSERT (6 args: id,
	// subject, payload, headers, created_at, attempts; see each dialect
	// file). For a scoped store it is the dialect's scoped INSERT, which takes
	// the origin as a seventh arg (see [sqlCore.insertArgs]).
	insertSQL string
	storeConfig
}

// newSQLCore builds the shared half with the [StoreOption] defaults +
// options applied, choosing ONCE the unscoped or the origin-scoped INSERT.
// Panics with an actionable message when db is nil so a misconfigured wire
// site fails loudly at boot rather than at the first enqueue (mirrors
// txmanager.NewSQLTxManager).
func newSQLCore(db *sql.DB, insertSQL, scopedInsertSQL string, opts []StoreOption) sqlCore {
	if db == nil {
		panic("outbox: SQL store requires a non-nil *sql.DB")
	}
	c := sqlCore{
		db:          db,
		insertSQL:   insertSQL,
		storeConfig: defaultStoreConfig(),
	}
	for _, o := range opts {
		o(&c.storeConfig)
	}
	if c.origin != "" {
		c.insertSQL = scopedInsertSQL
	}
	return c
}

// insertArgs returns the bound arguments of the dialect's INSERT for rec,
// and the encoded headers among them.
func (c *sqlCore) insertArgs(rec Record) ([]any, []byte, error) {
	headers, err := marshalHeaders(rec.Headers)
	if err != nil {
		return nil, nil, fmt.Errorf("encode headers: %w", err)
	}
	args := []any{
		rec.ID, rec.Subject, rec.Payload, headers,
		rec.CreatedAt.UTC().UnixMicro(), rec.Attempts,
	}
	if c.origin != "" {
		// A scoped store stamps ITS OWN origin and ignores rec.Origin (output
		// only), so a caller cannot write a record for another binary.
		args = append(args, c.origin)
	}
	return args, headers, nil
}

// ambientTx picks where an enqueue writes: the AMBIENT database/sql
// transaction of the store's OWN database when ctx carries one (the *sql.Tx
// scoped by txmanager's WithTransaction over the same *sql.DB, read back via
// [txmanager.SQLTxFor], even below another database's scope), or nil, meaning
// the bare pool, when ctx carries no database/sql transaction at all. When
// ctx carries only another database's transaction it returns [ErrForeignTx]:
// neither that tx (another database) nor the pool (not atomic with the
// caller's change) is a correct place for the record (#5916). Writing on the
// own ambient tx is what makes the enqueue atomic with the business change: a
// rolled-back business transaction erases the record, a committed one leaves
// exactly one row.
func (c *sqlCore) ambientTx(ctx context.Context) (*sql.Tx, error) {
	if tx, ok := txmanager.SQLTxFor(ctx, c.db); ok {
		return tx, nil
	}
	if _, foreign := txmanager.SQLTx(ctx); foreign {
		return nil, ErrForeignTx
	}
	return nil, nil
}

// contentRows is the row-iteration contract *sql.Rows and [PgRows] share.
type contentRows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
}

// checkUpsertedRow drains the result of an INSERT that keeps an existing row
// and returns the row's subject, payload and headers (SQLite and
// PostgreSQL), and reports whether the database now holds rec's content.
// Draining to the end matters: an autocommit statement can still fail after
// its first row. headers is rec's encoded form.
func checkUpsertedRow(rows contentRows, rec Record, headers []byte) error {
	var (
		subject         string
		payload, stored []byte
		n               int
	)
	for rows.Next() {
		if err := rows.Scan(&subject, &payload, &stored); err != nil {
			return fmt.Errorf("read the stored record: %w", err)
		}
		n++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("the insert returned %d rows, want the 1 stored record", n)
	}
	return checkStoredContent(subject, payload, stored, rec, headers)
}

// checkStoredContent returns [ErrRecordConflict] unless the stored columns
// carry rec's content. Headers are compared decoded, both sides from their
// stored encoding, so key order and an encoder's rewriting of invalid UTF-8
// never make an identical retry look different.
func checkStoredContent(subject string, payload, stored []byte, rec Record, headers []byte) error {
	have := Record{Subject: subject, Payload: payload}
	want := Record{Subject: rec.Subject, Payload: rec.Payload}
	if len(stored) > 0 {
		if err := json.Unmarshal(stored, &have.Headers); err != nil {
			return fmt.Errorf("decode the stored headers: %w", err)
		}
	}
	if len(headers) > 0 {
		if err := json.Unmarshal(headers, &want.Headers); err != nil {
			return fmt.Errorf("decode headers: %w", err)
		}
	}
	if !sameContent(have, want) {
		return ErrRecordConflict
	}
	return nil
}

// MarkDelivered terminally removes the rows with these ids that are still
// leased under leaseToken — delivery succeeded, they will never be
// re-served, and deleting (rather than flagging) keeps the table bounded
// without a separate GC pass. Unknown or no-longer-owned ids are ignored
// (idempotent); an empty token or no ids skips the round trip. Runs on
// the bare pool: the drain side is independent of any business
// transaction.
func (c *sqlCore) MarkDelivered(ctx context.Context, leaseToken string, ids []string) error {
	if leaseToken == "" || len(ids) == 0 {
		return nil
	}
	q := "DELETE FROM outbox WHERE lease_token = ? AND id IN (" + sqlPlaceholders(len(ids)) + ")" // #nosec G202 -- concatenates only `?` placeholders; every value is a bound arg
	if _, err := c.db.ExecContext(ctx, q, sqlTokenIDArgs(leaseToken, ids)...); err != nil {
		return fmt.Errorf("outbox: mark delivered: %w", err)
	}
	return nil
}

// Requeue releases the ids still leased under leaseToken (clearing the
// token), bumps their Attempts, and sets leased_until to their
// next-attempt time — now+retryAfter, or 0 for a non-positive retryAfter
// (#5440). Unknown, already delivered (deleted) or no-longer-owned ids
// are ignored; an empty token or no ids skips the round trip. Runs on the
// bare pool.
func (c *sqlCore) Requeue(ctx context.Context, leaseToken string, ids []string, retryAfter time.Duration) error {
	if leaseToken == "" || len(ids) == 0 {
		return nil
	}
	q := "UPDATE outbox SET leased_until = ?, lease_token = '', attempts = attempts + 1 WHERE lease_token = ? AND id IN (" + // #nosec G202 -- concatenates only `?` placeholders; every value is a bound arg
		sqlPlaceholders(len(ids)) + ")"
	args := append([]any{c.retryAt(retryAfter)}, sqlTokenIDArgs(leaseToken, ids)...)
	if _, err := c.db.ExecContext(ctx, q, args...); err != nil {
		return fmt.Errorf("outbox: requeue: %w", err)
	}
	return nil
}

// Release clears the lease and its token on the ids still leased under
// leaseToken without bumping Attempts, so they are claimable on the next
// drain (#5442: records of a batch the relay did not try to publish).
// Unknown, delivered or no-longer-owned ids are ignored; an empty token
// or no ids skips the round trip. Runs on the bare pool.
func (c *sqlCore) Release(ctx context.Context, leaseToken string, ids []string) error {
	if leaseToken == "" || len(ids) == 0 {
		return nil
	}
	q := "UPDATE outbox SET leased_until = 0, lease_token = '' WHERE lease_token = ? AND id IN (" + // #nosec G202 -- concatenates only `?` placeholders; every value is a bound arg
		sqlPlaceholders(len(ids)) + ")"
	if _, err := c.db.ExecContext(ctx, q, sqlTokenIDArgs(leaseToken, ids)...); err != nil {
		return fmt.Errorf("outbox: release: %w", err)
	}
	return nil
}

// ensureColumn adds a column to an existing outbox table when it is
// missing — the boot-time, in-place upgrade of a table created by an
// older hexago runtime (#5439: lease_token). probeSQL must return one
// COUNT(*) row that is 0 when the column is absent; alterSQL adds it
// (nullable or NOT NULL with a literal DEFAULT, so existing rows stay
// valid). Probing first keeps the steady-state boot free of ALTER (and
// of the table lock an ALTER takes). When the ALTER fails, the column is
// probed again and the error swallowed if it now exists: a concurrent
// replica booting at the same moment added it first.
func (c *sqlCore) ensureColumn(ctx context.Context, probeSQL, alterSQL string) error {
	has, err := c.columnExists(ctx, probeSQL)
	if err != nil || has {
		return err
	}
	if _, aerr := c.db.ExecContext(ctx, alterSQL); aerr != nil {
		if has, perr := c.columnExists(ctx, probeSQL); perr == nil && has {
			return nil
		}
		return aerr
	}
	return nil
}

// ensureIndex creates an index when it is missing, the boot-time companion
// of [sqlCore.ensureColumn] for dialects without CREATE INDEX IF NOT EXISTS
// (MySQL). probeSQL must return one COUNT(*) row that is 0 when the index is
// absent; createSQL creates it. Several binaries booting together is the
// normal case (a compose up or a rollout), so a failed CREATE re-probes and
// the error is swallowed when the index now exists: a concurrent replica
// created it first (MySQL answers ER_DUP_KEYNAME to the loser). Call it
// only after the indexed columns exist.
func (c *sqlCore) ensureIndex(ctx context.Context, probeSQL, createSQL string) error {
	return c.ensureColumn(ctx, probeSQL, createSQL)
}

// columnExists runs a COUNT(*) column probe and reports whether it
// counted the column.
func (c *sqlCore) columnExists(ctx context.Context, probeSQL string) (bool, error) {
	var n int64
	if err := c.db.QueryRowContext(ctx, probeSQL).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// scanClaimRows drains a claim query's result set into Records stamped
// with the claim's leaseToken, sorted ascending by ID (the Store
// contract's return order; the SQL RETURNING row order is unspecified,
// so ordering is enforced here). It reads the six columns of an UNSCOPED
// claim; a scoped claim's seventh (origin) column goes through
// [scanClaimRowsOrigin].
func scanClaimRows(rows *sql.Rows, leaseToken string) ([]Record, error) {
	return scanClaim(rows, leaseToken, false)
}

// scanClaimRowsOrigin is [scanClaimRows] for the seven-column result of an
// origin-scoped claim: the last column is reported as [Record.Origin].
func scanClaimRowsOrigin(rows *sql.Rows, leaseToken string) ([]Record, error) {
	return scanClaim(rows, leaseToken, true)
}

// scanClaim is the shared body of the two claim scans.
func scanClaim(rows *sql.Rows, leaseToken string, withOrigin bool) ([]Record, error) {
	defer func() { _ = rows.Close() }()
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

// marshalHeaders encodes a Record's headers for storage: nil stays nil
// (stored as NULL) so the absence of propagation context round-trips
// exactly like the MemStore reference.
func marshalHeaders(h map[string]string) ([]byte, error) {
	if h == nil {
		return nil, nil
	}
	return json.Marshal(h)
}

// sqlPlaceholders returns "?, ?, ..." with n placeholders — the `?`
// binding form both database/sql dialects here (SQLite, MySQL) share.
func sqlPlaceholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

// sqlIDArgs widens ids to the []any ExecContext wants.
func sqlIDArgs(ids []string) []any {
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return args
}

// sqlTokenIDArgs is the bound-argument list of a lease-scoped statement:
// the lease token first (the `lease_token = ?` predicate), then the ids.
func sqlTokenIDArgs(leaseToken string, ids []string) []any {
	return append([]any{leaseToken}, sqlIDArgs(ids)...)
}
