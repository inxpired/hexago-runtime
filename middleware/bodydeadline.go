package middleware

import (
	"io"
	"net/http"
	"sync"
	"time"
)

const (
	// DefaultBodyIdleTimeout is how long [Default]'s [BodyReadDeadline] lets a
	// request body go without delivering a byte before the read fails.
	DefaultBodyIdleTimeout = 30 * time.Second
	// DefaultBodyTotalTimeout is the absolute cap [Default]'s
	// [BodyReadDeadline] puts on reading one request body, however steadily
	// bytes arrive. It is generous so large uploads on slow links finish.
	DefaultBodyTotalTimeout = 10 * time.Minute
)

// BodyReadDeadline returns a middleware that bounds how long a handler may
// spend READING the request body, via [http.ResponseController.SetReadDeadline].
//
// hexago's [github.com/inxpired/hexago-runtime/server.New] leaves ReadTimeout at zero on purpose (a
// non-zero value would kill SSE streams and large uploads), and
// MaxBodyBytes bounds a body's SIZE, not its TIME. Without this middleware a
// client can open many connections, announce a body, and drip-feed or stall
// it so each pins a goroutine and a file descriptor indefinitely (#5307).
//
//   - idle is the longest gap allowed between body bytes: the deadline is
//     re-armed to now+idle before every Read. Zero disables the idle bound.
//   - total is the absolute limit on reading the whole body, measured from
//     when the handler starts. Zero disables the total bound.
//
// When both are zero the middleware is a no-op. A read that exceeds the
// deadline fails with a timeout error, which body-decoding handlers surface
// as a client error, and net/http closes the connection afterwards.
//
// Only requests that carry a body are touched, and the deadline is cleared as
// soon as the body hits EOF (or errors) and again when the handler returns.
// This matters: net/http watches the connection for a client disconnect only
// after the body is consumed, and a read deadline firing during that watch
// would cancel the request context of a long-running handler or SSE stream.
// If the ResponseWriter does not support read deadlines (a wrapper without
// Unwrap, an httptest recorder) the request passes through unchanged.
//
// A server that sets its own ReadTimeout ([github.com/inxpired/hexago-runtime/server.NewWithConfig]
// with ServerConfig.ReadTimeout > 0) already bounds the whole request,
// body included, and the app chose that bound: the request passes through
// unchanged, so the server's deadline is neither loosened nor tightened
// (#5564). Re-arming the read deadline there overwrote the server's bound:
// a drip-fed body was held for up to total instead of ReadTimeout, and a
// pause ReadTimeout allowed was cut at idle. The server is read from the
// request context ([http.ServerContextKey]).
func BodyReadDeadline(idle, total time.Duration) Middleware {
	return func(next http.Handler) http.Handler {
		if idle <= 0 && total <= 0 {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 || serverReadTimeout(r) > 0 {
				next.ServeHTTP(w, r)
				return
			}
			b := &deadlineBody{
				ReadCloser: r.Body,
				rc:         http.NewResponseController(w),
				idle:       idle,
				total:      total,
				start:      time.Now(),
			}
			if err := b.arm(); err != nil {
				// Read deadlines unsupported on this writer: leave the
				// request untouched rather than fail it.
				next.ServeHTTP(w, r)
				return
			}
			r.Body = b
			defer b.disarm()
			next.ServeHTTP(w, r)
		})
	}
}

// serverReadTimeout returns the ReadTimeout of the *http.Server serving r
// (net/http stores it on every request context under
// [http.ServerContextKey]), or 0 when r carries none.
func serverReadTimeout(r *http.Request) time.Duration {
	if srv, ok := r.Context().Value(http.ServerContextKey).(*http.Server); ok && srv != nil {
		return srv.ReadTimeout
	}
	return 0
}

// deadlineBody re-arms the connection read deadline before each body Read and
// clears it once the body is finished.
type deadlineBody struct {
	io.ReadCloser
	rc    *http.ResponseController
	idle  time.Duration
	total time.Duration
	start time.Time

	mu   sync.Mutex
	done bool
}

// deadline computes the next read deadline: now+idle, capped at start+total.
func (b *deadlineBody) deadline() time.Time {
	var d time.Time
	if b.idle > 0 {
		d = time.Now().Add(b.idle)
	}
	if b.total > 0 {
		if limit := b.start.Add(b.total); d.IsZero() || limit.Before(d) {
			d = limit
		}
	}
	return d
}

func (b *deadlineBody) arm() error {
	return b.rc.SetReadDeadline(b.deadline())
}

// disarm clears the read deadline exactly once.
func (b *deadlineBody) disarm() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return
	}
	b.done = true
	_ = b.rc.SetReadDeadline(time.Time{})
}

// Read re-arms the deadline, reads, and clears the deadline on EOF or error.
func (b *deadlineBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	if !b.done {
		_ = b.arm()
	}
	b.mu.Unlock()
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.disarm()
	}
	return n, err
}
