package node

import (
	"bufio"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"p2pfs/internal/events"
)

// Two SSE clients are two independent subscribers; both must see the event
// caused by a REST state change, and the diagnostics must count it.
func TestEventStreamToTwoClients(t *testing.T) {
	n, stop := startNode(t, "node-a")
	defer stop()
	base := "http://" + n.HTTPAddr()

	open := func() *bufio.Scanner {
		resp, err := http.Get(base + "/v1/events")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
			t.Fatalf("content-type %q", ct)
		}
		return bufio.NewScanner(resp.Body)
	}
	c1, c2 := open(), open()
	time.Sleep(50 * time.Millisecond) // let both subscriptions register

	resp, err := http.Post(base+"/v1/peers", "application/json",
		strings.NewReader(`{"id":"node-b","addrs":{"grpc":"127.0.0.1:1"}}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	for i, sc := range []*bufio.Scanner{c1, c2} {
		var e events.Event
		deadline := time.Now().Add(2 * time.Second)
		for sc.Scan() && time.Now().Before(deadline) {
			if line := sc.Text(); strings.HasPrefix(line, "data: ") {
				json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &e)
				break
			}
		}
		if e.Type != events.PeerJoined || e.Subject != "node-b" {
			t.Fatalf("client %d got %+v", i+1, e)
		}
	}

	var d Diagnostics
	r, _ := http.Get(base + "/v1/diagnostics")
	json.NewDecoder(r.Body).Decode(&d)
	r.Body.Close()
	if d.Peers != 1 || d.Events.Published < 1 {
		t.Fatalf("diagnostics %+v", d)
	}
}
