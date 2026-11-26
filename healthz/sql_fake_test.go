package healthz

import (
	"context"
	"database/sql/driver"
	"errors"
)

// failingConnector is a driver.Connector whose Connect returns an error
// shaped to surface through (*sql.DB).PingContext as a driver-specific
// failure. Used by TestSQLDBCheck_PingError.
type failingConnector struct{}

func (failingConnector) Connect(_ context.Context) (driver.Conn, error) {
	return nil, errors.New("fake-driver-fail: connection refused")
}

func (failingConnector) Driver() driver.Driver { return failingDriver{} }

type failingDriver struct{}

func (failingDriver) Open(_ string) (driver.Conn, error) {
	return nil, errors.New("fake-driver-fail: connection refused")
}

// succeedingConnector returns a no-op driver.Conn whose Ping returns
// nil (the *sql.DB.PingContext path uses driver.Pinger when the conn
// implements it; otherwise PingContext just verifies a connection can
// be obtained, which is what we want).
type succeedingConnector struct{}

func (succeedingConnector) Connect(_ context.Context) (driver.Conn, error) {
	return &succeedingConn{}, nil
}

func (succeedingConnector) Driver() driver.Driver { return succeedingDriver{} }

type succeedingDriver struct{}

func (succeedingDriver) Open(_ string) (driver.Conn, error) {
	return &succeedingConn{}, nil
}

type succeedingConn struct{}

func (c *succeedingConn) Prepare(_ string) (driver.Stmt, error) { return nil, errors.New("not impl") }
func (c *succeedingConn) Close() error                          { return nil }
func (c *succeedingConn) Begin() (driver.Tx, error)             { return nil, errors.New("not impl") }

// Implement driver.Pinger so PingContext takes the explicit-ping path
// and returns nil for the happy case.
func (c *succeedingConn) Ping(_ context.Context) error { return nil }
