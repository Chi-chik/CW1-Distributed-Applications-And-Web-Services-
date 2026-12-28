package node

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

// runNode starts n and returns a function that cancels it and returns what
// Run returned, failing the test if Run does not return in time.
func runNode(t *testing.T, n *Node) func() error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- n.Run(ctx) }()
	return func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("node did not stop within 5s")
			return nil
		}
	}
}

// A connection that was accepted but never sent a request (what Go's HTTP
// client leaves behind when it dials a spare keep-alive connection) holds
// http.Server.Shutdown for 5 s. When the shutdown window expires first, the
// node must force-close it and stop cleanly: no request was lost.
func TestShutdownClosesUnusedConnectionWithoutError(t *testing.T) {
	n, err := New(testConfig(t, "node-a"), quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	stop := runNode(t, n)

	c, err := net.Dial("tcp", n.HTTPAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	start := time.Now()
	if err := stop(); err != nil {
		t.Fatalf("Run returned %v; an unused connection is not lost work", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("shutdown took %s, want within the 2s window plus margin", d)
	}
}

// A request still being served when the window expires is cut off, and that
// must be reported rather than hidden.
func TestShutdownReportsRequestCutOff(t *testing.T) {
	n, err := New(testConfig(t, "node-a"), quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	stop := runNode(t, n)

	// Start an upload that declares 1 KiB but sends only part of it, so the
	// handler is still reading the body when shutdown begins.
	c, err := net.Dial("tcp", n.HTTPAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "PUT /v1/files/slow.bin HTTP/1.1\r\nHost: x\r\nContent-Length: 1024\r\n\r\n%s", strings.Repeat("a", 10))
	deadline := time.Now().Add(2 * time.Second)
	for n.httpConns.active() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("upload never became active")
		}
		time.Sleep(10 * time.Millisecond)
	}

	err = stop()
	if err == nil || !strings.Contains(err.Error(), "in flight") {
		t.Fatalf("Run returned %v, want an in-flight forced-close error", err)
	}
}
