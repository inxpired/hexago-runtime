// Package sqlerr classifies SQL driver data and constraint errors into
// errcat categories, so a value the database refuses reaches the client as
// the 4xx it is instead of collapsing into the 500 every uncategorised
// error gets (#4972).
//
// A driver error carries no errcat category, so errcat.CategoryOf reports
// Internal for it and every transport answers 500 / codes.Internal — even
// when the cause is the client's own data: a number past the column's
// range, a string past its length, a NULL in a NOT NULL column, a CHECK
// the row fails, a reference to a row that does not exist. The generated
// SQL outbound adapters call this package at their write boundary (Save,
// Update, Delete) so the mapping table lives in ONE place instead of
// drifting across three templates.
//
// this module's go.mod imports no SQL driver, so the adapter extracts the
// driver's own fields (a *pgconn.PgError's Code / ColumnName / Detail, a
// *mysql.MySQLError's Number / Message, a modernc.org/sqlite error's
// Code()) and passes them here as plain values:
//
//	var pgErr *pgconn.PgError
//	if errors.As(err, &pgErr) {
//	    return sqlerr.Postgres(err, sqlerr.Write, pgErr.Code, pgErr.ColumnName, pgErr.Detail)
//	}
//	return sqlerr.PgxEncode(err, saveArgColumns)
//
// Every entry point returns err UNCHANGED (the same value) when the code is
// not one it classifies — those stay Internal, as before. A classified error
// is an *Error: its Error() is client-safe (it names the column when the
// driver reports one, and never carries the SQL statement, the driver's
// message, or the offending value), its Category() routes it, and its
// Unwrap() returns the original driver error, so errors.Is / errors.As on
// the driver error keep working for callers.
//
// Unique violations (Postgres 23505, MySQL 1062, SQLite PRIMARY KEY /
// UNIQUE) are deliberately NOT classified here: the adapters already map
// them to outputport.ErrAlreadyExists before calling this package, and that
// mapping is unchanged.
package sqlerr

import (
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/inxpired/hexago-runtime/errcat"
)

// Op names the kind of statement that failed. It disambiguates a
// foreign-key violation on the drivers that report ONE code for both
// directions (Postgres SQLSTATE 23503, SQLite SQLITE_CONSTRAINT_FOREIGNKEY):
// on a Write the row being written references a row that does not exist;
// on a Delete the row being deleted is still referenced.
type Op int

const (
	// Write is an INSERT or UPDATE (the adapter's Save / Update). A
	// foreign-key violation is the caller naming a missing row:
	// InvalidReference, errcat.BadRequest.
	Write Op = iota
	// Delete is a DELETE (the adapter's hard Delete). A foreign-key
	// violation is the row still being referenced: StillReferenced,
	// errcat.Conflict.
	Delete
)

// Kind is the classified shape of a driver data / constraint error.
type Kind int

const (
	// OutOfRange is a numeric value outside the column's range (Postgres
	// 22003, MySQL 1264, a pgx client-side int encode refusal).
	OutOfRange Kind = iota + 1
	// TooLong is a string longer than the column allows (Postgres 22001,
	// MySQL 1406).
	TooLong
	// InvalidValue is a value the column's type cannot parse — a malformed or
	// overflowing date/time, a non-numeric text for a number (Postgres
	// 22007 / 22008 / 22021 / 22P02 / 22P05, MySQL 1292 / 1366).
	InvalidValue
	// NotNull is NULL written to a NOT NULL column (Postgres 23502, MySQL
	// 1048, SQLite SQLITE_CONSTRAINT_NOTNULL).
	NotNull
	// CheckViolation is a row that fails a CHECK constraint (Postgres 23514,
	// MySQL 3819, SQLite SQLITE_CONSTRAINT_CHECK).
	CheckViolation
	// InvalidReference is a written row that references a row that does not
	// exist (Postgres 23503 on a Write, MySQL 1452 / 1216, SQLite
	// SQLITE_CONSTRAINT_FOREIGNKEY on a Write) — the same errcat.BadRequest
	// the generated service's own ref check gives an invalid reference
	// (Err<Entity><Field>InvalidReference).
	InvalidReference
	// StillReferenced is a deleted row still referenced by another row
	// (Postgres 23503 on a Delete, MySQL 1451 / 1217, SQLite
	// SQLITE_CONSTRAINT_FOREIGNKEY on a Delete) — the same errcat.Conflict
	// the generated delete-integrity probe gives Err<Parent>Has<Children>.
	StillReferenced
)

// String returns the client-safe base message for k — the text an *Error
// of this kind reports before any ": <column>" suffix.
func (k Kind) String() string {
	switch k {
	case OutOfRange:
		return "field value out of range"
	case TooLong:
		return "field value too long"
	case InvalidValue:
		return "invalid field value"
	case NotNull:
		return "required field missing"
	case CheckViolation:
		return "field value violates a check constraint"
	case InvalidReference:
		return "invalid reference"
	case StillReferenced:
		return "record is still referenced"
	}
	return "invalid data"
}

// Category returns the errcat category k routes to: errcat.Conflict for
// StillReferenced (a collision with existing rows, HTTP 409), and
// errcat.BadRequest (HTTP 400 / gRPC InvalidArgument) for every other kind
// — the caller sent a value the column cannot hold.
func (k Kind) Category() errcat.Category {
	if k == StillReferenced {
		return errcat.Conflict
	}
	return errcat.BadRequest
}

// Error is a classified driver data / constraint error. It implements
// errcat.Categorizer, so transports route it by Kind.Category(), and
// Unwrap returns the driver error it classified.
type Error struct {
	// Kind is the classified shape.
	Kind Kind
	// Column is the column the driver reported, or "" when it reported
	// none (Postgres names no column for 22003 / 22001, for example).
	// Generated columns are the snake_case spec field names, so this is
	// also the field the client sent.
	Column string

	cause error
}

// Error returns the client-safe message: Kind.String(), plus ": <column>"
// when the driver reported one — e.g. "field value out of range: price".
// It never includes the driver's message, the SQL statement or the value.
func (e *Error) Error() string {
	if e.Column == "" {
		return e.Kind.String()
	}
	return e.Kind.String() + ": " + e.Column
}

// Category reports the errcat category (see Kind.Category).
func (e *Error) Category() errcat.Category { return e.Kind.Category() }

// Unwrap returns the original driver error, so errors.Is / errors.As
// against it (a *pgconn.PgError, a *mysql.MySQLError, …) still match.
func (e *Error) Unwrap() error { return e.cause }

func classified(err error, k Kind, column string) error {
	return &Error{Kind: k, Column: column, cause: err}
}

// Postgres classifies err, a write failure carrying a *pgconn.PgError with
// SQLSTATE code. column is the PgError's ColumnName (often empty); detail
// is its Detail, read only to recover the key column of a foreign-key
// violation ("Key (customer_id)=(…) is not present …") — the value it
// quotes is never surfaced. op disambiguates 23503.
//
// Classified: 22003 → OutOfRange; 22001 → TooLong; 22007, 22008, 22021
// (invalid byte sequence / NUL), 22P02, 22P05 (untranslatable character) →
// InvalidValue; 23502 → NotNull; 23514 → CheckViolation; 23503 →
// InvalidReference on a Write, StillReferenced on a Delete. Anything else
// (23505 included — the adapter maps it to ErrAlreadyExists first) is
// returned unchanged.
func Postgres(err error, op Op, code, column, detail string) error {
	if err == nil {
		return nil
	}
	switch code {
	case "22003":
		return classified(err, OutOfRange, column)
	case "22001":
		return classified(err, TooLong, column)
	case "22007", "22008", "22021", "22P02", "22P05":
		return classified(err, InvalidValue, column)
	case "23502":
		return classified(err, NotNull, column)
	case "23514":
		return classified(err, CheckViolation, column)
	case "23503":
		if op == Delete {
			return classified(err, StillReferenced, "")
		}
		if column == "" {
			column = pgKeyColumn(detail)
		}
		return classified(err, InvalidReference, column)
	}
	return err
}

// pgKeyColumn extracts the key column(s) from a foreign-key violation's
// Detail, "Key (customer_id)=(c-9) is not present in table …". The shape
// "(<cols>)=(" survives Postgres's message translations (lc_messages);
// anything that does not match yields "".
func pgKeyColumn(detail string) string {
	end := strings.Index(detail, ")=(")
	if end < 0 {
		return ""
	}
	start := strings.LastIndex(detail[:end], "(")
	if start < 0 {
		return ""
	}
	return strings.TrimSpace(detail[start+1 : end])
}

// pgxEncodePrefix is how pgx v5's extended-protocol builder wraps every
// argument-encode failure: "failed to encode args[N]: %w".
const pgxEncodePrefix = "failed to encode args["

// pgxRangeRefusal is the WHOLE message of pgtype's numeric range refusal:
// "<n> is greater than maximum value for <type>" / "<n> is less than
// minimum value for <type>", n an integer (%f-formatted for a float bound
// to an int8). It is anchored at both ends and matched against the encode
// chain's innermost error only, never against the chain's text: the chain
// also quotes the client's VALUE (pgtype's "unable to encode %#v …", or a
// plan error echoing its input), and a value can carry the phrase itself.
var pgxRangeRefusal = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)? is (greater than maximum|less than minimum) value for [A-Za-z0-9_]+$`)

// PgxEncode classifies a pgx CLIENT-side encode refusal, which carries no
// SQLSTATE. Under pgx's default statement-cache mode pgx learns each
// parameter's type from the prepared statement and refuses a value the
// column's type cannot hold before anything reaches the server — so an
// int64 bound to an INTEGER column fails here, not as 22003 (#4972).
//
// Only the out-of-range shape is classified (OutOfRange), and only from the
// error chain's STRUCTURE, as pgx builds it: an error in err's Unwrap chain
// is pgx's "failed to encode args[N]: …" wrapper, and the chain's innermost
// error — the one pgtype itself returned — is exactly a range refusal
// (pgxRangeRefusal). Every other encode failure is an unsupported Go type —
// a server-side bug — and is returned unchanged, even when the value the
// chain quotes contains the range phrase. A flattened chain (no Unwrap)
// is returned unchanged too: its innermost refusal cannot be told apart
// from quoted text. argColumns names the statement's bind parameters in
// argument order; when the failing index is in range its column is
// reported.
func PgxEncode(err error, argColumns []string) error {
	if err == nil {
		return nil
	}
	// Walk the single-Unwrap chain: remember the first node that is pgx's
	// args[N] wrapper, and end on the innermost error. (A flattened chain's
	// innermost IS that wrapper, which the anchored pattern cannot match.)
	encodeMsg, innermost := "", err
	for e := err; e != nil; e = errors.Unwrap(e) {
		if msg := e.Error(); encodeMsg == "" && strings.HasPrefix(msg, pgxEncodePrefix) {
			encodeMsg = msg
		}
		innermost = e
	}
	if encodeMsg == "" || !pgxRangeRefusal.MatchString(innermost.Error()) {
		return err
	}
	column := ""
	if index, _, closed := strings.Cut(strings.TrimPrefix(encodeMsg, pgxEncodePrefix), "]"); closed {
		if n, convErr := strconv.Atoi(index); convErr == nil && n >= 0 && n < len(argColumns) {
			column = argColumns[n]
		}
	}
	return classified(err, OutOfRange, column)
}

// MySQL classifies err, a write failure carrying a *mysql.MySQLError with
// error number and message. The message is read only to recover the
// column MySQL names ("… for column 'price' at row 1", "Column 'title'
// cannot be null", "FOREIGN KEY (`customer_id`)") — it is never surfaced.
// MySQL reports the two foreign-key directions under different numbers, so
// no Op is needed.
//
// Classified: 1264 → OutOfRange; 1406 → TooLong; 1292, 1366 →
// InvalidValue; 1048 → NotNull; 3819 → CheckViolation; 1452, 1216 →
// InvalidReference; 1451, 1217 → StillReferenced. Anything else (1062
// included — the adapter maps it to ErrAlreadyExists first) is returned
// unchanged.
func MySQL(err error, number uint16, message string) error {
	if err == nil {
		return nil
	}
	switch number {
	case 1264:
		return classified(err, OutOfRange, mysqlForColumn(message))
	case 1406:
		return classified(err, TooLong, mysqlForColumn(message))
	case 1292, 1366:
		return classified(err, InvalidValue, mysqlForColumn(message))
	case 1048:
		return classified(err, NotNull, quotedAfter(message, "Column '", '\''))
	case 3819:
		return classified(err, CheckViolation, "")
	case 1452, 1216:
		return classified(err, InvalidReference, quotedAfter(message, "FOREIGN KEY (`", '`'))
	case 1451, 1217:
		return classified(err, StillReferenced, "")
	}
	return err
}

// mysqlForColumn extracts the column from MySQL's "… for column '<c>' at
// row N" suffix. The LAST occurrence is used: the offending value is quoted
// earlier in the same message (1292 / 1366 "Incorrect integer value: '<v>'
// for column …") and may itself contain the phrase.
func mysqlForColumn(message string) string {
	const marker = "for column '"
	i := strings.LastIndex(message, marker)
	if i < 0 {
		return ""
	}
	return quotedAfter(message[i:], marker, '\'')
}

// quotedAfter returns the text between the first occurrence of prefix and
// the next closing quote, or "" when either is missing.
func quotedAfter(message, prefix string, quote byte) string {
	_, rest, found := strings.Cut(message, prefix)
	if !found {
		return ""
	}
	j := strings.IndexByte(rest, quote)
	if j <= 0 {
		return ""
	}
	return rest[:j]
}

// SQLite extended result codes for the constraint failures SQLite reports
// (https://sqlite.org/rescode.html). PRIMARY KEY (1555) and UNIQUE (2067)
// are deliberately absent: the adapter maps them to ErrAlreadyExists.
const (
	sqliteConstraintCheck      = 275  // SQLITE_CONSTRAINT_CHECK
	sqliteConstraintForeignKey = 787  // SQLITE_CONSTRAINT_FOREIGNKEY
	sqliteConstraintNotNull    = 1299 // SQLITE_CONSTRAINT_NOTNULL
)

// SQLite classifies err, a write failure whose driver error reported the
// SQLite extended result code (modernc.org/sqlite's *sqlite.Error.Code())
// and message. The message is read only to recover the column of a NOT NULL
// failure ("NOT NULL constraint failed: book.title") — it is never surfaced.
// SQLite stores any integer in 64 bits and does not enforce declared
// lengths, so it raises no range or length errors to classify; op
// disambiguates its single foreign-key code.
//
// Classified: SQLITE_CONSTRAINT_NOTNULL (1299) → NotNull;
// SQLITE_CONSTRAINT_CHECK (275) → CheckViolation;
// SQLITE_CONSTRAINT_FOREIGNKEY (787) → InvalidReference on a Write,
// StillReferenced on a Delete. Anything else is returned unchanged.
func SQLite(err error, op Op, code int, message string) error {
	if err == nil {
		return nil
	}
	switch code {
	case sqliteConstraintNotNull:
		return classified(err, NotNull, sqliteNotNullColumn(message))
	case sqliteConstraintCheck:
		return classified(err, CheckViolation, "")
	case sqliteConstraintForeignKey:
		if op == Delete {
			return classified(err, StillReferenced, "")
		}
		return classified(err, InvalidReference, "")
	}
	return err
}

// sqliteNotNullColumn extracts <column> from "NOT NULL constraint failed:
// <table>.<column>" (modernc appends " (1299)").
func sqliteNotNullColumn(message string) string {
	const marker = "NOT NULL constraint failed: "
	_, ref, found := strings.Cut(message, marker)
	if !found {
		return ""
	}
	if j := strings.IndexAny(ref, " \n"); j >= 0 {
		ref = ref[:j]
	}
	if dot := strings.LastIndexByte(ref, '.'); dot >= 0 {
		ref = ref[dot+1:]
	}
	return ref
}
