package outbox

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// unpark_stores.go — the [Unparker] implementation of every built-in
// store (#5593). A record is PARKED when the store was built with a park
// threshold (WithStoreParkAfter / WithParkAfter) and the record's Attempts
// has reached it; Unpark resets Attempts to 0 (and clears the
// next-attempt time) of the parked rows it is given, ParkedCount counts
// them. Both are no-ops without a threshold.

var (
	_ Unparker = (*MemStore)(nil)
	_ Unparker = (*SQLiteStore)(nil)
	_ Unparker = (*MySQLStore)(nil)
	_ Unparker = (*PostgresStore)(nil)
	_ Unparker = (*MongoStore)(nil)
)

// Unpark resets the Attempts of the parked records with these ids to 0 and
// makes them claimable at once. Ids that are unknown, delivered or not
// parked — including a record currently leased — are ignored; with
// parking disabled nothing is parked and it does nothing.
func (s *MemStore) Unpark(_ context.Context, ids []string) error {
	if s.parkAfter <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for _, id := range ids {
		if row, ok := s.byID[id]; ok && !row.delivered && row.rec.Attempts >= s.parkAfter &&
			(row.leaseToken == "" || !row.leasedUntil.After(now)) {
			row.rec.Attempts = 0
			row.leasedUntil = time.Time{}
			row.leaseToken = ""
		}
	}
	return nil
}

// ParkedCount reports how many undelivered records have reached the park
// threshold (0 with parking disabled).
func (s *MemStore) ParkedCount(_ context.Context) (int, error) {
	if s.parkAfter <= 0 {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, row := range s.rows {
		if !row.delivered && s.visibleLocked(row) && row.rec.Attempts >= s.parkAfter {
			n++
		}
	}
	return n, nil
}

// Unpark resets the attempts of the PARKED rows with these ids to 0 and
// clears their next-attempt time so they are claimable at once. Rows that
// are unknown or not parked (attempts below the park threshold, which is
// every row of a store with parking disabled) are not touched. No ids, or
// parking disabled, skips the round trip.
func (c *sqlCore) Unpark(ctx context.Context, ids []string) error {
	if c.parkAfter <= 0 || len(ids) == 0 {
		return nil
	}
	q := "UPDATE outbox SET attempts = 0, leased_until = 0, lease_token = '' WHERE attempts >= ? AND (lease_token = '' OR leased_until <= ?) AND id IN (" + // #nosec G202 -- concatenates only `?` placeholders; every value is a bound arg
		sqlPlaceholders(len(ids)) + ")"
	args := append([]any{c.parkAfter, c.now().UnixMicro()}, sqlIDArgs(ids)...)
	if _, err := c.db.ExecContext(ctx, q, args...); err != nil {
		return fmt.Errorf("outbox: unpark: %w", err)
	}
	return nil
}

// ParkedCount counts the rows whose attempts reached the park threshold
// (0 without a round trip when parking is disabled).
func (c *sqlCore) ParkedCount(ctx context.Context) (int, error) {
	if c.parkAfter <= 0 {
		return 0, nil
	}
	var (
		n   int
		row *sql.Row
	)
	if c.origin != "" {
		// Same own-or-legacy scope as the scoped claim: each binary's gauge
		// counts the rows it would serve.
		row = c.db.QueryRowContext(ctx, sqlScopedParkedCountSQL, c.parkAfter, c.origin)
	} else {
		row = c.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM outbox WHERE attempts >= ?", c.parkAfter)
	}
	if err := row.Scan(&n); err != nil {
		return 0, fmt.Errorf("outbox: parked count: %w", err)
	}
	return n, nil
}

// sqlScopedParkedCountSQL is the origin-scoped parked count of the
// database/sql stores. Args: parkAfter, origin.
const sqlScopedParkedCountSQL = "SELECT COUNT(*) FROM outbox WHERE attempts >= ? AND origin IN (?, '')"

// Unpark resets the parked rows with these ids (see [Unparker.Unpark]).
func (s *SQLiteStore) Unpark(ctx context.Context, ids []string) error {
	return s.core.Unpark(ctx, ids)
}

// ParkedCount counts the parked rows (see [Unparker.ParkedCount]).
func (s *SQLiteStore) ParkedCount(ctx context.Context) (int, error) {
	return s.core.ParkedCount(ctx)
}

// Unpark resets the parked rows with these ids (see [Unparker.Unpark]).
func (s *MySQLStore) Unpark(ctx context.Context, ids []string) error {
	return s.core.Unpark(ctx, ids)
}

// ParkedCount counts the parked rows (see [Unparker.ParkedCount]).
func (s *MySQLStore) ParkedCount(ctx context.Context) (int, error) {
	return s.core.ParkedCount(ctx)
}

// pgUnparkSQL resets the parked rows among $2's ids that hold no live lease
// (B19: a row leased by a relay with a different park threshold is left
// alone). Args: parkAfter, ids, now.
const pgUnparkSQL = `UPDATE outbox SET attempts = 0, leased_until = 0, lease_token = '' WHERE attempts >= $1 AND (lease_token = '' OR leased_until <= $3) AND id = ANY($2)`

// pgParkedCountSQL counts the parked rows. Args: parkAfter.
const pgParkedCountSQL = `SELECT COUNT(*) FROM outbox WHERE attempts >= $1`

// pgScopedParkedCountSQL is the origin-scoped parked count. Args: parkAfter,
// origin.
const pgScopedParkedCountSQL = `SELECT COUNT(*) FROM outbox WHERE attempts >= $1 AND origin IN ($2, '')`

// Unpark resets the parked rows with these ids (see [Unparker.Unpark]).
func (s *PostgresStore) Unpark(ctx context.Context, ids []string) error {
	if s.parkAfter <= 0 || len(ids) == 0 {
		return nil
	}
	if err := s.exec(ctx, pgUnparkSQL, s.parkAfter, ids, s.now().UnixMicro()); err != nil {
		return fmt.Errorf("outbox: unpark: %w", err)
	}
	return nil
}

// ParkedCount counts the parked rows (see [Unparker.ParkedCount]).
func (s *PostgresStore) ParkedCount(ctx context.Context) (int, error) {
	if s.parkAfter <= 0 {
		return 0, nil
	}
	var (
		rows PgRows
		err  error
	)
	if s.origin != "" {
		rows, err = s.query(ctx, pgScopedParkedCountSQL, s.parkAfter, s.origin)
	} else {
		rows, err = s.query(ctx, pgParkedCountSQL, s.parkAfter)
	}
	if err != nil {
		return 0, fmt.Errorf("outbox: parked count: %w", err)
	}
	defer rows.Close()
	var n int64 // pgx scans COUNT(*) (bigint) into int64
	if rows.Next() {
		if err := rows.Scan(&n); err != nil {
			return 0, fmt.Errorf("outbox: parked count: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("outbox: parked count: %w", err)
	}
	return int(n), nil
}

// MongoCollectionCounter is the OPTIONAL counting seam of a
// [MongoCollectionOps] value (#5593), kept apart so an existing
// implementation keeps compiling: when ops implements it,
// [MongoStore.ParkedCount] counts parked documents; otherwise it returns
// [ErrParkedCountUnsupported] (Unpark needs only UpdateMany, so it works
// either way). The canonical implementation is
//
//	func (o outboxColl) CountDocuments(ctx context.Context, filter map[string]any) (int64, error) {
//		return o.c.CountDocuments(ctx, bson.M(filter))
//	}
type MongoCollectionCounter interface {
	// CountDocuments returns how many documents match filter.
	CountDocuments(ctx context.Context, filter map[string]any) (int64, error)
}

// Unpark resets the parked documents with these ids (see
// [Unparker.Unpark]).
func (s *MongoStore) Unpark(ctx context.Context, ids []string) error {
	if s.parkAfter <= 0 || len(ids) == 0 {
		return nil
	}
	// A row holding a LIVE lease (a token with leased_until still ahead) is
	// left alone, whatever park threshold the claiming relay used (B19).
	// A document with no lease_token field (written before #5439) matches
	// the nil element of the $in.
	filter := map[string]any{
		"_id":      map[string]any{"$in": ids},
		"attempts": map[string]any{"$gte": s.parkAfter},
		"$or": []any{
			map[string]any{"lease_token": map[string]any{"$in": []any{"", nil}}},
			map[string]any{"leased_until": map[string]any{"$lte": s.now().UnixMicro()}},
		},
	}
	update := map[string]any{"$set": map[string]any{"attempts": 0, "leased_until": int64(0), "lease_token": ""}}
	if err := s.ops.UpdateMany(ctx, filter, update); err != nil {
		return fmt.Errorf("outbox: unpark: %w", err)
	}
	return nil
}

// ParkedCount counts the parked documents when the ops value implements
// [MongoCollectionCounter]; otherwise it returns
// [ErrParkedCountUnsupported].
func (s *MongoStore) ParkedCount(ctx context.Context) (int, error) {
	c, ok := s.ops.(MongoCollectionCounter)
	if !ok {
		return 0, ErrParkedCountUnsupported
	}
	if s.parkAfter <= 0 {
		return 0, nil
	}
	filter := map[string]any{"attempts": map[string]any{"$gte": s.parkAfter}}
	s.scopeFilter(filter) // same own-or-legacy scope as the scoped claim
	n, err := c.CountDocuments(ctx, filter)
	if err != nil {
		return 0, fmt.Errorf("outbox: parked count: %w", err)
	}
	return int(n), nil
}
