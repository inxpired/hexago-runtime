package grpcerr_test

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/inxpired/hexago-runtime/errcat"
	"github.com/inxpired/hexago-runtime/grpcerr"
)

// In these shapes grpcerr sends no parse text: an uncategorised failure is
// Internal with a fixed message, and one beside a categorised sentinel in a join
// or a bare two-%w wrap sends the sentinel's own message only (#5866). It is not
// true of every shape: see the test below.
func TestStatus_ParseFailuresDoNotLeak_5866(t *testing.T) {
	_, atoiErr := strconv.Atoi("SECRETVALUE")
	_, timeErr := time.Parse(time.RFC3339, "SECRETVALUE")
	unknownErr := errors.New(`json: unknown field "SECRETVALUE"`)
	sentinel := errcat.New("bad input", errcat.BadRequest)

	cases := []struct {
		name string
		err  error
		code codes.Code
		want string
	}{
		{"atoi", fmt.Errorf("SECRETPREFIX: %w", atoiErr), codes.Internal, "internal server error"},
		{"time", timeErr, codes.Internal, "internal server error"},
		{"unknown field", unknownErr, codes.Internal, "internal server error"},
		{"join with a sentinel", errors.Join(sentinel, atoiErr), codes.InvalidArgument, "bad input"},
		{"two wraps", fmt.Errorf("%w: %w", sentinel, timeErr), codes.InvalidArgument, "bad input"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(tc.err.Error(), "SECRET") {
				t.Fatalf("fixture error %v does not carry the value that must not leak", tc.err)
			}
			st, ok := status.FromError(grpcerr.Status(tc.err))
			if !ok {
				t.Fatalf("not a status error")
			}
			if st.Code() != tc.code || st.Message() != tc.want {
				t.Errorf("status = %s %q, want %s %q", st.Code(), st.Message(), tc.code, tc.want)
			}
		})
	}
}

// A known gap, older than #5866 (which changed httperr only): grpcerr keeps the
// detail of one linear wrap that starts with the sentinel's message
// (errcat.DetailedMessage). An outer wrap that adds no prefix around a two-%w
// wrap has that shape, so the parse text and the value reach the client. This
// pins what Status does today; a fix to grpcerr or errcat flips it.
func TestStatus_PrefixlessOuterWrapSendsParseText_5866(t *testing.T) {
	_, atoiErr := strconv.Atoi("SECRETVALUE")
	sentinel := errcat.New("bad input", errcat.BadRequest)
	err := fmt.Errorf("%w", fmt.Errorf("%w: %w", sentinel, atoiErr))

	st, ok := status.FromError(grpcerr.Status(err))
	if !ok {
		t.Fatalf("not a status error")
	}
	const want = `bad input: strconv.Atoi: parsing "SECRETVALUE": invalid syntax`
	if st.Code() != codes.InvalidArgument || st.Message() != want {
		t.Errorf("status = %s %q, want %s %q", st.Code(), st.Message(), codes.InvalidArgument, want)
	}
}
