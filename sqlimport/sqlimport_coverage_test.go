package sqlimport

// sqlimport_coverage_test.go — genuine-delta tests that raise coverage from ~93% to ≥95%.
//
// Uncovered paths targeted by this file:
//   (C) rows.Err() non-nil after iteration — exercised via rowsErrDriver below.
//   (D) commaCount==1 && dotCount==0 in parseMoneyString — European comma-decimal.
//   (E) neg && fracPart=="" in parseMoneyString — negative integer string.
//   (F) neg && fracVal>=100 carry in parseMoneyString — negative value with carry rounding.
//   (G) ParseInt errors on fracPart — non-numeric characters after the separator.
//
// Genuine ceiling (not exercised — dead paths documented here):
//   Run lines 171-173 (rows.Columns() error before loop): sql.Rows.Columns() can only
//   return an error when rs.lasterr is set, which requires rows.Next() to have already
//   run and returned a driver error. Run calls rows.Columns() before the first Next(),
//   so lasterr is always nil at that point. The path is unreachable without changing Run.
//
//   Run lines 183-188 and scanRow line 290-292 (scan failure): scanRow scans into
//   []any destinations. sql.Rows.Scan into *any accepts every driver.Value and never
//   returns an error. When driver.Rows.Next() returns a non-EOF error, sql.Rows.Next()
//   returns false and the error surfaces via rows.Err() — not via Scan. There is no
//   "Next()=true then Scan fails" state achievable through the driver interface for *any.

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// rowsErrDriver: yields N normal rows, then returns an iteration error.
// This exercises Run lines 229-232 (rows.Err() check after the loop).
// ---------------------------------------------------------------------------

type rowsErrDriver struct {
	cols    []string
	rows    []fakeRow
	iterErr error
}

func (d *rowsErrDriver) Open(_ string) (driver.Conn, error) {
	return &rowsErrConn{d: d}, nil
}

type rowsErrConn struct{ d *rowsErrDriver }

func (c *rowsErrConn) Prepare(_ string) (driver.Stmt, error) {
	return &rowsErrStmt{d: c.d}, nil
}

func (c *rowsErrConn) Close() error              { return nil }
func (c *rowsErrConn) Begin() (driver.Tx, error) { return nil, errors.New("not impl") }

type rowsErrStmt struct{ d *rowsErrDriver }

func (s *rowsErrStmt) Close() error  { return nil }
func (s *rowsErrStmt) NumInput() int { return 0 }
func (s *rowsErrStmt) Exec(_ []driver.Value) (driver.Result, error) {
	return nil, errors.New("not impl")
}
func (s *rowsErrStmt) Query(_ []driver.Value) (driver.Rows, error) {
	return &rowsErrRowsImpl{
		cols:    s.d.cols,
		rows:    append([]fakeRow(nil), s.d.rows...),
		iterErr: s.d.iterErr,
	}, nil
}

// rowsErrRowsImpl returns rows normally; on the call that would return io.EOF,
// it returns iterErr instead. database/sql surfaces non-EOF Next() errors via
// rows.Err() (not via Next() returning false in a detectable-to-caller way).
type rowsErrRowsImpl struct {
	cols    []string
	rows    []fakeRow
	idx     int
	iterErr error
}

func (r *rowsErrRowsImpl) Columns() []string { return r.cols }
func (r *rowsErrRowsImpl) Close() error      { return nil }

func (r *rowsErrRowsImpl) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return r.iterErr // non-EOF → sql sets lasterr → rows.Err() returns it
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

// ---------------------------------------------------------------------------
// Tests: sqlimport.go rows.Err() paths
// ---------------------------------------------------------------------------

// TestRun_RowsErr_SurfacesIterationError covers Run lines 229-232: when
// rows.Err() returns a non-nil error after the loop and no prior error was
// recorded, that error becomes the returned firstErr.
func TestRun_RowsErr_SurfacesIterationError(t *testing.T) {
	driverName := nextDriverName("rows-err")
	sql.Register(driverName, &rowsErrDriver{
		cols:    []string{"id"},
		rows:    []fakeRow{{int64(1)}, {int64(2)}},
		iterErr: errors.New("network: connection reset during iteration"),
	})
	db, openErr := sql.Open(driverName, "")
	if openErr != nil {
		t.Fatalf("sql.Open: %v", openErr)
	}
	defer func() { _ = db.Close() }()

	stats, runErr := Run(context.Background(), db, Mapping[targetCustomer]{
		SourceTable:   "customers",
		SourceColumns: []string{"id"},
		Map: func(row map[string]any) (targetCustomer, error) {
			id, _ := row["id"].(int64)
			return targetCustomer{LegacyID: id}, nil
		},
		Load: func(_ context.Context, _ targetCustomer) error { return nil },
	})

	if runErr == nil {
		t.Fatal("Run: got nil err, want iteration error")
		return
	}
	if !strings.Contains(runErr.Error(), "connection reset") {
		t.Fatalf("Run: got %v, want error mentioning 'connection reset'", runErr)
	}
	if stats.Read != 2 || stats.Loaded != 2 {
		t.Fatalf("Stats: got %+v, want Read:2 Loaded:2", stats)
	}
}

// TestRun_RowsErr_DoesNotOverwritePriorError covers lines 230-232: when
// firstErr is already set from a prior row failure, rows.Err() is checked
// but the returned error remains the first one (first-error-wins contract).
func TestRun_RowsErr_DoesNotOverwritePriorError(t *testing.T) {
	driverName := nextDriverName("rows-err-prior")
	sql.Register(driverName, &rowsErrDriver{
		cols:    []string{"id"},
		rows:    []fakeRow{{int64(1)}},
		iterErr: errors.New("iter: downstream reset"),
	})
	db, openErr := sql.Open(driverName, "")
	if openErr != nil {
		t.Fatalf("sql.Open: %v", openErr)
	}
	defer func() { _ = db.Close() }()

	mapErr := errors.New("map: domain validation failed")
	stats, runErr := Run(context.Background(), db, Mapping[targetCustomer]{
		SourceTable:   "customers",
		SourceColumns: []string{"id"},
		Map:           func(_ map[string]any) (targetCustomer, error) { return targetCustomer{}, mapErr },
		Load:          func(_ context.Context, _ targetCustomer) error { return nil },
	})

	// Map fails for row 1 → firstErr = mapErr. rows.Err() returns iterErr afterward
	// but firstErr is already set, so the returned error must still be mapErr.
	if runErr == nil {
		t.Fatal("Run: got nil err, want error")
		return
	}
	if !strings.Contains(runErr.Error(), "map: domain validation failed") {
		t.Fatalf("Run: got %v, want error from Map closure", runErr)
	}
	if stats.Failed != 1 {
		t.Fatalf("Stats.Failed: got %d, want 1", stats.Failed)
	}
}

// ---------------------------------------------------------------------------
// Tests: coerce.go / parseMoneyString uncovered paths
// ---------------------------------------------------------------------------

// TestParseMoneyString_CommaAsDecimalSeparator covers parseMoneyString lines
// 208-210: commaCount==1 && dotCount==0 — the comma is treated as a fractional
// separator (e.g. European locale "85,50" = 8550 minor units).
func TestParseMoneyString_CommaAsDecimalSeparator(t *testing.T) {
	cases := map[string]int64{
		"85,50":   8550,   // comma decimal: 85.50 → 8550 minor units
		"0,05":    5,      // zero integer part
		"1350,00": 135000, // comma decimal, zero fraction
		"-12,34":  -1234,  // negative with comma decimal
		"+85,50":  8550,   // explicit positive sign
		"1,5":     150,    // single frac digit → padded to "50"
	}
	for in, want := range cases {
		row := map[string]any{"v": in}
		got, err := CoerceMoney(row, "v")
		if err != nil {
			t.Errorf("CoerceMoney(%q): unexpected err %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("CoerceMoney(%q): got %d, want %d", in, got, want)
		}
	}
}

// TestParseMoneyString_NegativeIntegerNoFraction covers parseMoneyString lines
// 236-238: the neg=true branch when fracPart is empty. Negative integer strings
// with no decimal separator must return the negated value unchanged.
func TestParseMoneyString_NegativeIntegerNoFraction(t *testing.T) {
	cases := map[string]int64{
		"-1350000": -1350000, // plain negative integer
		"-0":       0,        // negative zero: -0 == 0
		"-1":       -1,       // single minor unit
	}
	for in, want := range cases {
		row := map[string]any{"v": in}
		got, err := CoerceMoney(row, "v")
		if err != nil {
			t.Errorf("CoerceMoney(%q): unexpected err %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("CoerceMoney(%q): got %d, want %d", in, got, want)
		}
	}
}

// TestParseMoneyString_NegativeWithCarryRound covers parseMoneyString lines
// 261-263: the neg branch inside the fracVal>=100 carry block. When rounding
// the third fractional digit causes fracVal to exceed 99, the carry propagates
// into intVal — and then the result is negated.
func TestParseMoneyString_NegativeWithCarryRound(t *testing.T) {
	cases := map[string]int64{
		// frac "99" + thirdDigit=9 (≥5) → fracVal++ → 100 → carry: intVal=2 frac=0; neg → -200
		"-1.999": -200,
		// intVal=0 → 1 after carry; neg → -100
		"-0.999": -100,
		// intVal=99 → 100 after carry; neg → -10000
		"-99.995": -10000,
	}
	for in, want := range cases {
		row := map[string]any{"v": in}
		got, err := CoerceMoney(row, "v")
		if err != nil {
			t.Errorf("CoerceMoney(%q): unexpected err %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("CoerceMoney(%q): got %d, want %d", in, got, want)
		}
	}
}

// TestParseMoneyString_InvalidFractionalPart covers parseMoneyString lines
// 252-254 (ParseInt error inside the thirdDigit>=5 block) and 268-270 (ParseInt
// error on the final fracPart). These are reached when non-numeric characters
// appear after the separator — e.g. "85.xx" splits at the dot into fracPart="xx".
func TestParseMoneyString_InvalidFractionalPart(t *testing.T) {
	cases := []string{
		"85.xx",  // len=2 → final ParseInt path (line 267-269)
		"85.xyz", // len=3, thirdDigit='z'≥5 → round-up ParseInt path (line 251-253)
		"85,xx",  // comma separator, same fracPart issue (final ParseInt path)
	}
	for _, in := range cases {
		row := map[string]any{"v": in}
		_, err := CoerceMoney(row, "v")
		if err == nil {
			t.Errorf("CoerceMoney(%q): got nil err, want parse error for invalid frac part", in)
		}
	}
}

// io is used by rowsErrRowsImpl (indirect: driver.Rows requires io.EOF).
// Keep the import alive with a compile-time reference guard.
var _ = io.EOF
