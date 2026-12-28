package node

import (
	"net"
	"net/http"
	"sync"
)

// connTracker records the current state of every HTTP connection so that a
// shutdown which runs out of time can tell whether it cut off real work.
//
// http.Server.Shutdown treats a connection in StateNew (accepted, no request
// read yet) as busy until it is five seconds old. Go's HTTP client sometimes
// dials a spare keep-alive connection that it never uses, so a shutdown
// window shorter than five seconds can expire with no request in flight.
// Force-closing such connections loses nothing; force-closing a connection in
// StateActive aborts a request and is reported as an error.
type connTracker struct {
	mu    sync.Mutex
	conns map[net.Conn]http.ConnState
}

func newConnTracker() *connTracker {
	return &connTracker{conns: make(map[net.Conn]http.ConnState)}
}

// hook is installed as http.Server.ConnState.
func (t *connTracker) hook(c net.Conn, s http.ConnState) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch s {
	case http.StateClosed, http.StateHijacked:
		delete(t.conns, c)
	default:
		t.conns[c] = s
	}
}

// active is the number of connections currently serving a request.
func (t *connTracker) active() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for _, s := range t.conns {
		if s == http.StateActive {
			n++
		}
	}
	return n
}
