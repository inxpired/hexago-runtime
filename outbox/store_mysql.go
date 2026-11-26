package outbox

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// mysqlSchemaSQL is the outbox table DDL for MySQL — applied by
// [MySQLStore.EnsureSchema] at boot before the relay starts, mirroring
// the `auto_fill: sequence` side-table precedent (idempotent CREATE
// TABLE IF NOT EXISTS; `VARCHAR(191)` key per the index-limit-safe
// side-table convention; InnoDB by default, which the claim's row locks
// require). No secondary index: claims order by the primary key and the
// table stays near-empty by design (delivered rows are deleted).
const mysqlSchemaSQL = "CREATE TABLE IF NOT EXISTS `outbox` (\n" +
	"	`id`           VARCHAR(191) NOT NULL PRIMARY KEY,\n" +
	"	`subject`      TEXT NOT NULL,\n" +
	"	`payload`      MEDIUMBLOB NULL,\n" +
	"	`headers`      MEDIUMBLOB NULL,\n" +
	"	`created_at`   BIGINT NOT NULL,\n" +
	"	`attempts`     INT NOT NULL DEFAULT 0,\n" +
	"	`leased_until` BIGINT NOT NULL DEFAULT 0,\n" +
	"	`lease_token`  VARCHAR(64) NOT NULL DEFAULT ''\n" +
	")"

// mysqlLeaseTokenProbeSQL counts the lease_token column on the outbox
// table in the current database: 0 on a table created before #5439.
const mysqlLeaseTokenProbeSQL = "SELECT COUNT(*) FROM information_schema.COLUMNS " +
	"WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'outbox' AND COLUMN_NAME = 'lease_token'"

// mysqlAddLeaseTokenSQL adds the #5439 lease_token column to a
// pre-#5439 outbox table in place (an INSTANT add on InnoDB 8.0); the
// literal DEFAULT gives every existing row the "never claimed" token.
const mysqlAddLeaseTokenSQL = "ALTER TABLE `outbox` ADD COLUMN `lease_token` VARCHAR(64) NOT NULL DEFAULT ''"

// mysqlInsertSQL is the upsert enqueue: a re-enqueued ID replaces the
// stored record while preserving the row's lease state (leased_until and
// lease_token; a new row takes the columns' defaults) — the MemStore
// reference semantics. Uses the row-alias form (`AS new`, MySQL
// 8.0.19+) rather than the deprecated VALUES() function; the claim's
// SKIP LOCKED already requires MySQL 8, so this adds no new floor.
const mysqlInsertSQL = "INSERT INTO `outbox` (`id`, `subject`, `payload`, `headers`, `created_at`, `attempts`, `leased_until`)\n" +
	"VALUES (?, ?, ?, ?, ?, ?, 0) AS new\n" +
	"ON DUPLICATE KEY UPDATE\n" +
	"	`subject` = new.`subject`,\n" +
	"	`payload` = new.`payload`,\n" +
	"	`headers` = new.`headers`,\n" +
	"	`created_at` = new.`created_at`,\n" +
	"	`attempts` = new.`attempts`"

// mysqlClaimSelectSQL selects the claimable rows inside the claim's
// short transaction. FOR UPDATE SKIP LOCKED (MySQL 8) row-locks the
// selected rows until the transaction commits and makes a concurrent
// claimer skip — not block on — them, so two relay replicas partition
// the pending set instead of double-serving or serializing.
//
// Args: now, parkAfter, parkAfter, limit.
const mysqlClaimSelectSQL = "SELECT `id`, `subject`, `payload`, `headers`, `created_at`, `attempts` FROM `outbox`\n" +
	"WHERE `leased_until` <= ? AND (? <= 0 OR `attempts` < ?)\n" +
	"ORDER BY `id`\n" +
	"LIMIT ?\n" +
	"FOR UPDATE SKIP LOCKED"

// mysqlOriginProbeSQL counts the origin column on the outbox table in the
// current database: 0 until an origin-scoped store ([WithStoreOrigin]) has
// upgraded it. An unscoped store never runs it.
const mysqlOriginProbeSQL = "SELECT COUNT(*) FROM information_schema.COLUMNS " +
	"WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'outbox' AND COLUMN_NAME = 'origin'"

// mysqlAddOriginSQL adds the origin column in place; the literal DEFAULT
// gives every existing row the unstamped "legacy" origin a scoped store may
// claim. VARCHAR(191) keeps the (origin, id) index under the key-length limit.
const mysqlAddOriginSQL = "ALTER TABLE `outbox` ADD COLUMN `origin` VARCHAR(191) NOT NULL DEFAULT ''"

// mysqlOriginIndexName is the (origin, id) index offered to a scoped store's
// claim as a hint: if the optimizer chooses it, SELECT … FOR UPDATE SKIP
// LOCKED locks only the rows of its own range instead of every primary-key row
// it walks past. The optimizer is free not to: on MySQL 8.0.42 the scoped claim
// (origin IN (own, empty), ORDER BY id LIMIT n) lists the index in possible_keys
// yet picks PRIMARY with an id-ordered walk filtered on origin. The cost is
// bounded: the locks last one short claim transaction, and the worst case is a
// sibling relay skipping those rows and draining later, never a lost record.
const mysqlOriginIndexName = "outbox_origin_id"

// mysqlOriginIndexProbeSQL counts the (origin, id) index: 0 until created.
const mysqlOriginIndexProbeSQL = "SELECT COUNT(*) FROM information_schema.STATISTICS " +
	"WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'outbox' AND INDEX_NAME = '" + mysqlOriginIndexName + "'"

// mysqlCreateOriginIndexSQL creates it (MySQL has no CREATE INDEX IF NOT EXISTS).
const mysqlCreateOriginIndexSQL = "CREATE INDEX `" + mysqlOriginIndexName + "` ON `outbox` (`origin`, `id`)"

// mysqlScopedInsertSQL is the origin-scoped upsert enqueue: mysqlInsertSQL
// plus the origin, written at INSERT only — the ON DUPLICATE KEY list does
// NOT update it, so a re-enqueued id keeps the origin of its first insert.
const mysqlScopedInsertSQL = "INSERT INTO `outbox` (`id`, `subject`, `payload`, `headers`, `created_at`, `attempts`, `leased_until`, `origin`)\n" +
	"VALUES (?, ?, ?, ?, ?, ?, 0, ?) AS new\n" +
	"ON DUPLICATE KEY UPDATE\n" +
	"	`subject` = new.`subject`,\n" +
	"	`payload` = new.`payload`,\n" +
	"	`headers` = new.`headers`,\n" +
	"	`created_at` = new.`created_at`,\n" +
	"	`attempts` = new.`attempts`"

// mysqlScopedClaimSelectSQL is mysqlClaimSelectSQL for an origin-scoped
// store: an origin IN (own, empty) predicate (own records plus unstamped legacy ones) is a
// plain predicate — no `OR` on a bound parameter, which a server-side
// prepared statement could not prune — so the (origin, id) index CAN serve it
// (see mysqlOriginIndexName: a possible key the optimizer may not choose).
//
// Args: now, parkAfter, parkAfter, origin, limit.
const mysqlScopedClaimSelectSQL = "SELECT `id`, `subject`, `payload`, `headers`, `created_at`, `attempts`, `origin` FROM `outbox`\n" +
	"WHERE `leased_until` <= ? AND (? <= 0 OR `attempts` < ?) AND `origin` IN (?, '')\n" +
	"ORDER BY `id`\n" +
	"LIMIT ?\n" +
	"FOR UPDATE SKIP LOCKED"

// MySQLStore is the MySQL-backed [Store]. It persists outbox records in
// an `outbox` table inside the service's own MySQL database, so an
// enqueue on the ambient transaction (via [txmanager.SQLTx]) commits or
// rolls back atomically with the business write.
//
// Claim runs a short transaction on the bare pool:
// SELECT … FOR UPDATE SKIP LOCKED picks the claimable rows (concurrent
// claimers skip each other's locked rows — MySQL 8+, InnoDB), an UPDATE
// stamps the lease on exactly those ids, and the commit releases the
// row locks with the lease in force. Times are compared against the Go
// clock (unix microseconds), never MySQL's — see the column-encoding
// note on the shared SQL core.
type MySQLStore struct {
	core sqlCore
}

var _ Store = (*MySQLStore)(nil)

// NewMySQLStore builds a [MySQLStore] over the service's database/sql
// pool (go-sql-driver/mysql in Hexago-generated projects — the driver
// is the generated project's dependency; this package speaks only
// database/sql). Requires MySQL 8+ (SKIP LOCKED claim; row-alias
// upsert). Call [MySQLStore.EnsureSchema] once at boot, before the
// relay starts. Panics with an actionable message when db is nil.
func NewMySQLStore(db *sql.DB, opts ...StoreOption) *MySQLStore {
	return &MySQLStore{core: newSQLCore(db, mysqlInsertSQL, mysqlScopedInsertSQL, opts)}
}

// EnsureSchema creates the outbox table if it does not exist yet, and
// adds the lease_token column (#5439) to a table an older hexago runtime
// created — idempotent, called at boot before the relay starts (the
// `auto_fill: sequence` side-table precedent). An existing project picks
// the column up on its first boot after bumping the hexago module; no
// regeneration or migration file is involved. A store built with
// [WithStoreOrigin] also adds the origin column and the (origin, id) index
// (each probed first; a concurrent replica creating either first is
// tolerated, so several binaries booting together all succeed); an unscoped
// store issues no origin statement at all.
func (s *MySQLStore) EnsureSchema(ctx context.Context) error {
	if _, err := s.core.db.ExecContext(ctx, mysqlSchemaSQL); err != nil {
		return fmt.Errorf("outbox: mysql ensure schema: %w", err)
	}
	if err := s.core.ensureColumn(ctx, mysqlLeaseTokenProbeSQL, mysqlAddLeaseTokenSQL); err != nil {
		return fmt.Errorf("outbox: mysql ensure schema: add lease_token: %w", err)
	}
	if s.core.origin != "" {
		if err := s.core.ensureColumn(ctx, mysqlOriginProbeSQL, mysqlAddOriginSQL); err != nil {
			return fmt.Errorf("outbox: mysql ensure schema: add origin: %w", err)
		}
		// After the column exists: the index names it.
		if err := s.core.ensureIndex(ctx, mysqlOriginIndexProbeSQL, mysqlCreateOriginIndexSQL); err != nil {
			return fmt.Errorf("outbox: mysql ensure schema: add origin index: %w", err)
		}
	}
	return nil
}

// Enqueue persists rec, writing on the ambient database/sql transaction
// in ctx (the *sql.Tx read back via txmanager.SQLTx) and falling back to
// the bare pool outside one — so a rolled-back business transaction
// erases the record and a committed one leaves exactly one row. An
// existing row with the same ID is replaced (upsert), preserving its
// lease state.
func (s *MySQLStore) Enqueue(ctx context.Context, rec Record) error {
	return s.core.Enqueue(ctx, rec)
}

// Claim leases up to n pending records under a fresh lease token and
// returns them in ascending ID order, each carrying the token, using a
// short SELECT … FOR UPDATE SKIP LOCKED + lease-UPDATE transaction on the
// bare pool. Returns an empty slice when nothing is claimable.
func (s *MySQLStore) Claim(ctx context.Context, n int) (recs []Record, err error) {
	if n <= 0 {
		return nil, nil
	}
	tx, err := s.core.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("outbox: mysql claim begin: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	now := s.core.now()
	token := newLeaseToken()
	if s.core.origin != "" {
		rows, qerr := tx.QueryContext(ctx, mysqlScopedClaimSelectSQL,
			now.UnixMicro(), s.core.parkAfter, s.core.parkAfter, s.core.origin, n)
		if qerr != nil {
			return nil, fmt.Errorf("outbox: mysql claim: %w", qerr)
		}
		recs, err = scanClaimRowsOrigin(rows, token)
	} else {
		rows, qerr := tx.QueryContext(ctx, mysqlClaimSelectSQL,
			now.UnixMicro(), s.core.parkAfter, s.core.parkAfter, n)
		if qerr != nil {
			return nil, fmt.Errorf("outbox: mysql claim: %w", qerr)
		}
		recs, err = scanClaimRows(rows, token)
	}
	if err != nil {
		return nil, err
	}
	if len(recs) == 0 {
		// Nothing selected, nothing locked — end the transaction without
		// an UPDATE round trip.
		if cerr := tx.Commit(); cerr != nil {
			return nil, fmt.Errorf("outbox: mysql claim commit: %w", cerr)
		}
		committed = true
		return recs, nil
	}

	ids := make([]string, len(recs))
	for i, r := range recs {
		ids[i] = r.ID
	}
	q := "UPDATE `outbox` SET `leased_until` = ?, `lease_token` = ? WHERE `id` IN (" + sqlPlaceholders(len(ids)) + ")" // #nosec G202 -- concatenates only `?` placeholders; every value is a bound arg
	args := append([]any{now.Add(s.core.leaseTTL).UnixMicro(), token}, sqlIDArgs(ids)...)
	if _, err := tx.ExecContext(ctx, q, args...); err != nil {
		return nil, fmt.Errorf("outbox: mysql claim lease: %w", err)
	}
	if cerr := tx.Commit(); cerr != nil {
		return nil, fmt.Errorf("outbox: mysql claim commit: %w", cerr)
	}
	committed = true
	return recs, nil
}

// MarkDelivered terminally removes the records with these ids still
// leased under leaseToken (idempotent; unknown or no-longer-owned ids
// are ignored).
func (s *MySQLStore) MarkDelivered(ctx context.Context, leaseToken string, ids []string) error {
	return s.core.MarkDelivered(ctx, leaseToken, ids)
}

// Requeue releases the ids still leased under leaseToken, bumps their
// Attempts and hides them until retryAfter has passed (#5440; unknown,
// delivered or no-longer-owned ids are ignored).
func (s *MySQLStore) Requeue(ctx context.Context, leaseToken string, ids []string, retryAfter time.Duration) error {
	return s.core.Requeue(ctx, leaseToken, ids, retryAfter)
}

// Release clears the lease on the ids still leased under leaseToken
// without bumping their Attempts (#5442; unknown, delivered or
// no-longer-owned ids are ignored).
func (s *MySQLStore) Release(ctx context.Context, leaseToken string, ids []string) error {
	return s.core.Release(ctx, leaseToken, ids)
}
