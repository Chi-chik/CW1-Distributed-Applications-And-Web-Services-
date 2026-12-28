package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// MaxEventStreams bounds concurrent SSE clients: each holds a goroutine,
// a connection and a buffer, so the number must be finite.
const MaxEventStreams = 16

// streamEvents serves GET /v1/events as Server-Sent Events. Each HTTP client
// is one more bus subscriber with a 32-event buffer. A client that reads too
// slowly loses events (visible as a jump in "seq") but never slows the node.
func (a *api) streamEvents(w http.ResponseWriter, r *http.Request) {
	if a.streams.Add(1) > MaxEventStreams {
		a.streams.Add(-1)
		writeError(w, r, newAPIError(http.StatusServiceUnavailable, "too_many_streams", "event stream limit (%d) reached", MaxEventStreams))
		return
	}
	defer a.streams.Add(-1)

	rc := http.NewResponseController(w)
	sub := a.Events.Subscribe("sse-"+requestIDFrom(r), 32, nil)
	defer sub.Close()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if err := rc.Flush(); err != nil {
		return
	}

	keepAlive := time.NewTicker(15 * time.Second)
	defer keepAlive.Stop()
	for {
		// The server's WriteTimeout would cut a long-lived stream, so each
		// write gets its own deadline instead.
		_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
		select {
		case <-r.Context().Done():
			return // client went away
		case <-a.Stopping:
			return // server shutting down: end the stream so Shutdown can finish
		case <-keepAlive.C:
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil {
				return
			}
		case e, ok := <-sub.C:
			if !ok {
				return // bus closed
			}
			b, _ := json.Marshal(e)
			if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", e.Seq, e.Type, b); err != nil {
				return
			}
		}
		if err := rc.Flush(); err != nil {
			return
		}
	}
}

func (a *api) diagnostics(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.Diagnostics())
}
