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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// H6 round 2: a caller cancel whose cause wraps DeadlineExceeded, the stream
// creation panic guard, and the fake-clock probe helpers the honest
// "released with no verdict" assertions need (a real 20ms cooldown lets a
// poll re-issue the probe and mask a leak or a FAILURE verdict).

// h6FakeHalfOpen returns a threshold-1 breaker with a 30s cooldown on a
// frozen clock, tripped and advanced so the next admission is the HalfOpen
// probe. Nothing re-issues a probe or reopens on its own.
func h6FakeHalfOpen(t *testing.T) *Breaker {
	t.Helper()
	clock := time.Unix(7000, 0)
	b, err := NewBreaker(BreakerConfig{FailureThreshold: 1, RollingWindow: time.Second, Cooldown: 30 * time.Second, now: func() time.Time { return clock }})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := b.AllowToken()
	if err != nil {
		t.Fatal(err)
	}
	b.RecordToken(tok, false)
	clock = clock.Add(31 * time.Second)
	return b
}

func h6ProbeHeld(b *Breaker) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.probeInFlight
}

// h6WaitProbeReleased waits (without calling AllowToken) for the probe slot to
// be released, then asserts HalfOpen with a free slot.
func h6WaitProbeReleased(t *testing.T, b *Breaker, what string) {
	t.Helper()
	for dl := time.Now().Add(2 * time.Second); time.Now().Before(dl) && h6ProbeHeld(b); time.Sleep(2 * time.Millisecond) {
	}
	if h6ProbeHeld(b) {
		t.Fatalf("%s: the probe slot was never released", what)
	}
	if got := b.State(); got != StateHalfOpen {
		t.Fatalf("%s: state=%v, want half_open (no verdict)", what, got)
	}
}

// Round 2 finding 1: errgroup-style cancel, cause wraps DeadlineExceeded.
func TestH6_HTTP_CallerCancelWithDeadlineKindCauseIsNeutral(t *testing.T) {
	cause := fmt.Errorf("sibling call: %w", context.DeadlineExceeded)
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(cause)
	if got := classifyHTTP(ctx, nil, cause); got != outcomeNeutral {
		t.Errorf("classifyHTTP = %v, want neutral", got)
	}
	// Transport parity: grpc-go reports ctx.Err() as Canceled.
	if got := classifyGRPC(ctx, status.Error(codes.Canceled, "context canceled")); got != outcomeNeutral {
		t.Errorf("classifyGRPC = %v, want neutral", got)
	}
	// A peer timeout under a PLAIN cancel is not the cause: still failure.
	plain, cancelPlain := context.WithCancel(context.Background())
	cancelPlain()
	if got := classifyHTTP(plain, nil, cause); got != outcomeFailure {
		t.Errorf("plain cancel + DE error = %v, want failure", got)
	}
}

// The sibling cancel arrives while the probe is in flight, not on a timer: a
// cancel armed with time.AfterFunc(10ms) could fire before RoundTrip reached the
// breaker on a saturated host (CI load 50 and more), and then the ctx pre-check
// returns without admitting the call, the lazy Open to HalfOpen move never
// happens and the test read "state=open" for a call that never started
// The base transport therefore cancels the request's context
// itself, once the breaker has admitted the probe and the call is on the wire,
// and records that the probe was held at that moment: the positive control that
// the call reached the breaker at all.
func TestH6_HTTP_SiblingTimeoutCauseKeepsProbeFree(t *testing.T) {
	cause := fmt.Errorf("sibling call: %w", context.DeadlineExceeded)
	b := h6FakeHalfOpen(t)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	onWire, heldOnWire := false, false
	base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		onWire, heldOnWire = true, h6ProbeHeld(b)
		cancel(cause) // errgroup-style: a sibling's timeout cancels the group's context
		<-r.Context().Done()
		return nil, context.Cause(r.Context())
	})
	_ = h6Do(HTTPTransport(b, nil, base), h6HTTPReq(t, ctx, http.MethodGet))
	if !onWire || !heldOnWire {
		t.Fatalf("the call reached the wire = %v with the probe held = %v: the cancel did not arrive mid-probe", onWire, heldOnWire)
	}
	h6WaitProbeReleased(t, b, "errgroup-style cancel")
}

// Round 2 finding 2: a panic while creating the stream must settle the token.
func TestH6_Stream_CreationPanicReleasesProbe(t *testing.T) {
	b := h6FakeHalfOpen(t)
	func() {
		defer func() { _ = recover() }()
		_, _ = StreamClientInterceptor(b, nil)(context.Background(), &grpc.StreamDesc{}, nil, "/svc/S",
			func(context.Context, *grpc.StreamDesc, *grpc.ClientConn, string, ...grpc.CallOption) (grpc.ClientStream, error) {
				panic("inner interceptor")
			})
	}()
	if h6ProbeHeld(b) {
		t.Fatal("probe slot leaked by the stream-creation panic")
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("state=%v, want open (a panic is a failure, like the unary path)", got)
	}
}

// Round 2 finding 3 (honest rewrite of the SendMsg io.EOF watcher subtest):
// the verdict is read before any AllowToken call and the cooldown cannot
// re-issue the probe.
func TestH6_Stream_SendEOFHoldsProbeUntilWatcherReleases(t *testing.T) {
	b := h6FakeHalfOpen(t)
	ctx, cancel := context.WithCancel(context.Background())
	cs, err := openFakeStream(ctx, b, &fakeStream{send: func() error { return io.EOF }})
	if err != nil {
		t.Fatal(err)
	}
	if err := cs.SendMsg("x"); !errors.Is(err, io.EOF) {
		t.Fatalf("SendMsg err=%v", err)
	}
	if got := b.State(); got != StateHalfOpen {
		t.Fatalf("SendMsg io.EOF settled the probe: state=%v", got)
	}
	if !h6ProbeHeld(b) {
		t.Fatal("SendMsg io.EOF released the probe early")
	}
	cancel()
	h6WaitProbeReleased(t, b, "watcher release after SendMsg io.EOF")
}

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

// Unit tests for the H6 verdict machinery in outcome.go and its gRPC
// classifier. The transport-level behaviour tests are in
// outcome_h6_test.go / outcome_h6_http_test.go.

// ctxState is one caller-ctx situation the classifier tables run against.
type ctxState struct {
	name string
	mk   func(t *testing.T) context.Context
}

func ctxStates() []ctxState {
	return []ctxState{
		{"alive", func(*testing.T) context.Context { return context.Background() }},
		{"far-deadline", func(t *testing.T) context.Context {
			c, cancel := context.WithTimeout(context.Background(), time.Hour)
			t.Cleanup(cancel)
			return c
		}},
		{"canceled", func(*testing.T) context.Context {
			c, cancel := context.WithCancel(context.Background())
			cancel()
			return c
		}},
		{"deadline-fired", func(t *testing.T) context.Context {
			c, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			t.Cleanup(cancel)
			return c
		}},
		{"deadline-passed-timer-lagging", func(*testing.T) context.Context {
			return laggingDeadlineCtx{Context: context.Background(), deadline: time.Now().Add(-time.Second)}
		}},
	}
}

func TestOutcome_ZeroValueIsFailure(t *testing.T) {
	var o outcome
	if o != outcomeFailure {
		t.Fatalf("zero outcome = %v, want failure (fail-safe)", o)
	}
	for o, want := range map[outcome]string{outcomeFailure: "failure", outcomeSuccess: "success", outcomeNeutral: "neutral"} {
		if o.String() != want {
			t.Errorf("%d.String() = %q, want %q", o, o.String(), want)
		}
	}
}

// TestClassifyGRPC_Table runs every decision-table row against every caller
// ctx state (T25).
func TestClassifyGRPC_Table(t *testing.T) {
	const (
		F = outcomeFailure
		S = outcomeSuccess
		N = outcomeNeutral
	)
	// want order: alive, far-deadline, canceled, deadline-fired, lagging.
	rows := []struct {
		name string
		err  error
		want [5]outcome
	}{
		{"nil", nil, [5]outcome{S, S, S, S, S}},
		{"InvalidArgument", status.Error(codes.InvalidArgument, "x"), [5]outcome{S, S, S, S, S}},
		{"NotFound", status.Error(codes.NotFound, "x"), [5]outcome{S, S, S, S, S}},
		{"PermissionDenied", status.Error(codes.PermissionDenied, "x"), [5]outcome{S, S, S, S, S}},
		{"Unauthenticated", status.Error(codes.Unauthenticated, "x"), [5]outcome{S, S, N, N, N}},
		{"status Canceled", status.Error(codes.Canceled, "x"), [5]outcome{F, F, N, N, F}},
		{"raw context.Canceled", context.Canceled, [5]outcome{F, F, N, N, F}},
		{"wrapped context.Canceled", fmt.Errorf("w: %w", context.Canceled), [5]outcome{F, F, N, N, F}},
		{"status DeadlineExceeded", status.Error(codes.DeadlineExceeded, "x"), [5]outcome{F, F, N, N, N}},
		{"raw context.DeadlineExceeded", context.DeadlineExceeded, [5]outcome{F, F, N, N, N}},
		{"Unavailable", status.Error(codes.Unavailable, "x"), [5]outcome{F, F, F, F, F}},
		{"ResourceExhausted", status.Error(codes.ResourceExhausted, "x"), [5]outcome{F, F, F, F, F}},
		{"Internal", status.Error(codes.Internal, "x"), [5]outcome{F, F, F, F, F}},
		{"Unknown", status.Error(codes.Unknown, "x"), [5]outcome{F, F, F, F, F}},
		{"Aborted", status.Error(codes.Aborted, "x"), [5]outcome{F, F, F, F, F}},
		{"DataLoss", status.Error(codes.DataLoss, "x"), [5]outcome{F, F, F, F, F}},
		{"Unimplemented", status.Error(codes.Unimplemented, "x"), [5]outcome{F, F, F, F, F}},
		{"plain error", errors.New("boom"), [5]outcome{F, F, F, F, F}},
	}
	// "canceled" for a DeadlineExceeded error is the kind mismatch row
	// (T12): an explicit cancel with no passed deadline is not the
	// caller's deadline expiring, so DE stays a failure there; patch it in.
	for i := range rows {
		switch rows[i].name {
		case "status DeadlineExceeded", "raw context.DeadlineExceeded":
			rows[i].want[2] = F
		}
	}
	states := ctxStates()
	for _, r := range rows {
		for i, st := range states {
			t.Run(r.name+"/"+st.name, func(t *testing.T) {
				if got := classifyGRPC(st.mk(t), r.err); got != r.want[i] {
					t.Errorf("classifyGRPC(%s, %v) = %v, want %v", st.name, r.err, got, r.want[i])
				}
			})
		}
	}
}

// T12: an explicit cancel plus a DeadlineExceeded error, deadline not
// passed, is a kind mismatch: failure. The converse, a Canceled error under
// a ctx whose deadline timer has fired, is neutral (any dead ctx is the
// caller hanging up); with only a lagging deadline (Err still nil) a
// Canceled is not attributed to the caller.
func TestClassifyGRPC_KindMismatch(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if got := classifyGRPC(canceled, status.Error(codes.DeadlineExceeded, "x")); got != outcomeFailure {
		t.Errorf("explicit cancel + DE = %v, want failure", got)
	}
	expired, cancel2 := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel2()
	if got := classifyGRPC(expired, status.Error(codes.Canceled, "x")); got != outcomeNeutral {
		t.Errorf("fired deadline + Canceled = %v, want neutral", got)
	}
}

// TestIsCallerError_CanceledIsNotACallerError pins the Q1 ruling.
func TestIsCallerError_CanceledIsNotACallerError(t *testing.T) {
	if isCallerError(codes.Canceled) {
		t.Fatal("codes.Canceled must be judged by the caller's ctx, not be a caller error")
	}
}

func TestVerdictFold_Table(t *testing.T) {
	const (
		F = outcomeFailure
		S = outcomeSuccess
		N = outcomeNeutral
	)
	cases := []struct {
		name string
		in   []outcome
		want outcome
	}{
		{"F", []outcome{F}, F},
		{"F,N", []outcome{F, N}, F},
		{"N,F", []outcome{N, F}, F},
		{"N", []outcome{N}, N},
		{"empty", nil, N},
		{"F,S", []outcome{F, S}, S},
		{"S,F", []outcome{S, F}, F},
		{"S,N", []outcome{S, N}, S},
		{"F,N,N", []outcome{F, N, N}, F},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var f verdictFold
			for _, o := range c.in {
				f.observe(o)
			}
			if got := f.final(); got != c.want {
				t.Errorf("fold(%v) = %v, want %v", c.in, got, c.want)
			}
		})
	}
}

// TestSettle_ThreeWay: success records true, failure records false, neutral
// releases, and the zero outcome is a failure.
func TestSettle_ThreeWay(t *testing.T) {
	t.Run("success resets closed history", func(t *testing.T) {
		b := h6Breaker(t, 5, time.Minute)
		a, _ := b.AllowToken()
		b.RecordToken(a, false)
		tok, _ := b.AllowToken()
		settle(b, tok, outcomeSuccess)
		if got := failureCount(b); got != 0 {
			t.Fatalf("failures=%d, want 0", got)
		}
	})
	t.Run("failure counts", func(t *testing.T) {
		b := h6Breaker(t, 5, time.Minute)
		tok, _ := b.AllowToken()
		settle(b, tok, outcomeFailure)
		if got := failureCount(b); got != 1 {
			t.Fatalf("failures=%d, want 1", got)
		}
	})
	t.Run("zero outcome counts as failure", func(t *testing.T) {
		b := h6Breaker(t, 5, time.Minute)
		tok, _ := b.AllowToken()
		var o outcome
		settle(b, tok, o)
		if got := failureCount(b); got != 1 {
			t.Fatalf("failures=%d, want 1", got)
		}
	})
	t.Run("neutral leaves history alone", func(t *testing.T) {
		b := h6Breaker(t, 5, time.Minute)
		a, _ := b.AllowToken()
		b.RecordToken(a, false)
		tok, _ := b.AllowToken()
		settle(b, tok, outcomeNeutral)
		if got := failureCount(b); got != 1 {
			t.Fatalf("failures=%d, want 1", got)
		}
	})
}

// ---- fake invoker / stream harnesses (no network) ----

// withIdempotencyKey opts a unary call into attempt >= 2 retry.
func withIdempotencyKey(ctx context.Context) context.Context {
	return metadata.AppendToOutgoingContext(ctx, "idempotency-key", "k")
}

// invokeUnary drives UnaryClientInterceptor with a fake invoker.
func invokeUnary(ctx context.Context, b *Breaker, r *Retry, inv grpc.UnaryInvoker) error {
	return UnaryClientInterceptor(b, r)(ctx, "/svc/M", nil, nil, nil, inv)
}

// T11: the verdict is taken when the wire call returns, before a later
// cancel can launder it.
func TestH6_Unary_VerdictBeforeCancel(t *testing.T) {
	t.Run("Unavailable then cancel is a failure", func(t *testing.T) {
		b := h6Breaker(t, 2, time.Minute)
		ctx, cancel := context.WithCancel(context.Background())
		_ = invokeUnary(ctx, b, nil, func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
			cancel()
			return status.Error(codes.Unavailable, "down")
		})
		if got := failureCount(b); got != 1 {
			t.Fatalf("failures=%d, want 1", got)
		}
	})
	t.Run("InvalidArgument then cancel is a success", func(t *testing.T) {
		b := h6Breaker(t, 2, time.Minute)
		tok, _ := b.AllowToken()
		b.RecordToken(tok, false)
		ctx, cancel := context.WithCancel(context.Background())
		_ = invokeUnary(ctx, b, nil, func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
			cancel()
			return status.Error(codes.InvalidArgument, "bad")
		})
		if got := failureCount(b); got != 0 {
			t.Fatalf("failures=%d, want 0 (peer answered)", got)
		}
		if b.State() != StateClosed {
			t.Fatalf("state=%v, want closed: a FAILURE verdict trips this threshold-2 breaker and clears the count too", b.State())
		}
	})
}

// T13 (fold-only variant): the guard cannot see the deadline pass INSIDE
// attempt 2, so the fold alone must keep attempt 1's failure.
func TestH6_Unary_FoldAloneKeepsPeerFailure(t *testing.T) {
	b := h6Breaker(t, 1, 20*time.Millisecond)
	h6Trip(t, b)
	r, err := NewRetry(RetryConfig{Retryable: GRPCRetryable, MaxAttempts: 3, BaseBackoff: time.Millisecond, BackoffCap: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	ctx = withIdempotencyKey(ctx)
	var n int
	callErr := invokeUnary(ctx, b, r, func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		n++
		if n == 1 {
			return status.Error(codes.Unavailable, "down")
		}
		<-ctx.Done() // attempt 2 is cut mid-flight by the caller's deadline
		return status.Error(codes.DeadlineExceeded, "caller deadline")
	})
	if status.Code(callErr) != codes.DeadlineExceeded {
		t.Fatalf("err=%v, want attempt 2's DeadlineExceeded (its real last wire error)", callErr)
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("state=%v, want open (attempt 1's failure must stand)", got)
	}
}

// T17: after a sick attempt 1, the idempotency gate stops the retry; the
// verdict is attempt 1's failure and the sentinel never surfaces.
func TestH6_Unary_IdempotencyGateKeepsFailureAndHidesSentinel(t *testing.T) {
	b := h6Breaker(t, 2, time.Minute)
	r, err := NewRetry(RetryConfig{Retryable: GRPCRetryable, MaxAttempts: 3, BaseBackoff: time.Millisecond, BackoffCap: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	var n int
	callErr := invokeUnary(context.Background(), b, r, func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
		n++
		return status.Error(codes.Unavailable, "down")
	})
	if status.Code(callErr) != codes.Unavailable || errors.Is(callErr, errGRPCMethodNotRetryable) || errors.Is(callErr, errCallerBudgetSpent) {
		t.Fatalf("err=%v, want attempt 1's Unavailable, not a sentinel", callErr)
	}
	if n != 1 || failureCount(b) != 1 {
		t.Fatalf("invocations=%d failures=%d, want 1 and 1", n, failureCount(b))
	}
}

// The spent-budget guard: a deadline that passes between Retry.Do's check and
// the attempt (ctx.Err() still nil) never starts attempt 2, and the sentinel
// never surfaces.
func TestH6_Unary_SpentBudgetGuardStopsRetry(t *testing.T) {
	b := h6Breaker(t, 5, time.Minute)
	r, err := NewRetry(RetryConfig{Retryable: GRPCRetryable, MaxAttempts: 3, BaseBackoff: time.Millisecond, BackoffCap: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	window := newH6WindowCtx()
	r.sleep = func(context.Context, time.Duration) error { *window.reads = 2; return nil }
	ctx := withIdempotencyKey(window)
	var n int
	callErr := invokeUnary(ctx, b, r, func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
		n++
		return status.Error(codes.Unavailable, "down")
	})
	if n != 1 {
		t.Fatalf("invocations=%d, want 1", n)
	}
	if *window.reads != 0 {
		t.Fatalf("reads left=%d: Retry.Do stopped the retry, the attempt guard never ran", *window.reads)
	}
	if status.Code(callErr) != codes.Unavailable {
		t.Fatalf("err=%v, want attempt 1's Unavailable", callErr)
	}
	if got := failureCount(b); got != 1 {
		t.Fatalf("failures=%d, want 1", got)
	}
}

// A call no attempt of which produced a verdict (cut off by the caller)
// releases its token.
func TestH6_Unary_NoVerdictReleasesToken(t *testing.T) {
	b := h6Breaker(t, 1, 20*time.Millisecond)
	h6Trip(t, b)
	ctx, cancel := context.WithCancel(context.Background())
	_ = invokeUnary(ctx, b, nil, func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		cancel()
		return status.Error(codes.Canceled, "context canceled")
	})
	h6WantNeutralProbe(t, b, "unary cancelled probe")
}

// T28: cancels can neither fail the breaker open nor close it.
func TestH6_Adversary_CancelsNeitherTripNorClose(t *testing.T) {
	t.Run("closed: 1000 cancels interleaved with 2 genuine failures", func(t *testing.T) {
		b := h6Breaker(t, 2, time.Minute)
		cancelCall := func() {
			ctx, cancel := context.WithCancel(context.Background())
			_ = invokeUnary(ctx, b, nil, func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
				cancel()
				return context.Canceled
			})
		}
		genuine := func() {
			_ = invokeUnary(context.Background(), b, nil, func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
				return status.Error(codes.Unavailable, "down")
			})
		}
		for range 500 {
			cancelCall()
		}
		genuine()
		if b.State() != StateClosed {
			t.Fatalf("one failure tripped a threshold-2 breaker: %v", b.State())
		}
		for range 500 {
			cancelCall()
		}
		if b.State() != StateClosed || failureCount(b) != 1 {
			t.Fatalf("cancels disturbed the breaker: state=%v failures=%d", b.State(), failureCount(b))
		}
		genuine()
		if b.State() != StateOpen {
			t.Fatalf("second genuine failure must trip: %v", b.State())
		}
	})
	t.Run("half-open: 500 cancel cycles never close it, one admission at a time", func(t *testing.T) {
		b := h6Breaker(t, 1, 20*time.Millisecond)
		h6Trip(t, b)
		for i := range 500 {
			ctx, cancel := context.WithCancel(context.Background())
			_ = invokeUnary(ctx, b, nil, func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
				if _, err := b.AllowToken(); !errors.Is(err, ErrBreakerOpen) {
					t.Errorf("cycle %d: a second admission was granted while the probe was in flight", i)
				}
				cancel()
				return context.Canceled
			})
			if b.State() != StateHalfOpen {
				t.Fatalf("cycle %d: state=%v, want half_open", i, b.State())
			}
		}
		h6WantNeutralProbe(t, b, "after 500 cancel cycles")
	})
}

// ---- streams (T21, T22) ----

// fakeStream is a grpc.ClientStream with scripted SendMsg / RecvMsg results.
type fakeStream struct {
	grpc.ClientStream
	send func() error
	recv func() error
}

func (f *fakeStream) SendMsg(any) error { return f.send() }
func (f *fakeStream) RecvMsg(any) error { return f.recv() }

func openFakeStream(ctx context.Context, b *Breaker, fs *fakeStream) (grpc.ClientStream, error) {
	return StreamClientInterceptor(b, nil)(ctx, &grpc.StreamDesc{}, nil, "/svc/S",
		func(context.Context, *grpc.StreamDesc, *grpc.ClientConn, string, ...grpc.CallOption) (grpc.ClientStream, error) {
			return fs, nil
		})
}

// T21: SendMsg's io.EOF means "read the real status with RecvMsg": it is not
// recorded itself.
func TestH6_Stream_SendEOFDefersToRecvStatus(t *testing.T) {
	t.Run("later InvalidArgument is a success", func(t *testing.T) {
		b := h6Breaker(t, 2, time.Minute)
		tok, _ := b.AllowToken()
		b.RecordToken(tok, false)
		cs, err := openFakeStream(context.Background(), b, &fakeStream{
			send: func() error { return io.EOF },
			recv: func() error { return status.Error(codes.InvalidArgument, "bad") },
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := cs.SendMsg("x"); !errors.Is(err, io.EOF) {
			t.Fatalf("SendMsg err=%v, want io.EOF passed through", err)
		}
		if got := failureCount(b); got != 1 {
			t.Fatalf("SendMsg io.EOF was recorded: failures=%d, want 1 untouched", got)
		}
		_ = cs.RecvMsg(new(string))
		if got := failureCount(b); got != 0 {
			t.Fatalf("failures=%d, want 0 (the peer's InvalidArgument is a success)", got)
		}
		if b.State() != StateClosed {
			t.Fatalf("state=%v, want closed: a FAILURE verdict trips this threshold-2 breaker and clears the count too", b.State())
		}
	})
	t.Run("later Unavailable is a failure", func(t *testing.T) {
		b := h6Breaker(t, 2, time.Minute)
		cs, _ := openFakeStream(context.Background(), b, &fakeStream{
			send: func() error { return io.EOF },
			recv: func() error { return status.Error(codes.Unavailable, "down") },
		})
		_ = cs.SendMsg("x")
		// SendMsg io.EOF is not a verdict: the real status is on RecvMsg. A
		// nonzero count here means io.EOF itself was recorded, so the final
		// ==1 below could pass without RecvMsg's Unavailable being counted.
		if got := failureCount(b); got != 0 {
			t.Fatalf("SendMsg io.EOF was recorded: failures=%d, want 0", got)
		}
		_ = cs.RecvMsg(new(string))
		if got := failureCount(b); got != 1 {
			t.Fatalf("failures=%d, want 1", got)
		}
	})
	t.Run("a real send error is recorded", func(t *testing.T) {
		b := h6Breaker(t, 2, time.Minute)
		cs, _ := openFakeStream(context.Background(), b, &fakeStream{
			send: func() error { return status.Error(codes.Unavailable, "down") },
		})
		_ = cs.SendMsg("x")
		if got := failureCount(b); got != 1 {
			t.Fatalf("failures=%d, want 1", got)
		}
	})
}

// T22: the ctx watcher racing RecvMsg settles exactly once and never leaks
// the probe slot: afterwards the breaker is either Closed (Recv won with the
// peer's answer) or HalfOpen with the slot free (the watcher won).
func TestH6_Stream_WatcherRacingRecvSettlesOnce(t *testing.T) {
	b, clk := newTestBreaker(t, BreakerConfig{FailureThreshold: 1, RollingWindow: time.Minute, Cooldown: time.Second})
	for i := range 1000 {
		tok, err := b.AllowToken()
		if err != nil {
			t.Fatalf("iteration %d: %v", i, err)
		}
		b.RecordToken(tok, false) // Open
		clk.advance(2 * time.Second)

		ctx, cancel := context.WithCancel(context.Background())
		cs, err := openFakeStream(ctx, b, &fakeStream{recv: func() error { return status.Error(codes.InvalidArgument, "ok") }})
		if err != nil {
			t.Fatalf("iteration %d: %v", i, err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); cancel() }()
		go func() { defer wg.Done(); _ = cs.RecvMsg(new(string)) }()
		wg.Wait()
		// The watcher runs in its own goroutine; let it finish.
		for j := 0; j < 200 && b.State() == StateHalfOpen; j++ {
			if p, err := b.AllowToken(); err == nil { // slot free: released
				b.ReleaseToken(p)
				break
			}
			time.Sleep(time.Millisecond)
		}
		switch b.State() {
		case StateClosed:
		case StateHalfOpen:
			p, err := b.AllowToken()
			if err != nil || !p.Probe() {
				t.Fatalf("iteration %d: the probe slot leaked (err=%v)", i, err)
			}
			b.RecordToken(p, true)
		default:
			t.Fatalf("iteration %d: state=%v", i, b.State())
		}
		if b.State() != StateClosed {
			t.Fatalf("iteration %d: state=%v, want closed", i, b.State())
		}
	}
}
