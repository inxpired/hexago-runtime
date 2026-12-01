package txmanager

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"
)

// hangBound is how long a call that must return gets before the test calls it
// hung. It is not a timing assertion: a correct manager returns at once.
const hangBound = 10 * time.Second

// TestSQLTxManager_AcquireObservesCallerContext_5918: with the pool
// exhausted, a call whose ctx ends while it waits for a connection returns
// that ctx error while the connection is still held, and never runs fn. It
// replaces the #3905 test that pinned the opposite.
func TestSQLTxManager_AcquireObservesCallerContext_5918(t *testing.T) {
	cases := []struct {
		name string
		ctx  func() (context.Context, context.CancelFunc)
		// afterWait runs once the second call is waiting on the pool.
		afterWait func(cancel context.CancelFunc)
		want      error
	}{
		{
			name:      "cancelled while waiting",
			ctx:       func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) },
			afterWait: func(cancel context.CancelFunc) { cancel() },
			want:      context.Canceled,
		},
		{
			name: "deadline passes while waiting",
			ctx: func() (context.Context, context.CancelFunc) {
				return context.WithTimeout(context.Background(), 100*time.Millisecond)
			},
			afterWait: func(context.CancelFunc) {},
			want:      context.DeadlineExceeded,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, p := newProbeDB(t)
			db.SetMaxOpenConns(1)
			m := NewSQLTxManager(db)

			held := make(chan struct{})
			release := make(chan struct{})
			firstDone := make(chan error, 1)
			go func() {
				firstDone <- m.WithTransaction(context.Background(), func(context.Context) error {
					close(held)
					<-release
					return nil
				})
			}()
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			<-held
			before, _, _ := p.snapshot()

			ctx, cancel := tc.ctx()
			defer cancel()
			ran := false
			secondDone := make(chan error, 1)
			go func() {
				secondDone <- m.WithTransaction(ctx, func(context.Context) error { ran = true; return nil })
			}()
			for giveUp := time.Now().Add(hangBound); db.Stats().WaitCount < 1; {
				if time.Now().After(giveUp) {
					t.Fatal("the second call never waited for a connection")
				}
				time.Sleep(time.Millisecond)
			}
			tc.afterWait(cancel)

			select {
			case err := <-secondDone:
				if !errors.Is(err, tc.want) {
					t.Fatalf("error = %v, want errors.Is %v", err, tc.want)
				}
			case <-time.After(hangBound):
				t.Fatal("WithTransaction ignored its ctx while waiting for a pool connection")
			}
			if ran {
				t.Error("fn ran for a caller whose ctx ended during acquire")
			}
			if after, _, _ := p.snapshot(); after != before {
				t.Errorf("begins went from %d to %d, want no transaction for the second call", before, after)
			}
			unblock()
			if err := <-firstDone; err != nil {
				t.Fatalf("holding transaction: %v", err)
			}
			wantNoConnInUse(t, db)
		})
	}
}

// wantNoConnInUse fails when a connection was not returned to the pool.
func wantNoConnInUse(t *testing.T, db *sql.DB) {
	t.Helper()
	if n := db.Stats().InUse; n != 0 {
		t.Fatalf("db.Stats().InUse = %d, want 0 (connection leaked)", n)
	}
}

// wantNextCallWorks proves the pool of one connection is usable again.
func wantNextCallWorks(t *testing.T, db *sql.DB, m TxManager) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), hangBound)
	defer cancel()
	if err := m.WithTransaction(ctx, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("following call: %v", err)
	}
	wantNoConnInUse(t, db)
}

// TestSQLTxManager_ReleasesTheConnectionOnEveryExit_5918: the manager now
// holds the pool connection itself, so every way out must hand it back.
func TestSQLTxManager_ReleasesTheConnectionOnEveryExit_5918(t *testing.T) {
	exits := map[string]func(t *testing.T, m TxManager, p *txProbe){
		"success": func(t *testing.T, m TxManager, _ *txProbe) {
			if err := m.WithTransaction(context.Background(), func(context.Context) error { return nil }); err != nil {
				t.Fatalf("WithTransaction: %v", err)
			}
		},
		"fn error": func(t *testing.T, m TxManager, _ *txProbe) {
			boom := errors.New("boom")
			if err := m.WithTransaction(context.Background(), func(context.Context) error { return boom }); !errors.Is(err, boom) {
				t.Fatalf("error = %v, want boom", err)
			}
		},
		"fn panic": func(t *testing.T, m TxManager, _ *txProbe) {
			defer func() {
				if r := recover(); r != "boom" {
					t.Errorf("recovered %v, want boom", r)
				}
			}()
			_ = m.WithTransaction(context.Background(), func(context.Context) error { panic("boom") })
		},
		"fn Goexit": func(_ *testing.T, m TxManager, _ *txProbe) {
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = m.WithTransaction(context.Background(), func(context.Context) error {
					runtime.Goexit()
					return nil
				})
			}()
			<-done
		},
		"fn ends the tx itself": func(t *testing.T, m TxManager, _ *txProbe) {
			err := m.WithTransaction(context.Background(), func(ctx context.Context) error {
				tx, ok := SQLTx(ctx)
				if !ok {
					return errors.New("no tx on ctx")
				}
				return tx.Rollback()
			})
			if !errors.Is(err, sql.ErrTxDone) {
				t.Fatalf("error = %v, want sql.ErrTxDone from the commit", err)
			}
		},
		"commit error": func(t *testing.T, m TxManager, p *txProbe) {
			p.mu.Lock()
			p.commitErr = errors.New("disk full")
			p.mu.Unlock()
			if err := m.WithTransaction(context.Background(), func(context.Context) error { return nil }); err == nil {
				t.Fatal("WithTransaction succeeded, want the commit error")
			}
			p.mu.Lock()
			p.commitErr = nil
			p.mu.Unlock()
		},
	}
	for name, exit := range exits {
		t.Run(name, func(t *testing.T) {
			db, p := newProbeDB(t)
			db.SetMaxOpenConns(1)
			m := NewSQLTxManager(db)
			exit(t, m, p)
			wantNoConnInUse(t, db)
			wantNextCallWorks(t, db, m)
		})
	}
}

// staleDriver is a driver.Connector whose connections can refuse BEGIN with
// driver.ErrBadConn, the way a pooled connection the server dropped does.
type staleDriver struct {
	mu sync.Mutex
	// failBegins is how many further BEGINs answer driver.ErrBadConn
	// (negative: every one).
	failBegins int
	begins     int
	// dial, when set, replaces the dial.
	dial func(ctx context.Context) error
	// panicOnCommit makes Commit panic.
	panicOnCommit bool
}

func (d *staleDriver) Connect(ctx context.Context) (driver.Conn, error) {
	if d.dial != nil {
		if err := d.dial(ctx); err != nil {
			return nil, err
		}
	}
	return &staleConn{d: d}, nil
}

func (d *staleDriver) Driver() driver.Driver { return nil }

type staleConn struct{ d *staleDriver }

func (*staleConn) Prepare(string) (driver.Stmt, error) { return &probeStmt{}, nil }
func (*staleConn) Close() error                        { return nil }

func (c *staleConn) Begin() (driver.Tx, error) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	c.d.begins++
	if c.d.failBegins != 0 {
		c.d.failBegins--
		return nil, driver.ErrBadConn
	}
	return staleTx{d: c.d}, nil
}

type staleTx struct{ d *staleDriver }

func (t staleTx) Commit() error {
	if t.d.panicOnCommit {
		panic("driver bug in commit")
	}
	return nil
}
func (staleTx) Rollback() error { return nil }

func openStale(t *testing.T, d *staleDriver) *sql.DB {
	t.Helper()
	db := sql.OpenDB(d)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// TestSQLTxManager_RetriesBadConnOnBegin_5918: sql.Conn.BeginTx does not
// retry driver.ErrBadConn the way sql.DB.BeginTx does, so the manager must.
func TestSQLTxManager_RetriesBadConnOnBegin_5918(t *testing.T) {
	run := func(db *sql.DB) (ran bool, err error) {
		ctx, cancel := context.WithTimeout(context.Background(), hangBound)
		defer cancel()
		err = NewSQLTxManager(db).WithTransaction(ctx, func(context.Context) error { ran = true; return nil })
		return ran, err
	}

	t.Run("two bad connections then a good one", func(t *testing.T) {
		d := &staleDriver{failBegins: 2}
		db := openStale(t, d)
		ran, err := run(db)
		if err != nil || !ran {
			t.Fatalf("ran=%v err=%v, want fn to run on the third connection", ran, err)
		}
		if d.begins != 3 {
			t.Errorf("begins = %d, want 3", d.begins)
		}
		wantNoConnInUse(t, db)
	})

	t.Run("more stale idle connections than the minimum", func(t *testing.T) {
		const stale = 8
		d := &staleDriver{}
		db := openStale(t, d)
		db.SetMaxIdleConns(stale)
		var conns []*sql.Conn
		for range stale {
			c, err := db.Conn(context.Background())
			if err != nil {
				t.Fatalf("Conn: %v", err)
			}
			conns = append(conns, c)
		}
		for _, c := range conns {
			if err := c.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
		}
		if n := db.Stats().Idle; n != stale {
			t.Fatalf("idle = %d, want %d (setup)", n, stale)
		}
		d.failBegins = stale // every pooled connection is dead
		ran, err := run(db)
		if err != nil || !ran {
			t.Fatalf("ran=%v err=%v, want fn to run on a new connection", ran, err)
		}
		wantNoConnInUse(t, db)
	})

	t.Run("always bad ends with the error", func(t *testing.T) {
		d := &staleDriver{failBegins: -1}
		db := openStale(t, d)
		ran, err := run(db)
		if !errors.Is(err, driver.ErrBadConn) || ran {
			t.Fatalf("ran=%v err=%v, want driver.ErrBadConn and no fn", ran, err)
		}
		if d.begins != sqlBeginMinAttempts {
			t.Errorf("begins = %d, want %d", d.begins, sqlBeginMinAttempts)
		}
		wantNoConnInUse(t, db)
	})
}

// TestSQLTxManager_DialObservesCallerContext_5918: a new-connection dial that
// hangs ends with the caller's deadline.
func TestSQLTxManager_DialObservesCallerContext_5918(t *testing.T) {
	stop := make(chan struct{})
	d := &staleDriver{dial: func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-stop:
			return errors.New("dial abandoned by the test")
		}
	}}
	db := openStale(t, d)
	defer close(stop)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- NewSQLTxManager(db).WithTransaction(ctx, func(context.Context) error { return nil })
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("error = %v, want errors.Is context.DeadlineExceeded", err)
		}
	case <-time.After(hangBound):
		t.Fatal("the dial ignored the caller's deadline")
	}
}

// TestSQLTxManager_DriverPanicInCommitReachesTheCaller_5918: closing a
// connection whose tx never let go of it would block forever and swallow the
// panic.
func TestSQLTxManager_DriverPanicInCommitReachesTheCaller_5918(t *testing.T) {
	db := openStale(t, &staleDriver{panicOnCommit: true})
	got := make(chan any, 1)
	go func() {
		defer func() { got <- recover() }()
		_ = NewSQLTxManager(db).WithTransaction(context.Background(), func(context.Context) error { return nil })
	}()
	select {
	case r := <-got:
		if r != "driver bug in commit" {
			t.Fatalf("recovered %v, want the driver's panic", r)
		}
	case <-time.After(hangBound):
		t.Fatal("WithTransaction hung instead of re-panicking")
	}
}
