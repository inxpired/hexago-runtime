package grpcserver

import (
	"net"
	"slices"
	"sync"
	"weak"
)

// minPrune is the number of remembered connections below which connTracker does
// not look for collected ones.
const minPrune = 64

// connTracker is the listener Run serves on. It remembers the connections it
// accepts so that a forced stop can close them: gRPC's Stop and GracefulStop
// wait for every connection still in its handshake before they close a
// transport, so a client that connects and sends nothing would keep the forced
// stop from cancelling any RPC (#5932).
//
// Accept returns each connection unwrapped, because gRPC applies
// TCP_USER_TIMEOUT only to a bare *net.TCPConn. The references are weak, so a
// finished connection is not kept alive.
type connTracker struct {
	*net.TCPListener

	mu      sync.Mutex
	conns   []weak.Pointer[net.TCPConn]
	pruneAt int
}

// Accept returns the next connection and remembers it.
func (l *connTracker) Accept() (net.Conn, error) {
	conn, err := l.AcceptTCP()
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.conns) >= max(l.pruneAt, minPrune) {
		l.conns = slices.DeleteFunc(l.conns, func(p weak.Pointer[net.TCPConn]) bool { return p.Value() == nil })
		// Doubling keeps the cost per accepted connection constant.
		l.pruneAt = 2 * len(l.conns)
	}
	l.conns = append(l.conns, weak.Make(conn))
	return conn, nil
}

// closeConns closes every connection accepted so far that still exists.
// Closing one that is already closed does nothing.
func (l *connTracker) closeConns() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, p := range l.conns {
		if conn := p.Value(); conn != nil {
			_ = conn.Close()
		}
	}
}

// trackConns returns the listener to serve lis through and the function that
// closes the connections it accepted. net.Listen("tcp", ...) always returns a
// *net.TCPListener; any other listener is served as it is.
func trackConns(lis net.Listener) (net.Listener, func()) {
	tcp, ok := lis.(*net.TCPListener)
	if !ok {
		return lis, func() {}
	}
	tracker := &connTracker{TCPListener: tcp}
	return tracker, tracker.closeConns
}
