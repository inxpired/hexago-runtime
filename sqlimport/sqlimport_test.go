package sqlimport

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

// targetCustomer is the test stand-in for a domain entity loaded by Map
// and persisted by Load. The shape is intentionally trivial — the
// package's behavior under test is the row → T pipeline, not the
// shape of T.
type targetCustomer struct {
	LegacyID int64
	Name     string
}

func TestRun_HappyPath_ProjectsRowsThroughMapAndLoad(t *testing.T) {
	res := &fakeResult{
		cols: []string{"id", "name"},
		rows: []fakeRow{
			{int64(1), []byte("Alice")},
			{int64(2), []byte("Bob")},
			{int64(3), []byte("Carol")},
		},
	}
	db := registerFakeDriver(nextDriverName("happy"), res)
	defer func() { _ = db.Close() }()

	var loaded []targetCustomer
	stats, err := Run(context.Background(), db, Mapping[targetCustomer]{
		SourceTable:   "customers",
		SourceColumns: []string{"id", "name"},
		Map: func(row map[string]any) (targetCustomer, error) {
			id, _ := row["id"].(int64)
			nameBytes, _ := row["name"].([]byte)
			return targetCustomer{LegacyID: id, Name: string(nameBytes)}, nil
		},
		Load: func(_ context.Context, c targetCustomer) error {
			loaded = append(loaded, c)
			return nil
		},
	})

	if err != nil {
		t.Fatalf("Run: got err %v, want nil", err)
	}
	if stats.Read != 3 || stats.Loaded != 3 || stats.Skipped != 0 || stats.Failed != 0 {
		t.Fatalf("Stats: got %+v, want {Read:3 Loaded:3 Skipped:0 Failed:0}", stats)
	}
	if len(loaded) != 3 || loaded[0].Name != "Alice" || loaded[2].LegacyID != 3 {
		t.Fatalf("loaded: got %+v", loaded)
	}
}

func TestRun_SkipRow_FromMap_IncrementsSkipped(t *testing.T) {
	res := &fakeResult{
		cols: []string{"id", "name", "deleted"},
		rows: []fakeRow{
			{int64(1), []byte("Alice"), int64(0)},
			{int64(2), []byte("Bob"), int64(1)}, // soft-deleted
			{int64(3), []byte("Carol"), int64(0)},
		},
	}
	db := registerFakeDriver(nextDriverName("skip"), res)
	defer func() { _ = db.Close() }()

	stats, err := Run(context.Background(), db, Mapping[targetCustomer]{
		SourceTable: "customers",
		Map: func(row map[string]any) (targetCustomer, error) {
			if d, _ := row["deleted"].(int64); d == 1 {
				return targetCustomer{}, ErrSkipRow
			}
			id, _ := row["id"].(int64)
			return targetCustomer{LegacyID: id}, nil
		},
		Load: func(_ context.Context, _ targetCustomer) error { return nil },
	})

	if err != nil {
		t.Fatalf("Run: got err %v, want nil", err)
	}
	if stats.Read != 3 || stats.Loaded != 2 || stats.Skipped != 1 || stats.Failed != 0 {
		t.Fatalf("Stats: got %+v, want {Read:3 Loaded:2 Skipped:1 Failed:0}", stats)
	}
}

func TestRun_DuplicateWithoutOnDuplicate_SilentSkip(t *testing.T) {
	res := &fakeResult{
		cols: []string{"id"},
		rows: []fakeRow{
			{int64(1)},
			{int64(2)},
		},
	}
	db := registerFakeDriver(nextDriverName("dup-silent"), res)
	defer func() { _ = db.Close() }()

	stats, err := Run(context.Background(), db, Mapping[targetCustomer]{
		SourceTable: "customers",
		Map: func(row map[string]any) (targetCustomer, error) {
			id, _ := row["id"].(int64)
			return targetCustomer{LegacyID: id}, nil
		},
		Load: func(_ context.Context, c targetCustomer) error {
			if c.LegacyID == 2 {
				return ErrDuplicate
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Run: got err %v, want nil", err)
	}
	if stats.Loaded != 1 || stats.Skipped != 1 || stats.Failed != 0 {
		t.Fatalf("Stats: got %+v, want {Read:2 Loaded:1 Skipped:1 Failed:0}", stats)
	}
}

func TestRun_DuplicateWithOnDuplicate_Counts(t *testing.T) {
	res := &fakeResult{
		cols: []string{"id"},
		rows: []fakeRow{
			{int64(1)},
			{int64(2)},
		},
	}
	db := registerFakeDriver(nextDriverName("dup-handled"), res)
	defer func() { _ = db.Close() }()

	merged := 0
	stats, err := Run(context.Background(), db, Mapping[targetCustomer]{
		SourceTable: "customers",
		Map: func(row map[string]any) (targetCustomer, error) {
			id, _ := row["id"].(int64)
			return targetCustomer{LegacyID: id}, nil
		},
		Load: func(_ context.Context, _ targetCustomer) error { return ErrDuplicate },
		OnDuplicate: func(_ context.Context, _ targetCustomer) error {
			merged++
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Run: got err %v, want nil", err)
	}
	if merged != 2 || stats.Loaded != 2 {
		t.Fatalf("Stats: %+v, merged=%d, want both 2", stats, merged)
	}
}

func TestRun_DuplicateWithOnDuplicateError_IncrementsFailed(t *testing.T) {
	res := &fakeResult{
		cols: []string{"id"},
		rows: []fakeRow{{int64(1)}},
	}
	db := registerFakeDriver(nextDriverName("dup-err"), res)
	defer func() { _ = db.Close() }()

	stats, err := Run(context.Background(), db, Mapping[targetCustomer]{
		SourceTable: "customers",
		Map:         func(_ map[string]any) (targetCustomer, error) { return targetCustomer{}, nil },
		Load:        func(_ context.Context, _ targetCustomer) error { return ErrDuplicate },
		OnDuplicate: func(_ context.Context, _ targetCustomer) error {
			return errors.New("merge conflict")
		},
	})
	if err == nil || !strings.Contains(err.Error(), "merge conflict") {
		t.Fatalf("Run: got err %v, want one wrapping 'merge conflict'", err)
	}
	if stats.Failed != 1 || stats.Loaded != 0 {
		t.Fatalf("Stats: got %+v, want Failed:1 Loaded:0", stats)
	}
}

func TestRun_MapError_IncrementsFailed_AndPreservesFirst(t *testing.T) {
	res := &fakeResult{
		cols: []string{"id"},
		rows: []fakeRow{
			{int64(1)},
			{int64(2)},
			{int64(3)},
		},
	}
	db := registerFakeDriver(nextDriverName("map-err"), res)
	defer func() { _ = db.Close() }()

	stats, err := Run(context.Background(), db, Mapping[targetCustomer]{
		SourceTable: "customers",
		Map: func(row map[string]any) (targetCustomer, error) {
			id, _ := row["id"].(int64)
			if id == 2 {
				return targetCustomer{}, errors.New("first-failure")
			}
			if id == 3 {
				return targetCustomer{}, errors.New("second-failure")
			}
			return targetCustomer{LegacyID: id}, nil
		},
		Load: func(_ context.Context, _ targetCustomer) error { return nil },
	})
	if err == nil || !strings.Contains(err.Error(), "first-failure") {
		t.Fatalf("Run: got err %v, want one wrapping 'first-failure'", err)
	}
	if stats.Loaded != 1 || stats.Failed != 2 {
		t.Fatalf("Stats: got %+v, want Loaded:1 Failed:2", stats)
	}
}

func TestRun_LoadError_IncrementsFailed(t *testing.T) {
	res := &fakeResult{
		cols: []string{"id"},
		rows: []fakeRow{{int64(1)}},
	}
	db := registerFakeDriver(nextDriverName("load-err"), res)
	defer func() { _ = db.Close() }()

	stats, err := Run(context.Background(), db, Mapping[targetCustomer]{
		SourceTable: "customers",
		Map:         func(_ map[string]any) (targetCustomer, error) { return targetCustomer{}, nil },
		Load: func(_ context.Context, _ targetCustomer) error {
			return errors.New("constraint violated")
		},
	})
	if err == nil || !strings.Contains(err.Error(), "constraint violated") {
		t.Fatalf("Run: got err %v, want one wrapping 'constraint violated'", err)
	}
	if stats.Failed != 1 {
		t.Fatalf("Stats: got %+v, want Failed:1", stats)
	}
}

func TestRun_RejectsMissingMap(t *testing.T) {
	_, err := Run[targetCustomer](context.Background(), nil, Mapping[targetCustomer]{
		SourceTable: "x",
		Load:        func(_ context.Context, _ targetCustomer) error { return nil },
	})
	if !errors.Is(err, ErrNoMap) {
		t.Fatalf("Run: got %v, want ErrNoMap", err)
	}
}

func TestRun_RejectsMissingLoad(t *testing.T) {
	_, err := Run[targetCustomer](context.Background(), nil, Mapping[targetCustomer]{
		SourceTable: "x",
		Map:         func(_ map[string]any) (targetCustomer, error) { return targetCustomer{}, nil },
	})
	if !errors.Is(err, ErrNoLoad) {
		t.Fatalf("Run: got %v, want ErrNoLoad", err)
	}
}

func TestRun_RejectsMissingTable(t *testing.T) {
	_, err := Run[targetCustomer](context.Background(), nil, Mapping[targetCustomer]{
		Map:  func(_ map[string]any) (targetCustomer, error) { return targetCustomer{}, nil },
		Load: func(_ context.Context, _ targetCustomer) error { return nil },
	})
	if !errors.Is(err, ErrNoTable) {
		t.Fatalf("Run: got %v, want ErrNoTable", err)
	}
}

func TestRun_RejectsNilDB(t *testing.T) {
	_, err := Run[targetCustomer](context.Background(), nil, Mapping[targetCustomer]{
		SourceTable: "x",
		Map:         func(_ map[string]any) (targetCustomer, error) { return targetCustomer{}, nil },
		Load:        func(_ context.Context, _ targetCustomer) error { return nil },
	})
	if err == nil || !strings.Contains(err.Error(), "db is nil") {
		t.Fatalf("Run: got %v, want 'db is nil'", err)
	}
}

func TestRun_QueryError_Surfaces(t *testing.T) {
	driverName := nextDriverName("query-err")
	sql.Register(driverName, &failingQueryDriver{queryErr: errors.New("table missing")})
	db, err := sql.Open(driverName, "")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	_, runErr := Run(context.Background(), db, Mapping[targetCustomer]{
		SourceTable: "missing",
		Map:         func(_ map[string]any) (targetCustomer, error) { return targetCustomer{}, nil },
		Load:        func(_ context.Context, _ targetCustomer) error { return nil },
	})
	if runErr == nil || !strings.Contains(runErr.Error(), "table missing") {
		t.Fatalf("Run: got %v, want one wrapping 'table missing'", runErr)
	}
}

func TestRun_ContextCancellationStopsIteration(t *testing.T) {
	res := &fakeResult{
		cols: []string{"id"},
		rows: []fakeRow{{int64(1)}, {int64(2)}, {int64(3)}, {int64(4)}, {int64(5)}},
	}
	db := registerFakeDriver(nextDriverName("ctx-cancel"), res)
	defer func() { _ = db.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	stats, err := Run(ctx, db, Mapping[targetCustomer]{
		SourceTable: "customers",
		Map: func(row map[string]any) (targetCustomer, error) {
			id, _ := row["id"].(int64)
			if id == 3 {
				cancel()
			}
			return targetCustomer{LegacyID: id}, nil
		},
		Load: func(_ context.Context, _ targetCustomer) error { return nil },
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run: got %v, want context.Canceled", err)
	}
	if stats.Read >= 5 {
		t.Fatalf("Stats.Read: got %d, want < 5 (cancellation should have short-circuited)", stats.Read)
	}
}

func TestRun_BuildsSelectStarWithoutColumns(t *testing.T) {
	got := buildQuery("customers", nil, "")
	want := "SELECT * FROM `customers`"
	if got != want {
		t.Fatalf("buildQuery: got %q, want %q", got, want)
	}
}

func TestRun_BuildsExplicitColumns(t *testing.T) {
	got := buildQuery("customers", []string{"id", "name"}, "")
	want := "SELECT `id`, `name` FROM `customers`"
	if got != want {
		t.Fatalf("buildQuery: got %q, want %q", got, want)
	}
}

func TestRun_AppendsWhereClause(t *testing.T) {
	got := buildQuery("orders", []string{"id"}, "deleted = 0")
	want := "SELECT `id` FROM `orders` WHERE deleted = 0"
	if got != want {
		t.Fatalf("buildQuery: got %q, want %q", got, want)
	}
}

// TestBuildQuery_TableAlwaysBacktickQuoted_2228 is the regression test
// for issue #2228. buildQuery ALWAYS backtick-quotes the table name via
// quoteIdent — even when the caller passes a plain lowercase identifier.
// This makes the package MySQL-only: Postgres and MSSQL reject backtick
// quoting as a syntax error.
//
// The test pins the CURRENT behavior (MySQL backticks for table) so that
// any future change introducing Postgres-compatible quoting (e.g. a
// dialect option) causes this test to be updated intentionally — not
// silently skipped. See issue #2228 and package godoc for the MySQL-only
// disclaimer added in the same fix wave.
func TestBuildQuery_TableAlwaysBacktickQuoted_2228(t *testing.T) {
	cases := []struct {
		name  string
		table string
		want  string
	}{
		{
			name:  "lowercase plain identifier",
			table: "customers",
			want:  "SELECT * FROM `customers`",
		},
		{
			name:  "mixed case identifier",
			table: "CustomerRecords",
			want:  "SELECT * FROM `CustomerRecords`",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := buildQuery(tc.table, nil, "")
			if got != tc.want {
				t.Errorf("buildQuery(%q) = %q, want %q (MySQL backticks always applied, #2228)", tc.table, got, tc.want)
			}
		})
	}
}

// TestQuoteIdent_BasicQuoting pins the MySQL-correct identifier quoting
// behavior after the #sec-C4 fix removed the fragile "already-quoted" shortcut.
// All identifiers are now unconditionally wrapped in backticks with embedded
// backticks doubled, matching the MySQL identifier-escaping convention.
func TestQuoteIdent_BasicQuoting(t *testing.T) {
	cases := map[string]string{
		// Empty string is a special case: returned unchanged.
		"": "",
		// Plain identifier: wrapped in backticks.
		"plain": "`plain`",
		// A string that already had surrounding backticks: the backticks are
		// doubled and the whole thing is re-wrapped. This is the correct
		// MySQL-safe behavior — the fragile pre-quoted shortcut that returned
		// such values verbatim has been removed (#sec-C4).
		"`backticked`": "```backticked```",
		// A double-quoted identifier: wrapped in backticks (MySQL uses backticks,
		// not ANSI double-quotes; double-quotes inside an identifier are safe).
		`"doubled"`: "`\"doubled\"`",
	}
	for in, want := range cases {
		if got := quoteIdent(in); got != want {
			t.Errorf("quoteIdent(%q): got %q, want %q", in, got, want)
		}
	}
}
