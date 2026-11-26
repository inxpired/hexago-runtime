package idempotency

// grpc_key_validation_test.go — regression tests for issue #2753 (gRPC path).
//
// The HTTP middleware fix (http.go) added isValidKey to reject oversized /
// control-char / invalid-UTF8 keys before store.Mark. The gRPC interceptors
// (UnaryServerInterceptor, StreamServerInterceptor) shared the same attack
// surface — they called store.Mark with ZERO key validation. These tests are
// the negative-control (RED-before-fix / GREEN-after-fix) backstops for the
// gRPC extension of that fix.
//
// Design property under test: an oversized or control-char idempotency-key
// in gRPC metadata MUST be rejected with codes.InvalidArgument BEFORE the
// store is touched. The store.Len() must be 0 after such a rejection.

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// ---------------------------------------------------------------------------
// UnaryServerInterceptor key-validation (issue #2753)
// ---------------------------------------------------------------------------

// TestUnaryServerInterceptor_OversizedKeyRejected is the RED-before-fix /
// GREEN-after-fix regression test for the gRPC unary path of issue #2753.
//
// Before the fix, UnaryServerInterceptor called store.Mark with any non-empty
// key including a 256+ byte key, allowing store-fill DoS. After the fix the
// interceptor must return codes.InvalidArgument before touching the store.
//
// RED before fix: store.Len() == 1 (key was marked); status may be nil or
// codes.OK (handler ran with the oversized key).
// GREEN after fix: store.Len() == 0 (store never touched); status ==
// codes.InvalidArgument.
func TestUnaryServerInterceptor_OversizedKeyRejected(t *testing.T) {
	store := NewMemoryStore()
	interceptor := UnaryServerInterceptor(store, time.Hour)

	handlerCalled := false
	handler := func(_ context.Context, req any) (any, error) {
		handlerCalled = true
		return req, nil
	}
	info := &grpc.UnaryServerInfo{FullMethod: idemFullMethod}

	// maxKeyLen+1 = 256 bytes — one byte over the limit.
	oversizedKey := strings.Repeat("a", maxKeyLen+1)
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(GRPCMetadataKey, oversizedKey))

	_, err := interceptor(ctx, "req", info, handler)

	// Must return InvalidArgument (not nil / OK).
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("oversized key (unary): got code %s, want InvalidArgument (#2753 gRPC bypass)", status.Code(err))
	}
	// Store must NOT have been touched.
	if got := store.Len(); got != 0 {
		t.Errorf("oversized key (unary): store.Len = %d, want 0 (store must not be touched before validation)", got)
	}
	// Handler must NOT have been invoked.
	if handlerCalled {
		t.Error("oversized key (unary): handler was called; must be rejected before handler invocation")
	}
}

// TestUnaryServerInterceptor_ControlCharKeyRejected is the RED-before-fix /
// GREEN-after-fix test for control-character keys on the gRPC unary path.
//
// The NUL-byte case is the most dangerous: the store key is
// caller+"\x00"+rawKey, so a raw key containing "\x00" can be engineered to
// land on another principal's scoped key (cross-principal collision).
//
// RED before fix: handler runs; store.Len() == 1.
// GREEN after fix: codes.InvalidArgument; store.Len() == 0.
func TestUnaryServerInterceptor_ControlCharKeyRejected(t *testing.T) {
	cases := []struct {
		name string
		key  string
	}{
		{"NUL byte (separator collision)", "key\x00evil"},
		{"LF (Redis key confusion)", "key\nother"},
		{"CR (Redis key confusion)", "key\rother"},
		{"TAB (control char)", "key\tother"},
		{"DEL (0x7F)", "key\x7Fother"},
		{"C1 range (0x80)", "key\x80other"},
		{"C1 range (0x9F)", "key\x9Fother"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := NewMemoryStore()
			interceptor := UnaryServerInterceptor(store, time.Hour)

			handlerCalled := false
			handler := func(_ context.Context, req any) (any, error) {
				handlerCalled = true
				return req, nil
			}
			info := &grpc.UnaryServerInfo{FullMethod: idemFullMethod}
			ctx := metadata.NewIncomingContext(context.Background(),
				metadata.Pairs(GRPCMetadataKey, tc.key))

			_, err := interceptor(ctx, "req", info, handler)

			if status.Code(err) != codes.InvalidArgument {
				t.Errorf("control-char key %q (unary): got code %s, want InvalidArgument (#2753 gRPC bypass)", tc.key, status.Code(err))
			}
			if got := store.Len(); got != 0 {
				t.Errorf("control-char key %q (unary): store.Len = %d, want 0", tc.key, got)
			}
			if handlerCalled {
				t.Errorf("control-char key %q (unary): handler was called; must be rejected", tc.key)
			}
		})
	}
}

// TestUnaryServerInterceptor_ExactMaxLenKeyAccepted verifies the boundary
// condition: a key of exactly maxKeyLen (255) bytes must be accepted.
func TestUnaryServerInterceptor_ExactMaxLenKeyAccepted(t *testing.T) {
	store := NewMemoryStore()
	interceptor := UnaryServerInterceptor(store, time.Hour)

	handlerCalled := false
	handler := func(_ context.Context, req any) (any, error) {
		handlerCalled = true
		return req, nil
	}
	info := &grpc.UnaryServerInfo{FullMethod: idemFullMethod}

	exactKey := strings.Repeat("x", maxKeyLen)
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(GRPCMetadataKey, exactKey))

	if _, err := interceptor(ctx, "req", info, handler); err != nil {
		t.Errorf("exact-max-len key (unary): got error %v, want nil (255 bytes is the accepted limit)", err)
	}
	if !handlerCalled {
		t.Error("exact-max-len key (unary): handler was not called; 255-byte key must be accepted")
	}
	if got := store.Len(); got != 1 {
		t.Errorf("exact-max-len key (unary): store.Len = %d, want 1 (key must be stored)", got)
	}
}

// TestUnaryServerInterceptor_InvalidUTF8KeyRejected verifies that a gRPC
// metadata value containing invalid UTF-8 is rejected before the store is
// touched. Redis and DB backends that operate on UTF-8 strings can panic or
// corrupt on raw invalid-UTF8 byte sequences.
func TestUnaryServerInterceptor_InvalidUTF8KeyRejected(t *testing.T) {
	store := NewMemoryStore()
	interceptor := UnaryServerInterceptor(store, time.Hour)

	handlerCalled := false
	handler := func(_ context.Context, req any) (any, error) {
		handlerCalled = true
		return req, nil
	}
	info := &grpc.UnaryServerInfo{FullMethod: idemFullMethod}

	// 0xFF is an invalid UTF-8 start byte.
	invalidUTF8Key := "key-\xff-bad"
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(GRPCMetadataKey, invalidUTF8Key))

	_, err := interceptor(ctx, "req", info, handler)

	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("invalid-UTF8 key (unary): got code %s, want InvalidArgument (#2753 gRPC bypass)", status.Code(err))
	}
	if got := store.Len(); got != 0 {
		t.Errorf("invalid-UTF8 key (unary): store.Len = %d, want 0", got)
	}
	if handlerCalled {
		t.Error("invalid-UTF8 key (unary): handler was called; must be rejected")
	}
}

// ---------------------------------------------------------------------------
// StreamServerInterceptor key-validation (issue #2753)
// ---------------------------------------------------------------------------

// TestStreamServerInterceptor_OversizedKeyRejected is the RED-before-fix /
// GREEN-after-fix regression test for the gRPC stream path of issue #2753.
//
// Before the fix, StreamServerInterceptor called store.Mark with any non-empty
// key including a 256+ byte key. After the fix the interceptor must return
// codes.InvalidArgument before touching the store.
//
// RED before fix: store.Len() == 1; handler was called.
// GREEN after fix: store.Len() == 0; codes.InvalidArgument returned.
func TestStreamServerInterceptor_OversizedKeyRejected(t *testing.T) {
	store := NewMemoryStore()
	interceptor := StreamServerInterceptor(store, time.Hour)

	handlerCalled := false
	handler := func(_ any, _ grpc.ServerStream) error {
		handlerCalled = true
		return nil
	}

	oversizedKey := strings.Repeat("a", maxKeyLen+1)
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(GRPCMetadataKey, oversizedKey))
	ss := &fakeServerStream{ctx: ctx}

	err := interceptor(nil, ss, streamInfo, handler)

	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("oversized key (stream): got code %s, want InvalidArgument (#2753 gRPC stream bypass)", status.Code(err))
	}
	if got := store.Len(); got != 0 {
		t.Errorf("oversized key (stream): store.Len = %d, want 0 (store must not be touched)", got)
	}
	if handlerCalled {
		t.Error("oversized key (stream): handler was called; must be rejected before handler invocation")
	}
}

// TestStreamServerInterceptor_ControlCharKeyRejected is the stream analogue
// of TestUnaryServerInterceptor_ControlCharKeyRejected.
//
// RED before fix: handler runs for each control-char key; store grows.
// GREEN after fix: codes.InvalidArgument; store.Len == 0.
func TestStreamServerInterceptor_ControlCharKeyRejected(t *testing.T) {
	cases := []struct {
		name string
		key  string
	}{
		{"NUL byte", "key\x00evil"},
		{"LF", "key\nother"},
		{"CR", "key\rother"},
		{"TAB", "key\tother"},
		{"DEL", "key\x7Fother"},
		{"C1 0x80", "key\x80other"},
		{"C1 0x9F", "key\x9Fother"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := NewMemoryStore()
			interceptor := StreamServerInterceptor(store, time.Hour)

			handlerCalled := false
			handler := func(_ any, _ grpc.ServerStream) error {
				handlerCalled = true
				return nil
			}
			ctx := metadata.NewIncomingContext(context.Background(),
				metadata.Pairs(GRPCMetadataKey, tc.key))
			ss := &fakeServerStream{ctx: ctx}

			err := interceptor(nil, ss, streamInfo, handler)

			if status.Code(err) != codes.InvalidArgument {
				t.Errorf("control-char key %q (stream): got code %s, want InvalidArgument (#2753 gRPC stream bypass)", tc.key, status.Code(err))
			}
			if got := store.Len(); got != 0 {
				t.Errorf("control-char key %q (stream): store.Len = %d, want 0", tc.key, got)
			}
			if handlerCalled {
				t.Errorf("control-char key %q (stream): handler was called; must be rejected", tc.key)
			}
		})
	}
}

// TestStreamServerInterceptor_ExactMaxLenKeyAccepted verifies the stream
// path boundary: exactly 255 bytes accepted, store is touched normally.
func TestStreamServerInterceptor_ExactMaxLenKeyAccepted(t *testing.T) {
	store := NewMemoryStore()
	interceptor := StreamServerInterceptor(store, time.Hour)

	handlerCalled := false
	handler := func(_ any, _ grpc.ServerStream) error {
		handlerCalled = true
		return nil
	}

	exactKey := strings.Repeat("x", maxKeyLen)
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(GRPCMetadataKey, exactKey))
	ss := &fakeServerStream{ctx: ctx}

	if err := interceptor(nil, ss, streamInfo, handler); err != nil {
		t.Errorf("exact-max-len key (stream): got error %v, want nil", err)
	}
	if !handlerCalled {
		t.Error("exact-max-len key (stream): handler was not called; 255-byte key must be accepted")
	}
	if got := store.Len(); got != 1 {
		t.Errorf("exact-max-len key (stream): store.Len = %d, want 1", got)
	}
}

// TestStreamServerInterceptor_InvalidUTF8KeyRejected verifies the stream
// path rejects invalid-UTF8 keys before the store is touched.
func TestStreamServerInterceptor_InvalidUTF8KeyRejected(t *testing.T) {
	store := NewMemoryStore()
	interceptor := StreamServerInterceptor(store, time.Hour)

	handlerCalled := false
	handler := func(_ any, _ grpc.ServerStream) error {
		handlerCalled = true
		return nil
	}

	invalidUTF8Key := "key-\xff-bad"
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(GRPCMetadataKey, invalidUTF8Key))
	ss := &fakeServerStream{ctx: ctx}

	err := interceptor(nil, ss, streamInfo, handler)

	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("invalid-UTF8 key (stream): got code %s, want InvalidArgument (#2753 gRPC stream bypass)", status.Code(err))
	}
	if got := store.Len(); got != 0 {
		t.Errorf("invalid-UTF8 key (stream): store.Len = %d, want 0", got)
	}
	if handlerCalled {
		t.Error("invalid-UTF8 key (stream): handler was called; must be rejected")
	}
}
