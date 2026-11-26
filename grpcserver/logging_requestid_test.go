package grpcserver

import (
	"context"
	"testing"

	"google.golang.org/grpc"
)

// TestLoggingInterceptor_IncludesRequestIDWhenPresent pins the
// request-id-present branch of LoggingInterceptor's deferred log: when
// the context carries a request id, the access line includes it (the
// existing logging tests use a bare ctx and never hit this arm).
func TestLoggingInterceptor_IncludesRequestIDWhenPresent(t *testing.T) {
	logger, buf := testLogger()
	ic := LoggingInterceptor(logger)
	info := &grpc.UnaryServerInfo{FullMethod: "/svc/M"}
	handler := func(context.Context, any) (any, error) { return "ok", nil }

	ctx := context.WithValue(context.Background(), requestIDKey{}, "rid-123")
	if _, err := ic(ctx, nil, info, handler); err != nil {
		t.Fatalf("handler err: %v", err)
	}
	m := readJSONLine(t, buf)
	if m["request_id"] != "rid-123" {
		t.Errorf("request_id = %v; want rid-123 (line: %v)", m["request_id"], m)
	}
}
