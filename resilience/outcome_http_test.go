package resilience

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// HTTP classifier tables, the two-transport parity table and the settle
// source-scan guard for the H6 verdict machinery.

// respOf builds a body-less response for classifier rows; 0 means none.
func respOf(code int) *http.Response {
	if code == 0 {
		return nil
	}
	return &http.Response{StatusCode: code, Body: http.NoBody}
}

func TestClassifyHTTP_Table(t *testing.T) {
	const (
		F = outcomeFailure
		S = outcomeSuccess
		N = outcomeNeutral
	)
	errCause := errors.New("custom cause")
	type row struct {
		name string
		code int // 0 = no response
		err  error
		// want order: alive, far-deadline, canceled, deadline-fired, lagging, custom-cause-fired.
		want [6]outcome
	}
	rows := []row{
		{"200", 200, nil, [6]outcome{S, S, S, S, S, S}},
		{"404", 404, nil, [6]outcome{S, S, S, S, S, S}},
		{"499", 499, nil, [6]outcome{S, S, S, S, S, S}},
		{"500", 500, nil, [6]outcome{F, F, F, F, F, F}},
		{"503", 503, nil, [6]outcome{F, F, F, F, F, F}},
		{"context.Canceled", 0, context.Canceled, [6]outcome{F, F, N, N, F, N}},
		{"context.DeadlineExceeded", 0, context.DeadlineExceeded, [6]outcome{F, F, F, N, N, F}},
		{"wrapped DeadlineExceeded", 0, fmt.Errorf("w: %w", context.DeadlineExceeded), [6]outcome{F, F, F, N, N, F}},
		{"custom cause", 0, errCause, [6]outcome{F, F, F, F, F, N}},
		{"connection refused", 0, errors.New("dial tcp: connection refused"), [6]outcome{F, F, F, F, F, F}},
		{"net/http: request canceled", 0, errors.New("net/http: request canceled"), [6]outcome{F, F, F, F, F, F}},
	}
	states := append(ctxStates(), ctxState{"custom-cause-fired", func(t *testing.T) context.Context {
		c, cancel := context.WithCancelCause(context.Background())
		cancel(errCause)
		return c
	}})
	for _, r := range rows {
		for i, st := range states {
			t.Run(r.name+"/"+st.name, func(t *testing.T) {
				if got := classifyHTTP(st.mk(t), respOf(r.code), r.err); got != r.want[i] { //nolint:bodyclose // synthetic response, http.NoBody
					t.Errorf("classifyHTTP(%s, %v) = %v, want %v", st.name, r.err, got, r.want[i])
				}
			})
		}
	}
}

// T26: the two transports agree on the shared scenarios.
func TestClassify_TransportParity(t *testing.T) {
	canceled := func(*testing.T) context.Context {
		c, cancel := context.WithCancel(context.Background())
		cancel()
		return c
	}
	expired := func(t *testing.T) context.Context {
		c, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		t.Cleanup(cancel)
		return c
	}
	lagging := func(*testing.T) context.Context {
		return laggingDeadlineCtx{Context: context.Background(), deadline: time.Now().Add(-time.Second)}
	}
	alive := func(*testing.T) context.Context { return context.Background() }
	cases := []struct {
		name     string
		ctx      func(*testing.T) context.Context
		grpcErr  error
		httpResp *http.Response
		httpErr  error
		want     outcome
	}{
		{"ok", alive, nil, &http.Response{StatusCode: 200}, nil, outcomeSuccess},
		{"caller-class answer", alive, status.Error(codes.InvalidArgument, "x"), &http.Response{StatusCode: 404}, nil, outcomeSuccess},
		{"sick peer", alive, status.Error(codes.Unavailable, "x"), &http.Response{StatusCode: 503}, nil, outcomeFailure},
		{"caller cancel", canceled, status.Error(codes.Canceled, "x"), nil, context.Canceled, outcomeNeutral},
		{"caller deadline", expired, status.Error(codes.DeadlineExceeded, "x"), nil, context.DeadlineExceeded, outcomeNeutral},
		{"timer lag", lagging, status.Error(codes.DeadlineExceeded, "x"), nil, context.DeadlineExceeded, outcomeNeutral},
		{"peer deadline, caller alive", alive, status.Error(codes.DeadlineExceeded, "x"), nil, context.DeadlineExceeded, outcomeFailure},
		{"peer canceled, caller alive", alive, status.Error(codes.Canceled, "x"), nil, context.Canceled, outcomeFailure},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := classifyGRPC(c.ctx(t), c.grpcErr)
			h := classifyHTTP(c.ctx(t), c.httpResp, c.httpErr)
			if g != c.want || h != c.want {
				t.Fatalf("grpc=%v http=%v, want both %v", g, h, c.want)
			}
		})
	}
}

// T7: timer lag at return, on both classifiers.
func TestClassify_TimerLagAtReturnIsNeutral(t *testing.T) {
	ctx := laggingDeadlineCtx{Context: context.Background(), deadline: time.Now().Add(-time.Second)}
	if got := classifyHTTP(ctx, nil, context.DeadlineExceeded); got != outcomeNeutral {
		t.Errorf("http lag = %v, want neutral", got)
	}
	if got := classifyGRPC(ctx, status.Error(codes.DeadlineExceeded, "x")); got != outcomeNeutral {
		t.Errorf("grpc lag = %v, want neutral", got)
	}
}

// T11 H: the verdict is taken when RoundTrip returns, before a later cancel.
func TestH6_HTTP_VerdictBeforeCancel(t *testing.T) {
	t.Run("503 then cancel is a failure", func(t *testing.T) {
		b := h6Breaker(t, 2, time.Minute)
		ctx, cancel := context.WithCancel(context.Background())
		rt := HTTPTransport(b, nil, roundTripperFunc(func(*http.Request) (*http.Response, error) {
			cancel()
			return new5xxResp("x"), nil
		}))
		_ = h6Do(rt, h6HTTPReq(t, ctx, http.MethodGet))
		if got := failureCount(b); got != 1 {
			t.Fatalf("failures=%d, want 1", got)
		}
	})
	t.Run("404 then cancel is a success", func(t *testing.T) {
		b := h6Breaker(t, 2, time.Minute)
		tok, _ := b.AllowToken()
		b.RecordToken(tok, false)
		ctx, cancel := context.WithCancel(context.Background())
		rt := HTTPTransport(b, nil, roundTripperFunc(func(*http.Request) (*http.Response, error) {
			cancel()
			return new4xxResp("x"), nil
		}))
		_ = h6Do(rt, h6HTTPReq(t, ctx, http.MethodGet))
		if got := failureCount(b); got != 0 {
			t.Fatalf("failures=%d, want 0 (the peer answered)", got)
		}
		if b.State() != StateClosed {
			t.Fatalf("state=%v, want closed: a FAILURE verdict trips this threshold-2 breaker and clears the count too", b.State())
		}
	})
}

// T3/T1/T2 H: success, caller-class and sick outcomes through the transport.
func TestH6_HTTP_PeerVerdicts(t *testing.T) {
	for _, c := range []struct {
		name     string
		resp     func() (*http.Response, error)
		failures int
	}{
		{"200 is success", func() (*http.Response, error) { return newOKResp("ok"), nil }, 0},
		{"404 is success", func() (*http.Response, error) { return new4xxResp("nf"), nil }, 0},
		{"503 is failure", func() (*http.Response, error) { return new5xxResp("x"), nil }, 2},
		{"connection refused is failure", func() (*http.Response, error) { return nil, errors.New("dial: connection refused") }, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := h6Breaker(t, 5, time.Minute)
			tok, _ := b.AllowToken()
			b.RecordToken(tok, false)
			rt := HTTPTransport(b, nil, roundTripperFunc(func(*http.Request) (*http.Response, error) { return c.resp() }))
			_ = h6Do(rt, h6HTTPReq(t, context.Background(), http.MethodGet))
			want := c.failures
			if got := failureCount(b); got != want {
				t.Fatalf("failures=%d, want %d", got, want)
			}
		})
	}
}

// T17 H: after a sick attempt 1 a POST is not retried; the verdict is
// attempt 1's failure and no sentinel surfaces.
func TestH6_HTTP_MethodGateKeepsFailureAndHidesSentinel(t *testing.T) {
	b := h6Breaker(t, 2, time.Minute)
	var calls atomic.Int32
	rt := HTTPTransport(b, newRetry(t, 3), roundTripperFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return new5xxResp("sick"), nil
	}))
	resp, err := rt.RoundTrip(h6HTTPReq(t, context.Background(), http.MethodPost)) //nolint:bodyclose // closed below
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 503 || calls.Load() != 1 || failureCount(b) != 1 {
		t.Fatalf("status=%d calls=%d failures=%d, want 503/1/1", resp.StatusCode, calls.Load(), failureCount(b))
	}
}

// The only path with neither a response nor a wire error: attempt 2 starts
// with budget left, its GetBody fails (closing attempt 1's 5xx body), and the
// deadline then passes between Retry.Do's check and attempt 3's, so attempt 3
// hits the spent-budget guard. The caller gets its ctx error, never the
// internal sentinel, and attempt 1's failure verdict stands.
func TestH6_HTTP_SpentBudgetAfterGetBodyFailureNeverLeaksSentinel(t *testing.T) {
	b := h6Breaker(t, 1, 20*time.Millisecond)
	h6Trip(t, b)
	r := newRetry(t, 3)
	ctx := newH6WindowCtx()
	var sleeps int
	r.sleep = func(context.Context, time.Duration) error {
		sleeps++
		if sleeps == 2 {
			*ctx.reads = 2
		}
		return nil
	}
	var calls atomic.Int32
	rt := HTTPTransport(b, r, roundTripperFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return new5xxResp("sick"), nil
	}))
	req := h6HTTPReq(t, ctx, http.MethodPut)
	req.Body = io.NopCloser(strings.NewReader("payload"))
	req.GetBody = func() (io.ReadCloser, error) { return nil, errors.New("cannot rewind") }
	resp, err := rt.RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()
		t.Fatalf("got a response (%d); attempt 1's body was closed by the failed GetBody, want nil", resp.StatusCode)
	}
	if errors.Is(err, errCallerBudgetSpent) {
		t.Fatalf("the internal sentinel leaked: %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v, want the caller's DeadlineExceeded", err)
	}
	if *ctx.reads != 0 {
		t.Fatalf("reads left=%d: Retry.Do stopped the retry, the attempt guard never ran", *ctx.reads)
	}
	if calls.Load() != 1 || sleeps != 2 {
		t.Fatalf("base calls=%d sleeps=%d, want 1 and 2 (attempt 2 failed in GetBody, attempt 3 hit the guard)", calls.Load(), sleeps)
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("state=%v, want open (attempt 1's 503 verdict)", got)
	}
}

// A zero-I/O attempt after the budget is gone (guard bypassed: the fold
// alone) never overwrites attempt 1's failure: an attempt-2 that returns a
// caller DeadlineExceeded after the guard passed keeps the 503 verdict.
func TestH6_HTTP_FoldAloneKeepsPeerFailure(t *testing.T) {
	b := h6Breaker(t, 1, 20*time.Millisecond)
	h6Trip(t, b)
	var calls atomic.Int32
	rt := HTTPTransport(b, newRetry(t, 3), roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			return new5xxResp("sick"), nil
		}
		<-r.Context().Done()
		return nil, context.DeadlineExceeded
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	_ = h6Do(rt, h6HTTPReq(t, ctx, http.MethodGet))
	if got := b.State(); got != StateOpen {
		t.Fatalf("state=%v, want open", got)
	}
}

// T27: the settle source-scan guard. Only outcome.go's settle may call
// RecordToken / ReleaseToken in this package (breaker.go defines them), and
// the old classifiers must not return. Guards by mechanism rather than
// prose: a new code path that records directly would bypass the three-way
// verdict.
func TestSettleIsTheOnlyTokenSettler(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	deleted := map[string]bool{"isBreakerSuccess": true, "budgetSpent": true, "recordCallOutcome": true, "isCallerCtxError": true}
	settlers := map[string]bool{"RecordToken": true, "ReleaseToken": true, "Record": true, "Allow": true}
	scanned, inSettle := 0, 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "breaker.go" {
			continue
		}
		scanned++
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fn, isFn := d.(*ast.FuncDecl)
			if isFn && deleted[fn.Name.Name] {
				t.Errorf("%s: %s was deleted by H6 and must not return", f, fn.Name.Name)
			}
			// Any SELECTOR, not only a call: a method value
			// (rec := b.RecordToken) settles too. The token-less legacy
			// Record/Allow skip token correlation and the verdict.
			ast.Inspect(d, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok || !settlers[sel.Sel.Name] {
					return true
				}
				if isFn && fn.Name.Name == "settle" && fn.Recv == nil && f == "outcome.go" {
					inSettle++
					return true
				}
				t.Errorf("%s: %s: %s is used outside outcome.go's settle; route the verdict through settle()", f, fset.Position(sel.Pos()), sel.Sel.Name)
				return true
			})
		}
	}
	// Comment guard: no non-test file may describe RecordToken as the only
	// release path; under H6 that is settle()'s job.
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		flat := strings.Join(strings.Fields(strings.ReplaceAll(string(src), "//", " ")), " ")
		for _, stale := range []string{"released via RecordToken", "ONLY way to clear it is RecordToken"} {
			if strings.Contains(flat, stale) {
				t.Errorf("%s: stale comment %q; the slot is settled once through settle() (RecordToken or ReleaseToken)", f, stale)
			}
		}
	}
	if scanned < 5 {
		t.Fatalf("scanned only %d source files; the glob is broken", scanned)
	}
	// Positive control: settle's own three settlements were seen, so the
	// scan can fail by not finding anything.
	if inSettle != 3 {
		t.Fatalf("saw %d settler selectors inside outcome.go's settle, want exactly 3 (RecordToken x2, ReleaseToken)", inSettle)
	}
}
