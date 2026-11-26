// Package sqlimport provides a declarative driver for one-off
// imports of legacy SQL databases into a Hexago-built service.
//
// Every Hexago consumer migrating off a legacy SQL system writes the
// same shape: SELECT FROM legacy table → map columns to the new entity
// → resolve foreign keys via a lookup table → call the repo's
// LoadEntity constructor (which bypasses time.Now() stamping) → skip
// or merge on duplicate. A real-world import command in production
// was ~800 LOC of exactly this pattern.
//
// sqlimport lifts that boilerplate. Callers declare a [Mapping] per
// source table and call [Run]. The package owns row iteration, scan
// to a column → value map, error collection, and Stats accounting.
// The user-supplied closures own the parts that are irreducibly
// bespoke: how a row's columns become the typed target T, how T is
// loaded, and how to handle duplicates.
//
// Surface (today):
//
//   - [Mapping] — the per-table declaration.
//   - [Run] — the driver that iterates SourceTable and dispatches.
//   - [LookupCache] — for foreign-key resolution as the import runs.
//   - [CoerceTimestamp] — parse a column with one of N layouts.
//   - [CoerceMoney] — parse a rupiah / cents string into int64.
//
// Source-database adapters: today the package targets MySQL via
// database/sql. The generated SELECT statement uses MySQL backtick
// identifier quoting (buildQuery), which Postgres and MS SQL Server
// reject as a syntax error. Callers targeting Postgres or MSSQL must
// use unquoted, lowercase identifiers AND the package currently does
// not provide a way to suppress identifier quoting — Postgres support
// would require a quoting hook or a separate dialect-aware buildQuery.
// Until that is added this package is MySQL-only. Fixes #2228.
//
// Out of scope (defer):
//
//   - Schema introspection / auto-mapping. Manual mapping fits the
//     bespoke nature of legacy schemas.
//   - Reverse import (substrate → legacy). Migrations are one-way
//     in practice.
//   - Parallel row dispatch. Sequential is correct-by-default for
//     foreign-key-respecting load order; parallelism would require
//     either dependency declarations or per-table batching, both
//     larger designs.
//
// Hexagonal-architecture note: this is a substrate primitive (a
// utility for one-off ETL), not a Port. There is no implementation to
// swap. Domain code never imports it; it lives in cmd/dbimport-style
// one-offs.
package sqlimport

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Mapping declares how to import one legacy table into the new
// service. T is the target entity type the user-owned [Mapping.Map]
// produces — typically a domain.<Entity> built via LoadEntity-style
// constructors that bypass time.Now() stamping.
//
// Field semantics:
//
//   - SourceTable is the legacy table name. Always quoted with MySQL
//     backticks (embedded backticks doubled) via quoteIdent,
//     regardless of the database/sql driver: there is no per-dialect
//     quoting, so a Postgres or MSSQL source fails with a syntax
//     error (see the package doc).
//   - SourceColumns is the explicit projection list. Empty slice
//     means SELECT * — discouraged for migrations, where column
//     ordering matters. Use an explicit list.
//   - Where is the optional WHERE clause body (without the WHERE
//     keyword). Empty means no filter. WARNING: Where is raw SQL
//     appended verbatim to the query; it is trusted from the
//     operator who writes the import command and is NEVER built
//     from request data, user input, or any value that originates
//     outside the deploying operator's control. Passing user-supplied
//     data here would constitute a SQL injection vulnerability.
//   - Map turns one row's column → value map into the target T.
//     Returning [ErrSkipRow] from Map skips the row without
//     incrementing the error counter (use for soft-deleted rows,
//     known-bad fixtures, etc).
//   - Load persists T (typically by calling the repo's LoadEntity
//     method). May return [ErrDuplicate] to indicate the row already
//     exists; OnDuplicate is then consulted. Receives the same ctx
//     as [Run] so its I/O honors cancellation and deadlines.
//   - OnDuplicate is invoked when Load returns [ErrDuplicate]. May
//     be nil; nil means "skip silently and increment Skipped".
//     Receives the same ctx as [Run] so its I/O (e.g. a merge update
//     query) can be cancelled when the caller cancels the import.
//     NOTE: this is a BREAKING API change from the previous
//     signature `func(T) error` — callers must add a leading
//     `ctx context.Context` parameter.
//
// Three closures receive ctx from [Run]: Load and OnDuplicate get
// the ctx directly so their I/O is cancellable; Map gets the row
// data but does not perform I/O so it does not receive ctx.
type Mapping[T any] struct {
	SourceTable   string
	SourceColumns []string
	Where         string
	Map           func(row map[string]any) (T, error)
	Load          func(ctx context.Context, t T) error
	OnDuplicate   func(ctx context.Context, t T) error
}

// Stats reports counts from a [Run] invocation. Every row counted in
// Read ends in exactly one of the other three counters, so the
// invariant is Read == Loaded + Skipped + Failed (Read is the total,
// not a fourth addend: summing all four double-counts every row).
type Stats struct {
	// Read is the count of rows fetched from SourceTable.
	Read int
	// Loaded is the count of rows successfully passed to Mapping.Load
	// (or to Mapping.OnDuplicate, returning nil).
	Loaded int
	// Skipped is the count of rows the user-supplied Map returned
	// [ErrSkipRow] for, plus rows OnDuplicate handled successfully
	// when OnDuplicate is nil (silent-skip behavior).
	Skipped int
	// Failed is the count of rows that produced a non-skip, non-duplicate
	// error from Map, Load, or OnDuplicate. The first such error is
	// returned alongside Stats; subsequent errors are counted but not
	// preserved (callers needing per-row error details should accumulate
	// inside their own Map / Load closures).
	Failed int
}

// ErrSkipRow signals that the current row should not be loaded and
// should not count as a failure. Returned from [Mapping.Map] for
// soft-deleted, known-bad, or out-of-scope source rows.
var ErrSkipRow = errors.New("sqlimport: skip row")

// ErrDuplicate signals from [Mapping.Load] that the row already exists
// in the target store. [Run] then consults Mapping.OnDuplicate; if
// OnDuplicate is nil, the row is silently skipped.
var ErrDuplicate = errors.New("sqlimport: duplicate")

// ErrNoMap is returned from [Run] when the supplied Mapping has a nil
// Map closure. Map is required because the column → entity transform
// is the irreducibly bespoke part.
var ErrNoMap = errors.New("sqlimport: Mapping.Map is required")

// ErrNoLoad is returned from [Run] when the supplied Mapping has a nil
// Load closure. Load is required because there is no sensible default
// — the user must point at the repo's LoadEntity method (or a Mongo
// InsertOne, or a custom write path).
var ErrNoLoad = errors.New("sqlimport: Mapping.Load is required")

// ErrNoTable is returned from [Run] when SourceTable is empty.
var ErrNoTable = errors.New("sqlimport: Mapping.SourceTable is required")

// Run executes the import described by m against db. It returns the
// final [Stats] and the first non-skip, non-duplicate error encountered
// (if any).
//
// The function does not open a transaction — long-running ETL benefits
// from per-row commits so a failure mid-run leaves a partially-imported
// store rather than rolling back hours of work. Callers that want
// transactional behavior should wrap individual Load calls with their
// own [github.com/inxpired/hexago-runtime/txmanager.TxManager].
//
// Cancellation: ctx is honored at each loop boundary; an in-flight
// scan is interrupted at the next iteration. The returned error is
// ctx.Err() in that case.
func Run[T any](ctx context.Context, db *sql.DB, m Mapping[T]) (Stats, error) {
	var stats Stats
	if m.SourceTable == "" {
		return stats, ErrNoTable
	}
	if m.Map == nil {
		return stats, ErrNoMap
	}
	if m.Load == nil {
		return stats, ErrNoLoad
	}
	if db == nil {
		return stats, errors.New("sqlimport: db is nil")
	}

	query := buildQuery(m.SourceTable, m.SourceColumns, m.Where)
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return stats, fmt.Errorf("sqlimport: query %q: %w", m.SourceTable, err)
	}
	defer func() { _ = rows.Close() }()

	cols, err := rows.Columns()
	if err != nil {
		return stats, fmt.Errorf("sqlimport: columns: %w", err)
	}

	var firstErr error
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return stats, err
		}
		stats.Read++

		row, err := scanRow(rows, cols)
		if err != nil {
			stats.Failed++
			if firstErr == nil {
				firstErr = fmt.Errorf("sqlimport: scan row %d: %w", stats.Read, err)
			}
			continue
		}

		t, err := m.Map(row)
		if err != nil {
			if errors.Is(err, ErrSkipRow) {
				stats.Skipped++
				continue
			}
			stats.Failed++
			if firstErr == nil {
				firstErr = fmt.Errorf("sqlimport: map row %d: %w", stats.Read, err)
			}
			continue
		}

		if err := m.Load(ctx, t); err != nil {
			if errors.Is(err, ErrDuplicate) {
				if m.OnDuplicate == nil {
					stats.Skipped++
					continue
				}
				if dupErr := m.OnDuplicate(ctx, t); dupErr != nil {
					stats.Failed++
					if firstErr == nil {
						firstErr = fmt.Errorf("sqlimport: duplicate row %d: %w", stats.Read, dupErr)
					}
					continue
				}
				stats.Loaded++
				continue
			}
			stats.Failed++
			if firstErr == nil {
				firstErr = fmt.Errorf("sqlimport: load row %d: %w", stats.Read, err)
			}
			continue
		}
		stats.Loaded++
	}

	if err := rows.Err(); err != nil {
		if firstErr == nil {
			firstErr = fmt.Errorf("sqlimport: iter rows: %w", err)
		}
	}

	return stats, firstErr
}

// buildQuery composes the SELECT statement. SourceColumns is rendered
// as a comma-separated list when non-empty; "*" otherwise. All
// identifiers (table name and column names) are unconditionally
// backtick-quoted via [quoteIdent] using MySQL's identifier-quoting
// convention — embedded backticks are doubled.
//
// This package is MySQL-only: the backtick quoting is not accepted by
// Postgres or MSSQL. See the package-level comment and issue #2228.
func buildQuery(table string, cols []string, where string) string {
	var b strings.Builder
	b.WriteString("SELECT ")
	if len(cols) == 0 {
		b.WriteString("*")
	} else {
		for i, c := range cols {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(quoteIdent(c))
		}
	}
	b.WriteString(" FROM ")
	b.WriteString(quoteIdent(table))
	if where != "" {
		b.WriteString(" WHERE ")
		b.WriteString(where)
	}
	return b.String()
}

// quoteIdent backtick-quotes id for MySQL, doubling any embedded backtick
// characters so they are properly escaped (MySQL identifier-quoting convention).
// An empty id is returned unchanged. Callers that supply Mapping.Where
// verbatim SQL fragments are operator-trusted and bypass this function.
func quoteIdent(id string) string {
	if id == "" {
		return id
	}
	return "`" + strings.ReplaceAll(id, "`", "``") + "`"
}

// scanRow scans the current row into a column → value map. Untyped
// scan via []any → []*any is necessary because *sql.Rows.Scan needs a
// pointer per column and the user's mapping doesn't know the source
// types ahead of time. Driver-supplied values bottom out at the
// driver-specific Go-side types (typically []byte for text columns,
// time.Time for timestamps, int64 / float64 for numerics).
func scanRow(rows *sql.Rows, cols []string) (map[string]any, error) {
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		return nil, err
	}
	row := make(map[string]any, len(cols))
	for i, c := range cols {
		row[c] = vals[i]
	}
	return row, nil
}
