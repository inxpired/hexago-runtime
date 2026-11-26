package healthz

// Regression tests for issue #5423: probeOne called Probe inline, so a Probe
// that ignored ctx hung /readyz forever and the failing check was never named.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestReadyz_CtxIgnoringProbeAnswersAtDeadline(t *testing.T) {
	release := make(chan struct{})
	defer close(release)

	r := NewRegistry(WithProbeTimeout(50 * time.Millisecond))
	r.Register(CheckFunc("stuck", func(context.Context) error {
		<-release // ignores ctx entirely
		return nil
	}))
	r.Register(CheckFunc("fine", func(context.Context) error { return nil }))

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- serve(t, r) }()

	select {
	case rr := <-done:
		if rr.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rr.Code)
		}
		body := rr.Body.String()
		if !strings.Contains(body, `"name":"stuck"`) {
			t.Errorf("failing check name missing from body: %s", body)
		}
		if strings.Contains(body, `"name":"fine"`) {
			t.Errorf("healthy check listed as failed: %s", body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("/readyz hung on a ctx-ignoring Probe; handler must answer at the probe deadline")
	}
}

func TestProbeOne_DeadlineReturnsContextError(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	c := CheckFunc("stuck", func(context.Context) error { <-release; return nil })
	err := probeOne(context.Background(), c, 20*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}

func TestProbeOne_ParentCancelReturnsCanceled(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	ctx, cancel := context.WithCancel(context.Background())
	c := CheckFunc("stuck", func(context.Context) error { <-release; return nil })
	go func() { time.Sleep(10 * time.Millisecond); cancel() }()
	if err := probeOne(ctx, c, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestProbeOne_PassesThroughProbeResult(t *testing.T) {
	want := errors.New("db down")
	if err := probeOne(context.Background(), CheckFunc("x", func(context.Context) error { return want }), time.Second); !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
	if err := probeOne(context.Background(), CheckFunc("x", func(context.Context) error { return nil }), time.Second); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
}

func TestProbeOne_PanicIsReraisedInCaller(t *testing.T) {
	defer func() {
		if got := recover(); got != "boom" {
			t.Fatalf("recovered %v, want \"boom\" re-raised in the caller goroutine", got)
		}
	}()
	_ = probeOne(context.Background(), CheckFunc("p", func(context.Context) error { panic("boom") }), time.Second)
	t.Fatal("probeOne returned instead of panicking")
}
