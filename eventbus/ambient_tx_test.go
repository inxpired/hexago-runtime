package eventbus

// ambient_tx_test.go — #5416: a Publish that is skipped because ctx is
// already done must not report success inside an ambient transaction.
// The txmanager SQL/pgx managers commit on a detached context (#2568), so
// before #5416 the nil return let the enclosing transaction commit its
// write WITHOUT the event: the client disconnects after the awaits pending
// flip, Publish(Requested) is skipped and returns nil, and the row commits
// stuck at pending with no request ever sent.

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"sync"
	"testing"

	"github.com/inxpired/hexago-runtime/txmanager"
)

// txOutcome records what the transaction backend saw.
type txOutcome struct {
	mu                 sync.Mutex
	commits, rollbacks int
}

func (o *txOutcome) commit()   { o.mu.Lock(); o.commits++; o.mu.Unlock() }
func (o *txOutcome) rollback() { o.mu.Lock(); o.rollbacks++; o.mu.Unlock() }
func (o *txOutcome) get() (int, int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.commits, o.rollbacks
}

// A minimal database/sql driver whose transactions only count outcomes.
type outcomeDriver struct{ o *txOutcome }

func (d outcomeDriver) Open(string) (driver.Conn, error) { return outcomeConn(d), nil }

type outcomeConn struct{ o *txOutcome }

func (c outcomeConn) Prepare(string) (driver.Stmt, error) { return outcomeStmt{}, nil }
func (c outcomeConn) Close() error                        { return nil }
func (c outcomeConn) Begin() (driver.Tx, error)           { return outcomeTx(c), nil }

type outcomeTx struct{ o *txOutcome }

func (t outcomeTx) Commit() error   { t.o.commit(); return nil }
func (t outcomeTx) Rollback() error { t.o.rollback(); return nil }

type outcomeStmt struct{}

func (outcomeStmt) Close() error                               { return nil }
func (outcomeStmt) NumInput() int                              { return -1 }
func (outcomeStmt) Exec([]driver.Value) (driver.Result, error) { return driver.RowsAffected(1), nil }
func (outcomeStmt) Query([]driver.Value) (driver.Rows, error)  { return outcomeRows{}, nil }

type outcomeRows struct{}

func (outcomeRows) Columns() []string         { return nil }
func (outcomeRows) Close() error              { return nil }
func (outcomeRows) Next([]driver.Value) error { return io.EOF }

// sqlOutcomeManager returns a txmanager SQL manager over the counting driver.
func sqlOutcomeManager(t *testing.T) (txmanager.TxManager, *txOutcome) {
	t.Helper()
	o := &txOutcome{}
	name := "eventbus_ambient_tx_" + t.Name()
	func() {
		defer func() { _ = recover() }() // re-runs (-count=N) re-register the same name
		sql.Register(name, outcomeDriver{o: o})
	}()
	db, err := sql.Open(name, "")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return txmanager.NewSQLTxManager(db), o
}

// pgxOutcomeTx is a fake pgx transaction.
type pgxOutcomeTx struct{ o *txOutcome }

func (p pgxOutcomeTx) Commit(context.Context) error   { p.o.commit(); return nil }
func (p pgxOutcomeTx) Rollback(context.Context) error { p.o.rollback(); return nil }

func pgxOutcomeManager() (txmanager.TxManager, *txOutcome) {
	o := &txOutcome{}
	return txmanager.NewPostgresTxManager(func(context.Context) (txmanager.PgxTx, error) {
		return pgxOutcomeTx{o: o}, nil
	}), o
}

// mongoOutcomeManager mimics session.WithTransaction: commit on nil,
// abort on error.
func mongoOutcomeManager() (txmanager.TxManager, *txOutcome) {
	o := &txOutcome{}
	return txmanager.NewMongoTxManager(func(ctx context.Context, fn func(context.Context) error) error {
		if err := fn(ctx); err != nil {
			o.rollback()
			return err
		}
		o.commit()
		return nil
	}), o
}

type publisher interface {
	Publish(ctx context.Context, event DomainEvent) error
}

func TestPublish_DoneCtxInsideAmbientTxRollsTheTransactionBack(t *testing.T) {
	local := newTestBus()
	ran := false
	local.Subscribe("order.created", func(context.Context, DomainEvent) error { ran = true; return nil })
	natsBus := &NATSBus{logger: newSilentLogger()} // the done-ctx guard returns before touching the connection

	buses := map[string]publisher{"LocalBus": local, "NATSBus": natsBus}
	for busName, bus := range buses {
		managers := map[string]func(*testing.T) (txmanager.TxManager, *txOutcome){
			"sql":   sqlOutcomeManager,
			"pgx":   func(*testing.T) (txmanager.TxManager, *txOutcome) { return pgxOutcomeManager() },
			"mongo": func(*testing.T) (txmanager.TxManager, *txOutcome) { return mongoOutcomeManager() },
		}
		for mgrName, mk := range managers {
			t.Run(busName+"/"+mgrName, func(t *testing.T) {
				tm, outcome := mk(t)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				err := tm.WithTransaction(ctx, func(txCtx context.Context) error {
					// The business write happened; then the client went away.
					cancel()
					return bus.Publish(txCtx, testEvent{name: "order.created"})
				})
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("WithTransaction = %v; want the skipped publish to fail the unit of work with context.Canceled", err)
				}
				commits, rollbacks := outcome.get()
				if commits != 0 || rollbacks != 1 {
					t.Fatalf("commits=%d rollbacks=%d; want the write rolled back, not committed without its event", commits, rollbacks)
				}
				if ran {
					t.Fatal("a handler ran for a skipped publish")
				}
			})
		}
	}
}

// TestPublish_DoneCtxOutsideTxStillSkipsWithNil pins that #5416 keeps the
// #3889/#4258 contract everywhere else: request-scoped code with no
// ambient transaction still gets a silent skip.
func TestPublish_DoneCtxOutsideTxStillSkipsWithNil(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := newTestBus().Publish(ctx, testEvent{name: "order.created"}); err != nil {
		t.Fatalf("LocalBus.Publish outside a tx = %v; want nil", err)
	}
	if err := (&NATSBus{logger: newSilentLogger()}).Publish(ctx, testEvent{name: "order.created"}); err != nil {
		t.Fatalf("NATSBus.Publish outside a tx = %v; want nil", err)
	}
}
