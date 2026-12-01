package grpcserver

// Regression tests for issue #5932: after the grace period Run called Stop and
// then waited, without limit, for the GracefulStop goroutine, so one handler
// that ignored its context kept shutdown blocked.
//
// None of these tests is parallel: they override the package-level
// shutdownTimeout and set the port-file environment variable.

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

// forcedStopWait is how long a test waits for something that must happen. It is
// far above the 30 ms grace period plus the 2 s forced-stop bound, so only a
// Run that is really blocked reaches it.
const forcedStopWait = 10 * time.Second

// stopOptions are the two server configurations a forced stop must handle:
// with grpc.WaitForHandlers, Stop and Serve wait for handlers too.
var stopOptions = []struct {
	name string
	opts []grpc.ServerOption
}{
	{"default options", nil},
	{"WaitForHandlers", []grpc.ServerOption{grpc.WaitForHandlers(true)}},
}

// heldRun is a Run with one health Check held inside a unary interceptor.
type heldRun struct {
	shutdown context.CancelFunc // cancels Run's ctx
	result   <-chan error       // Run's return value
	release  func()             // closes the channel hold receives
	returned <-chan struct{}    // closed when the held handler has returned
	port     int                // the port Run listens on
}

// startHeldRun sets the grace period, serves a health service whose unary
// interceptor first runs hold, calls Check once and waits until that call is
// inside the interceptor.
func startHeldRun(t *testing.T, grace time.Duration, hold func(ctx context.Context, release <-chan struct{}), opts ...grpc.ServerOption) heldRun {
	t.Helper()
	orig := shutdownTimeout
	shutdownTimeout = grace
	t.Cleanup(func() { shutdownTimeout = orig })
	portFile := filepath.Join(t.TempDir(), "grpc.port")
	t.Setenv("HEXAGO_PORT_FILE_GRPC", portFile)

	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	returned := make(chan struct{})
	interceptor := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		defer close(returned)
		close(entered)
		hold(ctx, releaseCh)
		return handler(ctx, req)
	}
	srv := grpc.NewServer(append([]grpc.ServerOption{grpc.UnaryInterceptor(interceptor)}, opts...)...)
	healthpb.RegisterHealthServer(srv, health.NewServer())

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	release := sync.OnceFunc(func() { close(releaseCh) })
	t.Cleanup(release)
	result := make(chan error, 1)
	go func() {
		result <- Run(ctx, srv, "127.0.0.1:0", discardLogger(), "grpc")
	}()

	port := readPortFile(t, portFile, forcedStopWait)
	conn, err := grpc.NewClient("127.0.0.1:"+strconv.Itoa(port), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		callCtx, callCancel := context.WithTimeout(context.Background(), time.Minute)
		defer callCancel()
		// The call fails when the server is stopped by force; the test is
		// about the server side.
		_, _ = healthpb.NewHealthClient(conn).Check(callCtx, &healthpb.HealthCheckRequest{})
	}()
	select {
	case <-entered:
	case <-time.After(forcedStopWait):
		t.Fatal("the Check call never reached the server")
	}
	return heldRun{shutdown: cancel, result: result, release: release, returned: returned, port: port}
}

// wait returns what Run returned.
func (h heldRun) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-h.result:
		return err
	case <-time.After(forcedStopWait):
		t.Fatal("Run is still blocked after the forced stop (#5932)")
		return nil
	}
}

// A handler that ignores its context must not keep Run blocked.
func TestRun_ForcedStop_ReturnsUnderStalledHandler_5932(t *testing.T) {
	for _, tc := range stopOptions {
		t.Run(tc.name, func(t *testing.T) {
			run := startHeldRun(t, 30*time.Millisecond, func(_ context.Context, release <-chan struct{}) {
				<-release
			}, tc.opts...)
			run.shutdown()

			if err := run.wait(t); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("Run returned %v after a forced stop, want an error wrapping context.DeadlineExceeded", err)
			}
			select {
			case <-run.returned:
				t.Error("the handler returned before it was released, so Run was never tested against a stalled one")
			default:
			}

			run.release()
			select {
			case <-run.returned:
			case <-time.After(forcedStopWait):
				t.Fatal("the released handler never returned")
			}
		})
	}
}

// A handler that honours its cancelled context is still joined before Run
// returns (#2001), and the stop is reported as forced.
func TestRun_ForcedStop_JoinsCooperativeHandler_5932(t *testing.T) {
	for _, tc := range stopOptions {
		t.Run(tc.name, func(t *testing.T) {
			run := startHeldRun(t, 30*time.Millisecond, func(ctx context.Context, release <-chan struct{}) {
				select {
				case <-ctx.Done():
					time.Sleep(100 * time.Millisecond) // cleanup after the cancel
				case <-release:
				}
			}, tc.opts...)
			run.shutdown()

			if err := run.wait(t); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("Run returned %v after a forced stop, want an error wrapping context.DeadlineExceeded", err)
			}
			select {
			case <-run.returned:
			default:
				t.Error("Run returned before the cancelled handler did")
			}
		})
	}
}

// An RPC that ends inside the grace period is a graceful stop: Run waits for it
// and returns nil.
func TestRun_GracefulStopWithinGrace_ReturnsNil_5932(t *testing.T) {
	run := startHeldRun(t, time.Minute, func(_ context.Context, release <-chan struct{}) {
		<-release
	})
	run.shutdown()
	select {
	case err := <-run.result:
		t.Fatalf("Run returned %v with an RPC in flight and the grace period running", err)
	case <-time.After(200 * time.Millisecond):
	}
	run.release()
	if err := run.wait(t); err != nil {
		t.Errorf("Run returned %v after a graceful stop, want nil", err)
	}
}
