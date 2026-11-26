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
