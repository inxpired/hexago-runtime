package resilience

// Direct unit tooth for breakerOpenStatusErr.Error() — it must delegate to
// the embedded gRPC status's Err().Error() so the string is identical to
// what status.Error would have produced directly.

import (
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestBreakerOpenStatusErr_Error(t *testing.T) {
	s := status.New(codes.Unavailable, "circuit breaker open")
	e := breakerOpenStatusErr{s: s}
	want := s.Err().Error()
	if got := e.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}
