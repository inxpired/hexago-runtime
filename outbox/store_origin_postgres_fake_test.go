package outbox_test

// store_origin_postgres_fake_test.go — origin scoping (#5734) on the
// PostgreSQL store over its semantic fake seams: the in-place upgrade of a
// table created before the origin column (idempotent, untouched by an
// unscoped store) and the scoped statements' error paths. The live
// PostgreSQL e2e (in the code generator's test suite) runs the
// same upgrade against a real server.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/outbox"
)

// legacyPgFake returns a fake whose outbox table predates origin scoping: it
// has lease_token, no origin column, and one pending row.
func legacyPgFake() *pgFake {
	f := newPgFake()
	f.tableExists = true
	f.rows["legacy-1"] = &pgFakeRow{id: "legacy-1", subject: "e", createdMicro: time.Now().UnixMicro()}
	return f
}

// TestPostgresStore_OriginUpgradesPreOriginTableInPlace: an unscoped store
// never touches a pre-origin table; a scoped store fails like a real server
// until its EnsureSchema adds the column once (idempotent across boots),
// after which it claims the legacy empty-origin row and stamps its writes.
func TestPostgresStore_OriginUpgradesPreOriginTableInPlace(t *testing.T) {
	ctx := context.Background()
	f := legacyPgFake()

	unscoped := outbox.NewPostgresStore(f.exec, f.query)
	for i := range 2 {
		if err := unscoped.EnsureSchema(ctx); err != nil {
			t.Fatalf("unscoped EnsureSchema (call %d): %v", i+1, err)
		}
	}
	f.mu.Lock()
	if f.originAlterExecs != 0 || f.hasOrigin {
		f.mu.Unlock()
		t.Fatalf("an unscoped EnsureSchema touched the origin column: ALTERs=%d hasOrigin=%v", f.originAlterExecs, f.hasOrigin)
	}
	f.mu.Unlock()

	scoped := outbox.NewPostgresStore(f.exec, f.query, outbox.WithStoreOrigin("svc-a"))
	if _, err := scoped.Claim(ctx, 1); !errors.Is(err, errPgNoOrigin) {
		t.Fatalf("scoped Claim on the un-upgraded table = %v, want the missing-origin-column error", err)
	}
	for i := range 2 {
		if err := scoped.EnsureSchema(ctx); err != nil {
			t.Fatalf("scoped EnsureSchema (call %d): %v", i+1, err)
		}
	}
	f.mu.Lock()
	alters, has := f.originAlterExecs, f.hasOrigin
	f.mu.Unlock()
	if !has || alters != 1 {
		t.Fatalf("after two scoped EnsureSchema calls: origin present=%v, ALTERs=%d; want true and exactly 1 (the probe gates the ALTER)", has, alters)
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

// TestPostgresStore_OriginErrorPathsWrapAndSurface fault-injects the
// origin-only statements.
func TestPostgresStore_OriginErrorPathsWrapAndSurface(t *testing.T) {
	ctx := context.Background()
	newStore := func(t *testing.T) (*pgFake, *outbox.PostgresStore) {
		f := newPgFake()
		s := outbox.NewPostgresStore(f.exec, f.query, outbox.WithStoreOrigin("svc-a"), outbox.WithStoreParkAfter(2))
		if err := s.EnsureSchema(ctx); err != nil {
			t.Fatalf("EnsureSchema: %v", err)
		}
		return f, s
	}
	wantErr := func(t *testing.T, err error, sub string) {
		t.Helper()
		if !errors.Is(err, errPgFakeInjected) || !strings.Contains(err.Error(), sub) {
			t.Fatalf("error = %v, want the injected failure wrapped with %q", err, sub)
		}
	}
	t.Run("ProbeOrigin", func(t *testing.T) {
		f, s := newStore(t)
		f.failQueryContains = "attname = 'origin'"
		wantErr(t, s.EnsureSchema(ctx), "probe origin")
	})
	t.Run("AddOrigin", func(t *testing.T) {
		f := legacyPgFake()
		s := outbox.NewPostgresStore(f.exec, f.query, outbox.WithStoreOrigin("svc-a"))
		f.failExecContains = "ADD COLUMN IF NOT EXISTS origin"
		wantErr(t, s.EnsureSchema(ctx), "add origin")
	})
	t.Run("EnqueueScoped", func(t *testing.T) {
		f, s := newStore(t)
		f.failQueryContains = "INSERT INTO outbox"
		wantErr(t, s.Enqueue(ctx, outbox.Record{ID: "r1", CreatedAt: time.Now()}), "enqueue r1")
	})
	t.Run("ClaimScoped", func(t *testing.T) {
		f, s := newStore(t)
		f.failQueryContains = "origin = $6"
		_, err := s.Claim(ctx, 1)
		wantErr(t, err, "claim")
	})
	t.Run("ClaimScopedScan", func(t *testing.T) {
		f, s := newStore(t)
		if err := s.Enqueue(ctx, outbox.Record{ID: "r1", Subject: "e", CreatedAt: time.Now()}); err != nil {
			t.Fatalf("seed: %v", err)
		}
		f.scanErr = true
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
