package txmanager

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
)

// isoDriverSeq makes every newIsoDB driver name unique within the process.
var isoDriverSeq atomic.Int64

// isoProbe records the isolation level every BeginTx reached the driver with.
type isoProbe struct {
	mu     sync.Mutex
	levels []driver.IsolationLevel
}

func (p *isoProbe) seen() []driver.IsolationLevel {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]driver.IsolationLevel(nil), p.levels...)
}

type isoDriver struct{ p *isoProbe }

func (d isoDriver) Open(string) (driver.Conn, error) { return &isoConn{p: d.p}, nil }

type isoConn struct{ p *isoProbe }

func (c *isoConn) Prepare(string) (driver.Stmt, error) { return &isoStmt{}, nil }
func (c *isoConn) Close() error                        { return nil }
func (c *isoConn) Begin() (driver.Tx, error)           { return isoTx{}, nil }

// BeginTx is what database/sql calls when the manager passes TxOptions; a
// driver without it refuses every non-default isolation level.
func (c *isoConn) BeginTx(_ context.Context, opts driver.TxOptions) (driver.Tx, error) {
	c.p.mu.Lock()
	c.p.levels = append(c.p.levels, driver.IsolationLevel(opts.Isolation))
	c.p.mu.Unlock()
	return isoTx{}, nil
}

type isoTx struct{}

func (isoTx) Commit() error   { return nil }
func (isoTx) Rollback() error { return nil }

type isoStmt struct{}

func (*isoStmt) Close() error                               { return nil }
func (*isoStmt) NumInput() int                              { return -1 }
func (*isoStmt) Exec([]driver.Value) (driver.Result, error) { return driver.RowsAffected(1), nil }
func (*isoStmt) Query([]driver.Value) (driver.Rows, error)  { return &isoRows{}, nil }

type isoRows struct{}

func (*isoRows) Columns() []string         { return []string{} }
func (*isoRows) Close() error              { return nil }
func (*isoRows) Next([]driver.Value) error { return io.EOF }

func newIsoDB(t *testing.T) (*sql.DB, *isoProbe) {
	t.Helper()
	p := &isoProbe{}
	// sql.Register panics on a repeated name and a driver cannot be unregistered,
	// so the name must be unique per CALL, not per test: `go test -count=2` runs
	// the same test name twice in one process.
	name := fmt.Sprintf("txmanager_iso_5090_%s_%d", t.Name(), isoDriverSeq.Add(1))
	sql.Register(name, isoDriver{p: p})
	db, err := sql.Open(name, "probe")
	if err != nil {
		t.Fatalf("open probe db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, p
}

// TestNewMySQLReadCommittedTxManager_NilDBPanics pins the wire-site contract
// the plain constructors already have: a nil *sql.DB fails loudly at boot, not
// at the first mutation (#5090).
func TestNewMySQLReadCommittedTxManager_NilDBPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("NewMySQLReadCommittedTxManager(nil) did not panic")
			return
		}
	}()
	NewMySQLReadCommittedTxManager(nil)
}

// TestTxManagerIsolation_5090 pins which managers pick an isolation level.
// NewMySQLReadCommittedTxManager opens READ COMMITTED transactions: under
// MySQL's default REPEATABLE READ a snapshot pinned by a transaction's first
// plain read hides the commit a SELECT … FOR UPDATE just waited for, so a
// recompute that locks its parent row would still read stale rows (#5090). The
// generator wires it only into a project with a computed parent, so
// every other manager, NewMySQLTxManager included, keeps the driver default:
// REPEATABLE READ on MySQL, and no SET TRANSACTION round-trip.
func TestTxManagerIsolation_5090(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		ctor func(*sql.DB) TxManager
		want driver.IsolationLevel
	}{
		{"mysql-read-committed", NewMySQLReadCommittedTxManager, driver.IsolationLevel(sql.LevelReadCommitted)},
		{"mysql-default", NewMySQLTxManager, driver.IsolationLevel(sql.LevelDefault)},
		{"sql", NewSQLTxManager, driver.IsolationLevel(sql.LevelDefault)},
		{"sqlite", NewSQLiteTxManager, driver.IsolationLevel(sql.LevelDefault)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, p := newIsoDB(t)
			m := tc.ctor(db)
			ran := 0
			for range 2 {
				err := m.WithTransaction(context.Background(), func(ctx context.Context) error {
					ran++
					// A nested call participates: it must not begin (and so not
					// re-pick an isolation level) a second transaction.
					return m.WithTransaction(ctx, func(context.Context) error { return nil })
				})
				if err != nil {
					t.Fatalf("WithTransaction: %v", err)
				}
			}
			got := p.seen()
			// Positive control: the driver's BeginTx was reached once per outer call.
			if ran != 2 || len(got) != 2 {
				t.Fatalf("ran=%d, driver BeginTx calls=%d, want 2 and 2 (nested calls must not begin)", ran, len(got))
			}
			for i, lvl := range got {
				if lvl != tc.want {
					t.Errorf("transaction %d began at isolation %d, want %d", i, lvl, tc.want)
				}
			}
		})
	}
}
