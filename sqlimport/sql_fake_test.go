package sqlimport

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

// fakeRow is a single result row: a slice of column values aligned
// with the parent fakeResult.cols.
type fakeRow []driver.Value

// fakeResult is the canned response for a SELECT. Other column types
// (DATETIME, FLOAT, etc) are exercised via the coerce helpers' tests
// that work directly on row maps; this fake only models text/integer
// shapes coming back through database/sql.
type fakeResult struct {
	cols []string
	rows []fakeRow
}

// registerFakeDriver registers a driver.Driver that yields the supplied
// fakeResult on every Query, and returns a *sql.DB pointing at it.
//
// The driver is registered under a per-test name to avoid global-state
// collisions between parallel tests; callers pass a unique name.
func registerFakeDriver(name string, res *fakeResult) *sql.DB {
	d := &fakeDriver{res: res}
	sql.Register(name, d)
	db, err := sql.Open(name, "")
	if err != nil {
		panic(fmt.Sprintf("sql.Open(%q): %v", name, err))
	}
	return db
}

// driverNameCounter generates a unique per-test driver name. sql.Register
// panics on duplicate names; this avoids that.
var driverNameCounter atomic.Int64

func nextDriverName(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, driverNameCounter.Add(1))
}

// failingQueryDriver is shaped to surface as a Query error rather than
// row iteration failure. Used to test the early-exit path in Run.
type failingQueryDriver struct {
	queryErr error
}

func (f *failingQueryDriver) Open(_ string) (driver.Conn, error) {
	return &failingQueryConn{queryErr: f.queryErr}, nil
}

type failingQueryConn struct {
	queryErr error
}

func (c *failingQueryConn) Prepare(_ string) (driver.Stmt, error) {
	return &failingQueryStmt{queryErr: c.queryErr}, nil
}

func (c *failingQueryConn) Close() error              { return nil }
func (c *failingQueryConn) Begin() (driver.Tx, error) { return nil, errors.New("not impl") }

type failingQueryStmt struct {
	queryErr error
}

func (s *failingQueryStmt) Close() error                                 { return nil }
func (s *failingQueryStmt) NumInput() int                                { return 0 }
func (s *failingQueryStmt) Exec(_ []driver.Value) (driver.Result, error) { return nil, s.queryErr }
func (s *failingQueryStmt) Query(_ []driver.Value) (driver.Rows, error)  { return nil, s.queryErr }

// fakeDriver returns connections that hand out rows from the canned
// fakeResult. One instance per registration; the rows iterator is
// re-created on every Query call so successive runs produce identical
// data.
type fakeDriver struct {
	mu  sync.Mutex
	res *fakeResult
}

func (d *fakeDriver) Open(_ string) (driver.Conn, error) {
	return &fakeConn{d: d}, nil
}

type fakeConn struct {
	d *fakeDriver
}

func (c *fakeConn) Prepare(_ string) (driver.Stmt, error) {
	return &fakeStmt{d: c.d}, nil
}

func (c *fakeConn) Close() error              { return nil }
func (c *fakeConn) Begin() (driver.Tx, error) { return nil, errors.New("not impl") }

type fakeStmt struct {
	d *fakeDriver
}

func (s *fakeStmt) Close() error                                 { return nil }
func (s *fakeStmt) NumInput() int                                { return 0 }
func (s *fakeStmt) Exec(_ []driver.Value) (driver.Result, error) { return nil, errors.New("not impl") }

func (s *fakeStmt) Query(_ []driver.Value) (driver.Rows, error) {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	return &fakeRows{cols: s.d.res.cols, rows: append([]fakeRow(nil), s.d.res.rows...)}, nil
}

type fakeRows struct {
	cols []string
	rows []fakeRow
	idx  int
}

func (r *fakeRows) Columns() []string { return r.cols }
func (r *fakeRows) Close() error      { return nil }

func (r *fakeRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	row := r.rows[r.idx]
	r.idx++
	for i := range dest {
		if i < len(row) {
			dest[i] = row[i]
		} else {
			dest[i] = nil
		}
	}
	return nil
}
