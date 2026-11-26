package outbox_test

// store_origin_mysql_fake_test.go — origin scoping (#5734) on the MySQL
// store over its semantic fake: the in-place upgrade of a table created
// before the origin column (column, then the (origin, id) index, in that
// order), the boot race several binaries start together (ER_DUP_FIELDNAME
// and ER_DUP_KEYNAME on the losers must not fail the boot), an unscoped
// store never touching any of it, and the scoped statements' error paths.
// The fake proves the store's logic, not the dialect: the live MySQL e2e
// (in the code generator's test suite) runs the same upgrade
// against a real server, including the information_schema.STATISTICS probe
// and CREATE INDEX.

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/outbox"
)

// legacyMyFake returns a fake whose outbox table predates origin scoping: it
// has lease_token, no origin column, no index, and one pending row.
func legacyMyFake() *myFakeDB {
	f := newMyFakeDB()
	f.tableExists = true
	f.rows["legacy-1"] = &myFakeRow{id: "legacy-1", subject: "e", createdMicro: time.Now().UnixMicro()}
	return f
}

// TestMySQLStore_OriginUpgradesPreOriginTableInPlace: an unscoped store never
// touches a pre-origin table; a scoped store fails like a real server until
// its EnsureSchema adds the column and then the index, once (idempotent across
// boots), after which it claims the legacy empty-origin row and stamps its own writes.
func TestMySQLStore_OriginUpgradesPreOriginTableInPlace(t *testing.T) {
	ctx := context.Background()
	f := legacyMyFake()
	db := f.openDB(t)

	unscoped := outbox.NewMySQLStore(db)
	for i := range 2 {
		if err := unscoped.EnsureSchema(ctx); err != nil {
			t.Fatalf("unscoped EnsureSchema (call %d): %v", i+1, err)
		}
	}
	f.mu.Lock()
	if f.originAlterExecs != 0 || f.indexExecs != 0 || f.hasOrigin || f.hasOriginIndex {
		f.mu.Unlock()
		t.Fatalf("an unscoped EnsureSchema touched origin DDL: ALTERs=%d CREATE INDEXes=%d", f.originAlterExecs, f.indexExecs)
	}
	f.mu.Unlock()

	scoped := outbox.NewMySQLStore(db, outbox.WithStoreOrigin("svc-a"))
	if _, err := scoped.Claim(ctx, 1); !errors.Is(err, errMyNoOrigin) {
		t.Fatalf("scoped Claim on the un-upgraded table = %v, want the missing-origin-column error", err)
	}
	for i := range 2 {
		if err := scoped.EnsureSchema(ctx); err != nil {
			t.Fatalf("scoped EnsureSchema (call %d): %v", i+1, err)
		}
	}
	f.mu.Lock()
	alters, idxs, hasCol, hasIdx := f.originAlterExecs, f.indexExecs, f.hasOrigin, f.hasOriginIndex
	f.mu.Unlock()
	if !hasCol || !hasIdx || alters != 1 || idxs != 1 {
		t.Fatalf("after two scoped EnsureSchema calls: column=%v index=%v ALTERs=%d CREATE INDEXes=%d; want both present, exactly 1 each", hasCol, hasIdx, alters, idxs)
	}

	got, err := scoped.Claim(ctx, 10)
	if err != nil || len(got) != 1 || got[0].ID != "legacy-1" || got[0].Origin != "" {
		t.Fatalf("scoped Claim of the legacy row = (%v, %v), want legacy-1 with an empty Origin", got, err)
	}
	if err := scoped.MarkDelivered(ctx, got[0].LeaseToken, []string{"legacy-1"}); err != nil {
		t.Fatalf("MarkDelivered: %v", err)
	}
	if err := scoped.Enqueue(ctx, outbox.Record{ID: "new-1", Subject: "e", CreatedAt: time.Now()}); err != nil {
		t.Fatalf("scoped Enqueue: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r := f.rows["new-1"]; r == nil || r.origin != "svc-a" {
		t.Fatalf("scoped Enqueue stamped %+v, want origin svc-a", r)
	}
}

// TestMySQLStore_OriginIndexRaceIsTolerated is B3 on the fake: another binary
// created the (origin, id) index between this one's probe and CREATE INDEX
// (ER_DUP_KEYNAME); EnsureSchema re-probes and succeeds instead of failing
// the boot. The column-add race is covered alongside.
func TestMySQLStore_OriginIndexRaceIsTolerated(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*myFakeDB)
	}{
		{"index", func(f *myFakeDB) { f.indexRaceAdds = true }},
		{"column", func(f *myFakeDB) { f.originAlterRaceAdds = true }},
		{"both", func(f *myFakeDB) { f.indexRaceAdds, f.originAlterRaceAdds = true, true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := legacyMyFake()
			tc.set(f)
			s := outbox.NewMySQLStore(f.openDB(t), outbox.WithStoreOrigin("svc-a"))
			if err := s.EnsureSchema(context.Background()); err != nil {
				t.Fatalf("scoped EnsureSchema after a concurrent create: %v", err)
			}
		})
	}
}

// TestMySQLStore_OriginConcurrentFirstBoot starts several scoped binaries'
// EnsureSchema at once on a pre-origin table (the compose-up / rollout case):
// every one must succeed, and the column and index exist afterwards.
func TestMySQLStore_OriginConcurrentFirstBoot(t *testing.T) {
	const binaries = 8
	f := legacyMyFake()
	db := f.openDB(t)
	var wg sync.WaitGroup
	errs := make([]error, binaries)
	for i := range binaries {
		wg.Go(func() {
			s := outbox.NewMySQLStore(db, outbox.WithStoreOrigin("svc-"+string(rune('a'+i))))
			errs[i] = s.EnsureSchema(context.Background())
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("binary %d EnsureSchema: %v", i, err)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.hasOrigin || !f.hasOriginIndex {
		t.Fatalf("after %d concurrent boots: column=%v index=%v, want both", binaries, f.hasOrigin, f.hasOriginIndex)
	}
}

// TestMySQLStore_OriginErrorPathsWrapAndSurface fault-injects the
// origin-only statements.
func TestMySQLStore_OriginErrorPathsWrapAndSurface(t *testing.T) {
	ctx := context.Background()
	newStore := func(t *testing.T) (*myFakeDB, *outbox.MySQLStore) {
		f := newMyFakeDB()
		s := outbox.NewMySQLStore(f.openDB(t), outbox.WithStoreOrigin("svc-a"), outbox.WithStoreParkAfter(2))
		if err := s.EnsureSchema(ctx); err != nil {
			t.Fatalf("EnsureSchema: %v", err)
		}
		return f, s
	}
	wantErr := func(t *testing.T, err error, sub string) {
		t.Helper()
		if !errors.Is(err, errMyFakeInjected) || !strings.Contains(err.Error(), sub) {
			t.Fatalf("error = %v, want the injected failure wrapped with %q", err, sub)
		}
	}
	t.Run("ProbeColumn", func(t *testing.T) {
		f, s := newStore(t)
		f.failQueryContains = "COLUMN_NAME = 'origin'"
		wantErr(t, s.EnsureSchema(ctx), "add origin")
	})
	t.Run("AddColumn", func(t *testing.T) {
		f := legacyMyFake()
		s := outbox.NewMySQLStore(f.openDB(t), outbox.WithStoreOrigin("svc-a"))
		f.failExecContains = "ADD COLUMN `origin`"
		wantErr(t, s.EnsureSchema(ctx), "add origin")
	})
	t.Run("ProbeIndex", func(t *testing.T) {
		f, s := newStore(t)
		f.failQueryContains = "INDEX_NAME"
		wantErr(t, s.EnsureSchema(ctx), "origin index")
	})
	t.Run("CreateIndex", func(t *testing.T) {
		f := legacyMyFake()
		s := outbox.NewMySQLStore(f.openDB(t), outbox.WithStoreOrigin("svc-a"))
		f.failExecContains = "CREATE INDEX"
		wantErr(t, s.EnsureSchema(ctx), "origin index")
	})
	t.Run("ClaimScoped", func(t *testing.T) {
		f, s := newStore(t)
		f.failQueryContains = "`origin` FROM `outbox`"
		_, err := s.Claim(ctx, 1)
		wantErr(t, err, "claim")
	})
	t.Run("ClaimScopedScan", func(t *testing.T) {
		f, s := newStore(t)
		if err := s.Enqueue(ctx, outbox.Record{ID: "r1", Subject: "e", CreatedAt: time.Now()}); err != nil {
			t.Fatalf("seed: %v", err)
		}
		f.corruptCreatedAt = true
		if _, err := s.Claim(ctx, 1); err == nil || !strings.Contains(err.Error(), "claim scan") {
			t.Fatalf("scoped Claim scan error = %v", err)
		}
	})
	t.Run("ParkedCountScoped", func(t *testing.T) {
		f, s := newStore(t)
		f.failQueryContains = "origin IN"
		_, err := s.ParkedCount(ctx)
		wantErr(t, err, "parked count")
	})
}
