package grpcserver

import (
	"context"
	"errors"
	"net"
	"os"
	"runtime"
	"testing"
	"time"
)

// dialAccept connects to l and returns both ends of the connection.
func dialAccept(t *testing.T, l net.Listener) (client, server net.Conn) {
	t.Helper()
	var d net.Dialer
	ctx, cancel := context.WithTimeout(context.Background(), forcedStopWait)
	defer cancel()
	client, err := d.DialContext(ctx, "tcp", l.Addr().String())
	if err != nil {
		t.Fatalf("DialContext: %v", err)
	}
	server, err = l.Accept()
	if err != nil {
		t.Fatalf("Accept: %v", err)
	}
	return client, server
}

// The tracker hands gRPC the bare TCP connection, forgets finished ones and
// closes the live ones.
func TestConnTracker_5932(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	served, closeConns := trackConns(lis)
	t.Cleanup(func() { _ = served.Close() })
	tracker, ok := served.(*connTracker)
	if !ok {
		t.Fatalf("trackConns served %T, want *connTracker", served)
	}

	liveClient, live := dialAccept(t, served)
	t.Cleanup(func() { _ = liveClient.Close() })
	if _, bare := live.(*net.TCPConn); !bare {
		t.Errorf("Accept returned %T, want *net.TCPConn (gRPC sets TCP_USER_TIMEOUT on nothing else)", live)
	}
	for range 3 * minPrune {
		client, server := dialAccept(t, served)
		_ = client.Close()
		_ = server.Close()
		runtime.GC()
	}
	tracker.mu.Lock()
	remembered := len(tracker.conns)
	tracker.mu.Unlock()
	if remembered > minPrune+1 {
		t.Errorf("tracker remembers %d connections after %d finished ones, want at most %d", remembered, 3*minPrune, minPrune+1)
	}

	closeConns()
	if err := liveClient.SetReadDeadline(time.Now().Add(forcedStopWait)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	if _, err := liveClient.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("client read after closeConns = %v, want the connection closed", err)
	}
	runtime.KeepAlive(live)
}

// A listener that is not a TCP listener is served as it is.
func TestTrackConns_OtherListener_5932(t *testing.T) {
	lis := &addrListener{addr: &net.TCPAddr{}}
	served, closeConns := trackConns(lis)
	if served != net.Listener(lis) {
		t.Errorf("trackConns served %T, want the listener itself", served)
	}
	closeConns()
}
