package outbox_test

// store_conflict_5930_test.go — the per-dialect parts of "one ID, one
// immutable message" (#5930) that the shared contract suite cannot reach:
// failures of the new read-back, MySQL's collation-matched IDs and the
// header comparison. The rule itself runs against every store through
// outboxtest.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/outbox"
)

// wantEnqueueError fails unless err wraps target and names the record and the
// failing step.
func wantEnqueueError(t *testing.T, err, target error, step string) {
	t.Helper()
	if !errors.Is(err, target) || !strings.Contains(err.Error(), "enqueue r1") || !strings.Contains(err.Error(), step) {
		t.Fatalf("Enqueue error = %v, want %v wrapped with \"enqueue r1\" and %q", err, target, step)
	}
}

// A statement that fails after returning its row has not committed: the
// error must surface.
func TestSQLiteAndPostgresStore_ResultErrorAfterTheRowSurfaces_5930(t *testing.T) {
	ctx := context.Background()
	rec := outbox.Record{ID: "r1", Subject: "e"}

	f := newFakeSQLite()
	f.upsertErrAfterRow = true
	wantEnqueueError(t, outbox.NewSQLiteStore(f.openDB(t)).Enqueue(ctx, rec), errFakeInjected, "")

	pg := newPgFake()
	pg.upsertErrAfterRow = true
	wantEnqueueError(t, outbox.NewPostgresStore(pg.exec, pg.query).Enqueue(ctx, rec), errPgFakeInjected, "")
}

// MySQL's enqueue runs two statements in its own transaction when ctx has
// none: each step's failure surfaces and leaves nothing stored.
func TestMySQLStore_OwnTransactionFailuresStoreNothing_5930(t *testing.T) {
	for name, tc := range map[string]struct {
		arm  func(*myFakeDB)
		step string
	}{
		"begin":     {func(f *myFakeDB) { f.failBegin = true }, "begin"},
		"insert":    {func(f *myFakeDB) { f.failExecContains = "INSERT INTO `outbox`" }, ""},
		"read-back": {func(f *myFakeDB) { f.failQueryContains = "FOR UPDATE" }, "read the stored record"},
		"commit":    {func(f *myFakeDB) { f.failCommit = true }, "commit"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newMyFakeDB()
			s := outbox.NewMySQLStore(f.openDB(t))
			tc.arm(f)
			err := s.Enqueue(context.Background(), outbox.Record{ID: "r1", Subject: "e"})
			wantEnqueueError(t, err, errMyFakeInjected, tc.step)
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.rows) != 0 {
				t.Fatalf("a failed enqueue stored %d row(s), want 0", len(f.rows))
			}
		})
	}
}

// A case-insensitive collation matches an ID that differs only in case. Even
// with identical content that is a second record, which must not be reported
// as stored.
func TestMySQLStore_CollationMatchedIDConflicts_5930(t *testing.T) {
	ctx := context.Background()
	f := newMyFakeDB()
	f.foldIDs = true
	s := outbox.NewMySQLStore(f.openDB(t))
	if err := s.Enqueue(ctx, outbox.Record{ID: "AbC", Subject: "e"}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if err := s.Enqueue(ctx, outbox.Record{ID: "abc", Subject: "e"}); !errors.Is(err, outbox.ErrRecordConflict) {
		t.Fatalf("Enqueue of a collation-matched ID = %v, want outbox.ErrRecordConflict", err)
	}
}

// Headers are compared decoded, from their stored encoding: an identical
// retry whose bytes the encoder rewrites (invalid UTF-8) is still identical,
// and undecodable stored headers are an error, not a match.
func TestSQLStore_HeaderComparison_5930(t *testing.T) {
	ctx := context.Background()
	f := newFakeSQLite()
	s := outbox.NewSQLiteStore(f.openDB(t))
	odd := outbox.Record{ID: "r1", Subject: "e", Headers: map[string]string{"k": "a\xffb"}}
	for i := range 2 {
		if err := s.Enqueue(ctx, odd); err != nil {
			t.Fatalf("Enqueue %d: %v", i+1, err)
		}
	}
	f.mu.Lock()
	f.rows["r1"].headers = []byte("{not json")
	f.mu.Unlock()
	err := s.Enqueue(ctx, odd)
	if err == nil || errors.Is(err, outbox.ErrRecordConflict) || !strings.Contains(err.Error(), "decode the stored headers") {
		t.Fatalf("Enqueue over corrupt stored headers = %v, want a decode error", err)
	}
}

// The MongoDB read-back: its failure surfaces; finding nothing means a relay
// delivered the document in between, which is success.
func TestMongoStore_EnqueueReadBack_5930(t *testing.T) {
	ctx := context.Background()
	rec := outbox.Record{ID: "r1", Subject: "e"}

	f := newMongoFake()
	f.failReadBack = true
	wantEnqueueError(t, outbox.NewMongoStore(f).Enqueue(ctx, rec), errMongoFakeInjected, "read the stored record")

	gone := newMongoFake()
	gone.goneOnReadBack = true
	if err := outbox.NewMongoStore(gone).Enqueue(ctx, rec); err != nil {
		t.Fatalf("Enqueue with the document delivered before the read-back = %v, want nil", err)
	}
}
