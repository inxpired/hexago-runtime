package server

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

// Regression test for issue #5450: after Shutdown returned a deadline error,
// RunHTTP left the hung handler running (no srv.Close()), so it outlived
// SIGTERM and ran underneath the caller's deferred resource teardown.
func TestRunHTTP_ForcesCloseAfterShutdownDeadline_5450(t *testing.T) {
	entered := make(chan struct{})
	observed := make(chan error, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/hang", func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-r.Context().Done():
			observed <- r.Context().Err()
		case <-time.After(10 * time.Second):
			observed <- errors.New("handler outlived RunHTTP: connection was never force-closed")
		}
	})
	srv := New("127.0.0.1:0", mux)
	l := bindListener(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runHTTPOnListenerTimeout(ctx, l, srv, newTestLogger(), "test", 100*time.Millisecond)
	}()

	go func() {
		resp, err := http.Get("http://" + l.Addr().String() + "/hang")
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("handler never entered")
	}

	cancel() // simulate SIGTERM; Shutdown cannot drain the hung handler
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("RunHTTP err = %v, want the shutdown deadline error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunHTTP did not return after the shutdown deadline")
	}

	select {
	case err := <-observed:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("handler outcome = %v, want its request context cancelled by srv.Close()", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("hung handler still running after RunHTTP returned: srv.Close() was not called")
	}
}
