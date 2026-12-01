package intersvcauth

// Regression tests for issue #5935: http.RoundTripper must close the
// request body on every path. A signing failure returned without closing
// it, and base was never reached to do it instead.

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// closeCounter5935 is a request body that counts its Close calls.
type closeCounter5935 struct {
	io.Reader
	closes atomic.Int32
}

func (c *closeCounter5935) Close() error {
	c.closes.Add(1)
	return nil
}

func TestTransport_RequestBodyClosedExactlyOnce_5935(t *testing.T) {
	signErr := errors.New("sign failed")
	cases := []struct {
		name      string
		signErr   error
		wantCalls int32
	}{
		{name: "signing failure closes", signErr: signErr, wantCalls: 0},
		{name: "delegated body is left to base", wantCalls: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			// A conforming base: it closes the body it is handed.
			base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				_ = r.Body.Close()
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header)}, nil
			})
			rt := Transport(&stubSigner{token: "minted-token", err: tc.signErr}, "orders",
				func(*http.Request) string { return "billing" }, base)

			body := &closeCounter5935{Reader: strings.NewReader("payload")}
			req, err := http.NewRequest(http.MethodPost, "http://billing.local/", body)
			if err != nil {
				t.Fatalf("NewRequest: %v", err)
			}
			// Through http.Client.Do: the client does not close the body
			// itself after a RoundTrip error.
			resp, err := (&http.Client{Transport: rt}).Do(req)
			if err == nil {
				_ = resp.Body.Close()
			}
			if !errors.Is(err, tc.signErr) {
				t.Fatalf("err = %v, want %v", err, tc.signErr)
			}
			if got := calls.Load(); got != tc.wantCalls {
				t.Errorf("base calls = %d, want %d", got, tc.wantCalls)
			}
			if got := body.closes.Load(); got != 1 {
				t.Errorf("request body closes = %d, want 1", got)
			}
		})
	}
}
