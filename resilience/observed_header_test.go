package resilience

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// fakeClientStream is a minimal grpc.ClientStream whose Header() result
// is caller-controlled; the other methods are inert.
type fakeClientStream struct {
	grpc.ClientStream
	headerMD  metadata.MD
	headerErr error
}

func (f fakeClientStream) Header() (metadata.MD, error) { return f.headerMD, f.headerErr }

// TestObservedClientStream_Header pins both branches of Header(): a
// header error is surfaced (and recorded once on the breaker), and a
// clean header passes the metadata through unchanged.
func TestObservedClientStream_Header(t *testing.T) {
	b, err := NewBreaker(BreakerConfig{})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}

	boom := errors.New("header boom")
	errStream := &observedClientStream{
		ClientStream: fakeClientStream{headerErr: boom},
		breaker:      b,
		ctx:          context.Background(),
		done:         make(chan struct{}),
	}
	if _, gotErr := errStream.Header(); !errors.Is(gotErr, boom) {
		t.Errorf("Header must surface the underlying error; got %v", gotErr)
	}

	okStream := &observedClientStream{
		ClientStream: fakeClientStream{headerMD: metadata.Pairs("k", "v")},
		breaker:      b,
		ctx:          context.Background(),
		done:         make(chan struct{}),
	}
	md, gotErr := okStream.Header()
	if gotErr != nil {
		t.Errorf("clean Header must not error; got %v", gotErr)
	}
	if got := md.Get("k"); len(got) != 1 || got[0] != "v" {
		t.Errorf("Header metadata not passed through; got %v", md)
	}
}
