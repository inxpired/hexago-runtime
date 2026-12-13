package sqlerr_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"

	"github.com/inxpired/hexago-runtime/errcat"
	"github.com/inxpired/hexago-runtime/grpcerr"
	"github.com/inxpired/hexago-runtime/httperr"
	"github.com/inxpired/hexago-runtime/sqlerr"
)

// pgError mirrors the fields the generated adapter reads off a
// *pgconn.PgError (this module's go.mod carries no SQL driver, so the
// driver-typed cases live in the generated adapter's own sibling test —
// outbound_postgresql_test.go.tmpl). Its Error() deliberately quotes the
// statement and the value, so the client-safety assertions below can prove
// none of it leaks.
type pgError struct{ Code, Message string }

func (e *pgError) Error() string {
	return "ERROR: " + e.Message + ` (SQLSTATE ` + e.Code + `) in INSERT INTO "book" VALUES ($1)`
}

// mysqlError mirrors *mysql.MySQLError's Number / Message.
type mysqlError struct {
	Number  uint16
	Message string
}

func (e *mysqlError) Error() string { return fmt.Sprintf("Error %d: %s", e.Number, e.Message) }

// driverLeaks are fragments of the driver's own text — statement, value,
// SQLSTATE, error number — that must never reach a client message.
var driverLeaks = []string{"INSERT", "SQLSTATE", "3000000000", "Error 1", "int4", "'abc'", "c-9", "failed to encode"}

func assertClassified(t *testing.T, got, cause error, wantKind sqlerr.Kind, wantMsg string) {
	t.Helper()
	var se *sqlerr.Error
	if !errors.As(got, &se) {
		t.Fatalf("got %T %q, want a *sqlerr.Error", got, got)
	}
	if se.Kind != wantKind {
		t.Errorf("Kind = %v (%q), want %v (%q)", se.Kind, se.Kind.String(), wantKind, wantKind.String())
	}
	if got.Error() != wantMsg {
		t.Errorf("Error() = %q, want %q", got.Error(), wantMsg)
	}
	wantCat := errcat.BadRequest
	if wantKind == sqlerr.StillReferenced {
		wantCat = errcat.Conflict
	}
	if c := errcat.CategoryOf(got); c != wantCat {
		t.Errorf("errcat.CategoryOf = %v, want %v", c, wantCat)
	}
	// Wrapping is preserved: the original driver error is still reachable.
	if !errors.Is(got, cause) {
		t.Errorf("errors.Is(classified, driverErr) = false — Unwrap must return the driver error")
	}
	if u := errors.Unwrap(got); u == nil || !errors.Is(u, cause) || u.Error() != cause.Error() {
		t.Errorf("Unwrap() = %v, want the driver error itself", u)
	}
	for _, leak := range driverLeaks {
		if strings.Contains(got.Error(), leak) {
			t.Errorf("client message %q leaks driver detail %q", got.Error(), leak)
		}
	}
}

// assertUnchanged asserts got is cause handed back untouched: classified
// nowhere in its chain, still cause by errors.Is with cause's own message,
// and so still Internal (500) with its raw text kept server-side.
func assertUnchanged(t *testing.T, label string, got, cause error) {
	t.Helper()
	var se *sqlerr.Error
	if errors.As(got, &se) {
		t.Errorf("%s: classified as %q, want the driver error returned unchanged", label, got)
		return
	}
	if !errors.Is(got, cause) || got.Error() != cause.Error() {
		t.Errorf("%s: got %v, want the driver error itself", label, got)
	}
	if c := errcat.CategoryOf(got); c != errcat.Internal {
		t.Errorf("%s: CategoryOf = %v, want Internal", label, c)
	}
}

// TestPostgres_ClassifiesEveryMappedSQLSTATE pins the table for
// Postgres: every data / constraint SQLSTATE a client value can provoke maps
// to its 4xx kind, naming the column when the driver reported one.
func TestPostgres_ClassifiesEveryMappedSQLSTATE(t *testing.T) {
	cases := []struct {
		name, code, column, detail string
		op                         sqlerr.Op
		want                       sqlerr.Kind
		wantMsg                    string
	}{
		{"22003 numeric_value_out_of_range", "22003", "", "", sqlerr.Write, sqlerr.OutOfRange, "field value out of range"},
		{"22003 with column", "22003", "price", "", sqlerr.Write, sqlerr.OutOfRange, "field value out of range: price"},
		{"22001 string_data_right_truncation", "22001", "", "", sqlerr.Write, sqlerr.TooLong, "field value too long"},
		{"22007 invalid_datetime_format", "22007", "", "", sqlerr.Write, sqlerr.InvalidValue, "invalid field value"},
		{"22008 datetime_field_overflow", "22008", "", "", sqlerr.Write, sqlerr.InvalidValue, "invalid field value"},
		{"22P02 invalid_text_representation", "22P02", "", "", sqlerr.Write, sqlerr.InvalidValue, "invalid field value"},
		{"22021 character_not_in_repertoire (#5451)", "22021", "", "", sqlerr.Write, sqlerr.InvalidValue, "invalid field value"},
		{"22P05 untranslatable_character (#5451)", "22P05", "", "", sqlerr.Write, sqlerr.InvalidValue, "invalid field value"},
		{"23502 not_null_violation", "23502", "title", "Failing row contains (b-1, null).", sqlerr.Write, sqlerr.NotNull, "required field missing: title"},
		{"23514 check_violation", "23514", "", "Failing row contains (b-1, 0).", sqlerr.Write, sqlerr.CheckViolation, "field value violates a check constraint"},
		{"23503 foreign_key_violation on write", "23503", "", `Key (customer_id)=(c-9) is not present in table "customer".`, sqlerr.Write, sqlerr.InvalidReference, "invalid reference: customer_id"},
		{"23503 on write, untranslatable detail", "23503", "", "", sqlerr.Write, sqlerr.InvalidReference, "invalid reference"},
		{"23503 foreign_key_violation on delete", "23503", "", `Key (id)=(c-9) is still referenced from table "order".`, sqlerr.Delete, sqlerr.StillReferenced, "record is still referenced"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cause := &pgError{Code: tc.code, Message: `value "3000000000" is out of range for type int4`}
			got := sqlerr.Postgres(cause, tc.op, tc.code, tc.column, tc.detail)
			assertClassified(t, got, cause, tc.want, tc.wantMsg)
		})
	}
}

// TestPostgres_UnmappedStaysInternal: an SQLSTATE outside the table — a
// syntax error, a serialization failure, the unique violation the adapter
// maps to ErrAlreadyExists itself — comes back as the SAME error, so it
// keeps its Internal (500) category and its raw text stays server-side.
func TestPostgres_UnmappedStaysInternal(t *testing.T) {
	for _, code := range []string{"42601", "40001", "23505", "08006", ""} {
		cause := &pgError{Code: code, Message: "boom"}
		assertUnchanged(t, "code "+code, sqlerr.Postgres(cause, sqlerr.Write, code, "price", ""), cause)
	}
	if sqlerr.Postgres(nil, sqlerr.Write, "22003", "", "") != nil {
		t.Error("Postgres(nil, …) must return nil")
	}
}

// TestPgxEncode_ClassifiesClientSideRangeRefusal pins the shape the consumer
// actually hit: under pgx's default statement-cache mode the
// out-of-range value never reaches the server — pgx refuses to encode it
// against the prepared statement's int4 parameter. The failing args[N]
// index names the column through argColumns.
func TestPgxEncode_ClassifiesClientSideRangeRefusal(t *testing.T) {
	cols := []string{"id", "title", "price", "created_at"}
	cases := []struct {
		name    string
		index   int
		value   any
		refusal string // pgtype's own error — the chain's innermost
		wantMsg string
	}{
		{"above max, named", 2, int64(3000000000), "3000000000 is greater than maximum value for int4", "field value out of range: price"},
		{"below min, named", 2, int64(-3000000000), "-3000000000 is less than minimum value for int4", "field value out of range: price"},
		{"float into int8", 2, float64(1e19), "10000000000000000000.000000 is greater than maximum value for int64", "field value out of range: price"},
		{"index past argColumns", 9, int64(3000000000), "3000000000 is greater than maximum value for int4", "field value out of range"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// pgx's extended-query builder wraps pgtype's encode error, which
			// wraps the plan's range refusal, exactly so.
			cause := fmt.Errorf("failed to encode args[%d]: %w", tc.index,
				fmt.Errorf("unable to encode %#v into binary format for int4 (OID 23): %w", tc.value, errors.New(tc.refusal)))
			got := sqlerr.PgxEncode(cause, cols)
			assertClassified(t, got, cause, sqlerr.OutOfRange, tc.wantMsg)
		})
	}
	// No argColumns at all still classifies, without a column.
	cause := pgxEncodeFailure(2, int64(3000000000), errors.New(cases[0].refusal))
	assertClassified(t, sqlerr.PgxEncode(cause, nil), cause, sqlerr.OutOfRange, "field value out of range")
	// A caller's own %w wrapper around pgx's chain keeps it classifiable.
	wrapped := fmt.Errorf("save book: %w", cause)
	assertClassified(t, sqlerr.PgxEncode(wrapped, cols), wrapped, sqlerr.OutOfRange, "field value out of range: price")
}

// TestPgxEncode_OtherFailuresStayInternal: an encode failure that is not a
// range refusal (an unsupported Go type — a server bug), and a non-encode
// error that merely mentions a maximum, are returned unchanged.
func TestPgxEncode_OtherFailuresStayInternal(t *testing.T) {
	for _, msg := range []string{
		"failed to encode args[1]: unable to encode main.thing{} into binary format for text (OID 25): cannot find encode plan",
		"connection reset; 5 is greater than maximum value for retries",
		"conn closed",
	} {
		cause := errors.New(msg)
		assertUnchanged(t, msg, sqlerr.PgxEncode(cause, []string{"a", "b"}), cause)
	}
	if sqlerr.PgxEncode(nil, nil) != nil {
		t.Error("PgxEncode(nil, …) must return nil")
	}
}

// pgxEncodeFailure builds an encode failure exactly as pgx v5 chains it:
// the extended-query builder's "failed to encode args[N]: %w" around
// pgtype's newEncodeError "unable to encode %#v into binary format for
// <type> (OID n): %w" around the plan's own error, cause.
func pgxEncodeFailure(index int, value any, cause error) error {
	return fmt.Errorf("failed to encode args[%d]: %w", index,
		fmt.Errorf("unable to encode %#v into binary format for text (OID 25): %w", value, cause))
}

// TestPgxEncode_CraftedValueWithRangePhraseStaysInternal: the encode chain
// quotes the client's VALUE (pgtype's %#v, or a plan error that echoes its
// input), so a value whose text carries the range phrase must not turn an
// unrelated encode failure — a server bug, Internal — into a 400. Only the
// chain's innermost error, the pgtype range refusal itself, may match.
func TestPgxEncode_CraftedValueWithRangePhraseStaysInternal(t *testing.T) {
	type thing struct{ Name string }
	const phrase = "5 is greater than maximum value for int4"
	for _, tc := range []struct {
		name  string
		cause error
	}{
		{
			// The phrase sits inside the %#v-quoted value; the real cause is
			// an unsupported Go type.
			"phrase in a quoted struct value",
			pgxEncodeFailure(1, thing{Name: phrase}, errors.New("cannot find encode plan")),
		},
		{
			"phrase in a quoted string value",
			pgxEncodeFailure(1, "x: "+phrase, errors.New("cannot find encode plan")),
		},
		{
			// A plan error that echoes its input UNQUOTED at its end ("cannot
			// parse UUID %v"): the text after the chain's last ": " is the
			// bare phrase, so only the whole innermost message may be matched.
			"phrase at the end of an unquoted plan error",
			pgxEncodeFailure(0, "x: "+phrase, fmt.Errorf("cannot parse UUID %v", "x: "+phrase)),
		},
		{
			// The whole chain flattened into one error: no innermost range
			// refusal exists to match.
			"flattened chain",
			errors.New("failed to encode args[1]: unable to encode \"x\" into binary format for text (OID 25): " + phrase),
		},
		{
			// The range refusal shape with trailing text is not pgtype's.
			"innermost with trailing text",
			pgxEncodeFailure(1, int64(5), errors.New(phrase+" (retry)")),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(tc.cause.Error(), phrase) {
				t.Fatalf("precondition: the failure text %q must carry the range phrase", tc.cause)
			}
			assertUnchanged(t, tc.name, sqlerr.PgxEncode(tc.cause, []string{"id", "title"}), tc.cause)
		})
	}
}

// TestMySQL_ClassifiesEveryMappedNumber pins the MySQL half of the table,
// with the real server messages (mysql 8.0) the column is read from.
func TestMySQL_ClassifiesEveryMappedNumber(t *testing.T) {
	cases := []struct {
		number  uint16
		message string
		want    sqlerr.Kind
		wantMsg string
	}{
		{1264, "Out of range value for column 'price' at row 1", sqlerr.OutOfRange, "field value out of range: price"},
		{1406, "Data too long for column 'title' at row 1", sqlerr.TooLong, "field value too long: title"},
		{1292, "Incorrect date value: '2020-13-45' for column 'due_on' at row 1", sqlerr.InvalidValue, "invalid field value: due_on"},
		// The value is quoted BEFORE the column and may itself contain the
		// marker phrase; the LAST "for column '" is the real one.
		{1366, "Incorrect integer value: 'abc for column 'x' ' for column 'qty' at row 1", sqlerr.InvalidValue, "invalid field value: qty"},
		{1048, "Column 'title' cannot be null", sqlerr.NotNull, "required field missing: title"},
		{3819, "Check constraint 'book_chk_1' is violated.", sqlerr.CheckViolation, "field value violates a check constraint"},
		{1452, "Cannot add or update a child row: a foreign key constraint fails (`app`.`order`, CONSTRAINT `order_ibfk_1` FOREIGN KEY (`customer_id`) REFERENCES `customer` (`id`))", sqlerr.InvalidReference, "invalid reference: customer_id"},
		{1216, "Cannot add or update a child row: a foreign key constraint fails", sqlerr.InvalidReference, "invalid reference"},
		{1451, "Cannot delete or update a parent row: a foreign key constraint fails (`app`.`order`, CONSTRAINT `order_ibfk_1` FOREIGN KEY (`customer_id`) REFERENCES `customer` (`id`))", sqlerr.StillReferenced, "record is still referenced"},
		{1217, "Cannot delete or update a parent row: a foreign key constraint fails", sqlerr.StillReferenced, "record is still referenced"},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.number), func(t *testing.T) {
			cause := &mysqlError{Number: tc.number, Message: tc.message}
			got := sqlerr.MySQL(cause, tc.number, tc.message)
			assertClassified(t, got, cause, tc.want, tc.wantMsg)
		})
	}
}

// TestMySQL_UnmappedStaysInternal: the duplicate-entry number the adapter
// maps itself (1062), a deadlock, an access error — returned unchanged.
func TestMySQL_UnmappedStaysInternal(t *testing.T) {
	for _, n := range []uint16{1062, 1213, 1045, 0} {
		cause := &mysqlError{Number: n, Message: "for column 'price'"}
		assertUnchanged(t, fmt.Sprintf("number %d", n), sqlerr.MySQL(cause, n, cause.Message), cause)
	}
	if sqlerr.MySQL(nil, 1264, "") != nil {
		t.Error("MySQL(nil, …) must return nil")
	}
}

// TestSQLite_ClassifiesConstraintCodes pins the SQLite half: the extended
// result codes modernc.org/sqlite reports for NOT NULL / CHECK / FOREIGN KEY
// (messages as modernc renders them).
func TestSQLite_ClassifiesConstraintCodes(t *testing.T) {
	cases := []struct {
		name    string
		code    int
		message string
		op      sqlerr.Op
		want    sqlerr.Kind
		wantMsg string
	}{
		{"not null", 1299, "constraint failed: NOT NULL constraint failed: book.title (1299)", sqlerr.Write, sqlerr.NotNull, "required field missing: title"},
		{"not null, no table prefix", 1299, "NOT NULL constraint failed: title", sqlerr.Write, sqlerr.NotNull, "required field missing: title"},
		{"check", 275, "constraint failed: CHECK constraint failed: price > 0 (275)", sqlerr.Write, sqlerr.CheckViolation, "field value violates a check constraint"},
		{"foreign key on write", 787, "constraint failed: FOREIGN KEY constraint failed (787)", sqlerr.Write, sqlerr.InvalidReference, "invalid reference"},
		{"foreign key on delete", 787, "constraint failed: FOREIGN KEY constraint failed (787)", sqlerr.Delete, sqlerr.StillReferenced, "record is still referenced"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cause := errors.New(tc.message)
			got := sqlerr.SQLite(cause, tc.op, tc.code, tc.message)
			assertClassified(t, got, cause, tc.want, tc.wantMsg)
		})
	}
}

// TestSQLite_UnmappedStaysInternal: PRIMARY KEY / UNIQUE (mapped to
// ErrAlreadyExists by the adapter), SQLITE_BUSY and a bare error code are
// returned unchanged.
func TestSQLite_UnmappedStaysInternal(t *testing.T) {
	for _, code := range []int{1555, 2067, 5, 19, 0} {
		cause := errors.New("constraint failed")
		assertUnchanged(t, fmt.Sprintf("code %d", code), sqlerr.SQLite(cause, sqlerr.Write, code, cause.Error()), cause)
	}
	if sqlerr.SQLite(nil, sqlerr.Write, 1299, "") != nil {
		t.Error("SQLite(nil, …) must return nil")
	}
}

// TestClassified_RoutesThroughEveryTransport is the end-to-end contract
// this classification exists for: a classified error answers 400 (409 for a still-
// referenced delete) on REST and InvalidArgument / AlreadyExists on gRPC,
// with the client-safe message as the body — also after the service layer
// wraps it — where the unclassified driver error answered 500 / Internal
// with the flattened "internal server error".
func TestClassified_RoutesThroughEveryTransport(t *testing.T) {
	raw := &mysqlError{Number: 1264, Message: "Out of range value for column 'price' at row 1"}
	if got := httperr.Status(raw); got != http.StatusInternalServerError {
		t.Fatalf("precondition: the unclassified driver error answers %d, want 500", got)
	}

	outOfRange := sqlerr.MySQL(raw, raw.Number, raw.Message)
	conflict := sqlerr.MySQL(&mysqlError{Number: 1451}, 1451, "")
	for _, tc := range []struct {
		name     string
		err      error
		wantHTTP int
		wantGRPC codes.Code
		wantMsg  string
	}{
		{"bare", outOfRange, http.StatusBadRequest, codes.InvalidArgument, "field value out of range: price"},
		{"service-wrapped", fmt.Errorf("create book: %w", outOfRange), http.StatusBadRequest, codes.InvalidArgument, "field value out of range: price"},
		{"still referenced", conflict, http.StatusConflict, codes.AlreadyExists, "record is still referenced"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := httperr.Status(tc.err); got != tc.wantHTTP {
				t.Errorf("httperr.Status = %d, want %d", got, tc.wantHTTP)
			}
			if got := httperr.Message(tc.err); got != tc.wantMsg {
				t.Errorf("httperr.Message = %q, want %q", got, tc.wantMsg)
			}
			if got := grpcerr.Code(tc.err); got != tc.wantGRPC {
				t.Errorf("grpcerr.Code = %v, want %v", got, tc.wantGRPC)
			}
		})
	}
}

// TestColumnExtraction_DegradesToNoColumn: when a driver message does not
// carry the column in the expected shape — a translated Postgres Detail
// (lc_messages), an older MySQL wording, a truncated message — the error is
// still classified, just without a column; nothing of the message leaks.
func TestColumnExtraction_DegradesToNoColumn(t *testing.T) {
	cases := []struct {
		name string
		got  error
		want string
	}{
		{"pg detail with no key shape", sqlerr.Postgres(errors.New("x"), sqlerr.Write, "23503", "", "Schlüssel ist nicht vorhanden"), "invalid reference"},
		{"pg detail with an unopened key", sqlerr.Postgres(errors.New("x"), sqlerr.Write, "23503", "", "customer_id)=(c-9) missing"), "invalid reference"},
		{"mysql 1264 without a column", sqlerr.MySQL(errors.New("x"), 1264, "Out of range value"), "field value out of range"},
		{"mysql 1048 with an unterminated quote", sqlerr.MySQL(errors.New("x"), 1048, "Column 'title cannot be null"), "required field missing"},
		{"mysql 1048 with an empty name", sqlerr.MySQL(errors.New("x"), 1048, "Column '' cannot be null"), "required field missing"},
		{"mysql 1452 without the FOREIGN KEY clause", sqlerr.MySQL(errors.New("x"), 1452, "Cannot add or update a child row"), "invalid reference"},
		{"sqlite not null without the marker", sqlerr.SQLite(errors.New("x"), sqlerr.Write, 1299, "constraint failed (1299)"), "required field missing"},
	}
	for _, tc := range cases {
		if tc.got.Error() != tc.want {
			t.Errorf("%s: message = %q, want %q", tc.name, tc.got.Error(), tc.want)
		}
	}
}

// TestKind_StringAndCategory covers the zero Kind's fallback text (an
// *Error is only ever built with a real Kind, but the method is exported).
func TestKind_StringAndCategory(t *testing.T) {
	var zero sqlerr.Kind
	if zero.String() != "invalid data" {
		t.Errorf("zero Kind String() = %q", zero.String())
	}
	if zero.Category() != errcat.BadRequest {
		t.Errorf("zero Kind Category() = %v", zero.Category())
	}
	if sqlerr.StillReferenced.Category() != errcat.Conflict {
		t.Errorf("StillReferenced.Category() = %v, want Conflict", sqlerr.StillReferenced.Category())
	}
}
