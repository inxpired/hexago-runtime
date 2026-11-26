package txmanager

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestSQLTxManager_BeginErrorWrapped pins the BeginTx-failure branch:
// a closed pool makes BeginTx fail; WithTransaction must surface a
// wrapped "txmanager: begin" error and never invoke fn.
func TestSQLTxManager_BeginErrorWrapped(t *testing.T) {
	db, _ := newProbeDB(t)
	if err := db.Close(); err != nil {
		t.Fatalf("close probe db: %v", err)
	}
	m := NewSQLTxManager(db)
	ran := false
	err := m.WithTransaction(context.Background(), func(context.Context) error {
		ran = true
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "txmanager: begin") {
		t.Errorf("closed pool must yield a wrapped begin error; got %v", err)
	}
	if ran {
		t.Error("fn must not run when BeginTx fails")
	}
}

// TestSQLTxManager_FnErrorRollsBackAndPropagates pins the fn-error
// branch: the original error propagates (errors.Is) and the tx is
// rolled back, not committed.
func TestSQLTxManager_FnErrorRollsBackAndPropagates(t *testing.T) {
	db, p := newProbeDB(t)
	m := NewSQLTxManager(db)
	want := errors.New("handler failed")
	got := m.WithTransaction(context.Background(), func(context.Context) error {
		return want
	})
	if !errors.Is(got, want) {
		t.Errorf("fn error must propagate; got %v want %v", got, want)
	}
	begun, committed, rolledBack := p.snapshot()
	if begun != 1 || committed != 0 || rolledBack != 1 {
		t.Errorf("want begun=1 committed=0 rolledBack=1; got begun=%d committed=%d rolledBack=%d",
			begun, committed, rolledBack)
	}
}
