package errcat_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/inxpired/hexago-runtime/errcat"
)

// DetailedMessage's result is what clients read. This pins which wrap shapes
// publish the text around a sentinel, as its documentation warns.
func TestDetailedMessage_ClientVisibleShapes(t *testing.T) {
	sentinel := errcat.New("peer unavailable", errcat.Unavailable)
	var cat errcat.Categorizer
	if !errors.As(sentinel, &cat) {
		t.Fatal("errcat.New returned no Categorizer")
	}
	raw := errors.New("dial tcp 10.0.0.7:5432: refused")
	base := sentinel.Error()

	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"suffix after the sentinel is public", fmt.Errorf("%w: %s", sentinel, raw.Error()), base + ": " + raw.Error()},
		{"wrapped join is public", fmt.Errorf("%w", errors.Join(sentinel, raw)), base + "\n" + raw.Error()},
		{"bare join stays private", errors.Join(sentinel, raw), base},
		{"two %w verbs stay private", fmt.Errorf("%w: %w", sentinel, raw), base},
		{"context in front stays private", fmt.Errorf("dialing %s: %w", raw.Error(), sentinel), base},
	} {
		if got := errcat.DetailedMessage(tc.err, cat); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestNew_CarriesCategory(t *testing.T) {
	err := errcat.New("not found", errcat.NotFound)
	if got := errcat.CategoryOf(err); got != errcat.NotFound {
		t.Errorf("CategoryOf direct sentinel = %v, want NotFound", got)
	}
	if err.Error() != "not found" {
		t.Errorf("Error() = %q, want %q", err.Error(), "not found")
	}
}

func TestCategoryOf_WalksWrappedChain(t *testing.T) {
	sentinel := errcat.New("order: not found", errcat.NotFound)
	wrapped := fmt.Errorf("looking up id=42: %w", sentinel)
	if got := errcat.CategoryOf(wrapped); got != errcat.NotFound {
		t.Errorf("wrapped CategoryOf = %v, want NotFound (errors.As must walk %%w chain)", got)
	}

	doubleWrap := fmt.Errorf("create handler: %w", wrapped)
	if got := errcat.CategoryOf(doubleWrap); got != errcat.NotFound {
		t.Errorf("double-wrapped CategoryOf = %v, want NotFound", got)
	}
}

func TestCategoryOf_PreservesErrorsIs(t *testing.T) {
	sentinel := errcat.New("not found", errcat.NotFound)
	wrapped := fmt.Errorf("looking up id=42: %w", sentinel)
	if !errors.Is(wrapped, sentinel) {
		t.Error("errors.Is must still match the original sentinel through the wrap chain")
	}
}

func TestCategoryOf_UnknownErrorIsInternal(t *testing.T) {
	plain := errors.New("plain stdlib error")
	if got := errcat.CategoryOf(plain); got != errcat.Internal {
		t.Errorf("uncategorised error CategoryOf = %v, want Internal", got)
	}
	if got := errcat.CategoryOf(nil); got != errcat.Internal {
		t.Errorf("nil error CategoryOf = %v, want Internal", got)
	}
}

func TestCategory_StringStable(t *testing.T) {
	cases := []struct {
		c    errcat.Category
		want string
	}{
		{errcat.Internal, "internal"},
		{errcat.BadRequest, "bad_request"},
		{errcat.NotFound, "not_found"},
		{errcat.Conflict, "conflict"},
		{errcat.Unauthorized, "unauthorized"},
		{errcat.Forbidden, "forbidden"},
		{errcat.Unavailable, "unavailable"},
		{errcat.Invalid, "invalid"},
	}
	for _, tc := range cases {
		if got := tc.c.String(); got != tc.want {
			t.Errorf("Category(%d).String() = %q, want %q", tc.c, got, tc.want)
		}
	}
}

// TestCustomCategorizer confirms that any type implementing
// Categorizer is matched — the seam isn't restricted to types built
// via errcat.New. Lets users attach categories to wrapper types they
// already own.
func TestCustomCategorizer(t *testing.T) {
	custom := &myWrappedErr{inner: errors.New("boom"), cat: errcat.Conflict}
	if got := errcat.CategoryOf(custom); got != errcat.Conflict {
		t.Errorf("custom Categorizer CategoryOf = %v, want Conflict", got)
	}
}

// TestDetailedMessage_SingleWrapSuffixSurfaces guards the rule that the shared
// helper extracted for httperr's fix must surface a single linear
// wrap's appended detail (e.g. a missing field name) rather than the bare
// sentinel message, and both httperr and grpcerr consume this same helper.
func TestDetailedMessage_SingleWrapSuffixSurfaces(t *testing.T) {
	sentinel := errcat.New("required field missing", errcat.BadRequest)

	wrapped := fmt.Errorf("%w: title", sentinel)
	var cat errcat.Categorizer
	if !errors.As(wrapped, &cat) {
		t.Fatal("errors.As should extract the Categorizer")
	}
	if got := errcat.DetailedMessage(wrapped, cat); got != "required field missing: title" {
		t.Errorf("DetailedMessage(wrapped) = %q, want the full suffixed message", got)
	}

	if got := errcat.DetailedMessage(sentinel, cat); got != "required field missing" {
		t.Errorf("DetailedMessage(bare sentinel) = %q, want the bare sentinel message", got)
	}
}

// TestDetailedMessage_ExcludesJoinAndPrefixWraps guards the safety half of
// errors.Join (multi-error Unwrap() []error) and a wrap
// that PREFIXES the sentinel (not a suffix-preserving extension) must both
// fall back to the bare sentinel message, never leaking a raw joined half.
func TestDetailedMessage_ExcludesJoinAndPrefixWraps(t *testing.T) {
	sentinel := errcat.New("widget lookup: remote service unavailable", errcat.Unavailable)
	var cat errcat.Categorizer
	if !errors.As(sentinel, &cat) {
		t.Fatal("errors.As should extract the Categorizer")
	}

	raw := errors.New("dial tcp 10.0.0.5:9090: connection refused")
	joined := errors.Join(sentinel, raw)
	if got := errcat.DetailedMessage(joined, cat); got != "widget lookup: remote service unavailable" {
		t.Errorf("DetailedMessage(joined) = %q, want the bare sentinel message (no raw leak)", got)
	}

	prefixed := fmt.Errorf("dialing widget-svc: %w", sentinel)
	if got := errcat.DetailedMessage(prefixed, cat); got != "widget lookup: remote service unavailable" {
		t.Errorf("DetailedMessage(prefix-wrapped) = %q, want the bare sentinel message", got)
	}
}

type myWrappedErr struct {
	inner error
	cat   errcat.Category
}

func (e *myWrappedErr) Error() string             { return e.inner.Error() }
func (e *myWrappedErr) Unwrap() error             { return e.inner }
func (e *myWrappedErr) Category() errcat.Category { return e.cat }
