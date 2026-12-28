package node

import (
	"context"
	"runtime"
	"sync"
	"time"

	"p2pfs/internal/events"
	"p2pfs/internal/gossip"
	"p2pfs/internal/syncer"
)

// eventCounter is a bus subscriber that tallies events by type.
type eventCounter struct {
	mu     sync.Mutex
	byType map[events.Type]uint64
}

func (c *eventCounter) add(e events.Event) {
	c.mu.Lock()
	c.byType[e.Type]++
	c.mu.Unlock()
}

func (c *eventCounter) snapshot() map[events.Type]uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[events.Type]uint64, len(c.byType))
	for k, v := range c.byType {
		out[k] = v
	}
	return out
}

func closeSub(s *events.Subscription) func(context.Context) error {
	return func(context.Context) error { s.Close(); return nil }
}

// logEvent is the audit subscriber: one structured log line per event.
func (n *Node) logEvent(e events.Event) {
	n.log.Info("event", "seq", e.Seq, "type", e.Type, "subject", e.Subject, "attrs", e.Attrs)
}

// Diagnostics is the snapshot served at GET /v1/diagnostics.
type Diagnostics struct {
	NodeID        string                 `json:"nodeId"`
	UptimeSeconds int64                  `json:"uptimeSeconds"`
	Peers         int                    `json:"peers"`
	Files         int                    `json:"files"`
	Goroutines    int                    `json:"goroutines"`
	Events        events.Stats           `json:"events"`
	EventCounts   map[events.Type]uint64 `json:"eventCounts"`
	Gossip        *gossip.Stats          `json:"gossip,omitempty"`
	Sync          *syncer.Stats          `json:"sync,omitempty"`
	FilesDigest   string                 `json:"filesDigest"`
}

// Diagnostics reports peer, file and event counts.
func (n *Node) Diagnostics() any {
	snap := n.reg.Snapshot()
	d := Diagnostics{
		NodeID:        n.cfg.NodeID,
		UptimeSeconds: int64(time.Since(n.started).Seconds()),
		Peers:         len(snap.Peers),
		Files:         len(snap.Files),
		Goroutines:    runtime.NumGoroutine(),
		Events:        n.bus.Stats(),
		EventCounts:   n.counts.snapshot(),
		FilesDigest:   n.filesDigest(),
	}
	if n.gossip != nil {
		st := n.gossip.Stats()
		d.Gossip = &st
	}
	if n.syncer != nil {
		st := n.syncer.Stats()
		d.Sync = &st
	}
	return d
}
