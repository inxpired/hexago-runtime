package resilience

// Regression tests for issue #5935: http.RoundTripper must close the
// request body on every path, errors included. HTTPTransport returned
// early (spent caller ctx, open breaker) without closing it, and base was
// never reached to do it instead.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// closeCountingBase5935 plays a conforming base transport: it consumes and
// closes the request body, then answers 200.
func closeCountingBase5935(calls *atomic.Int32) http.RoundTripper {
	return roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.Body != nil {
			_, _ = io.Copy(io.Discard, r.Body)
			_ = r.Body.Close()
		}
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header)}, nil
	})
}

// post5935 sends one POST through http.Client.Do, so the assertion is about
// what a real caller observes: the client does not close the body itself
// after a RoundTrip error.
func post5935(ctx context.Context, t *testing.T, rt http.RoundTripper, closes *atomic.Int32) error {
	t.Helper()
	body := &countingCloser{r: strings.NewReader("payload"), closes: closes}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://example.test/", body)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}
	resp, err := (&http.Client{Transport: rt}).Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

func TestHTTPTransport_EarlyRejectionClosesRequestBody_5935(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()

	cases := []struct {
		name    string
		ctx     context.Context
		open    bool
		retry   bool
		wantErr error
	}{
		{name: "open breaker", ctx: context.Background(), open: true, wantErr: ErrBreakerOpen},
		{name: "open breaker with retry", ctx: context.Background(), open: true, retry: true, wantErr: ErrBreakerOpen},
		{name: "cancelled ctx", ctx: cancelled, wantErr: context.Canceled},
		{name: "expired deadline", ctx: expired, wantErr: context.DeadlineExceeded},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := newBreaker(t, 1)
			if tc.open {
				tripToOpen(t, b, 1)
			}
			var r *Retry
			if tc.retry {
				r = newRetry(t, 3)
			}
			var calls, closes atomic.Int32
			err := post5935(tc.ctx, t, HTTPTransport(b, r, closeCountingBase5935(&calls)), &closes)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if got := calls.Load(); got != 0 {
				t.Errorf("base calls = %d, want 0", got)
			}
			if got := closes.Load(); got != 1 {
				t.Errorf("request body closes = %d, want 1", got)
			}
		})
	}
}

// cancelsAfterPreCheck5935 reports a live ctx to RoundTrip's pre-check and a
// cancelled one afterwards, which reaches the third early exit: Retry.Do
// returns on ctx.Err() before it calls the attempt.
type cancelsAfterPreCheck5935 struct {
	context.Context
	asked atomic.Int32
}

func (c *cancelsAfterPreCheck5935) Err() error {
	if c.asked.Add(1) == 1 {
		return nil
	}
	return context.Canceled
}

func TestHTTPTransport_RetryCtxExitClosesRequestBody_5935(t *testing.T) {
	var calls, closes atomic.Int32
	body := &countingCloser{r: strings.NewReader("payload"), closes: &closes}
	ctx := &cancelsAfterPreCheck5935{Context: context.Background()}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://example.test/", body)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}
	// RoundTrip directly: http.Client could consult the scripted ctx too.
	resp, err := HTTPTransport(nil, newRetry(t, 3), closeCountingBase5935(&calls)).RoundTrip(req)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("base calls = %d, want 0", got)
	}
	if got := closes.Load(); got != 1 {
		t.Errorf("request body closes = %d, want 1", got)
	}
}

// After delegation base owns the body: the wrapper adds no second close.
func TestHTTPTransport_DelegatedBodyClosedOnceByBase_5935(t *testing.T) {
	var calls, closes atomic.Int32
	rt := HTTPTransport(newBreaker(t, 1), newRetry(t, 3), closeCountingBase5935(&calls))
	if err := post5935(context.Background(), t, rt, &closes); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("base calls = %d, want 1", got)
	}
	if got := closes.Load(); got != 1 {
		t.Errorf("request body closes = %d, want exactly 1 (base's)", got)
	}
}

// failingSigner5935 is an intersvcauth.Signer that always fails.
type failingSigner5935 struct{ err error }

func (s failingSigner5935) Sign(context.Context, string, string) (string, error) {
	return "", s.err
}

// A signing transport composed inside the resilience wrapper: resilience has
// delegated, so intersvcauth must be the one that closes.
func TestHTTPTransport_ComposedSigningFailureClosesRequestBody_5935(t *testing.T) {
	signErr := errors.New("sign failed")
	var calls, closes atomic.Int32
	signing := intersvcauth.Transport(failingSigner5935{signErr}, "orders",
		func(*http.Request) string { return "billing" }, closeCountingBase5935(&calls))

	err := post5935(context.Background(), t, HTTPTransport(newBreaker(t, 5), nil, signing), &closes)
	if !errors.Is(err, signErr) {
		t.Fatalf("err = %v, want the signing error", err)
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("base calls = %d, want 0", got)
	}
	if got := closes.Load(); got != 1 {
		t.Errorf("request body closes = %d, want 1", got)
	}
}
