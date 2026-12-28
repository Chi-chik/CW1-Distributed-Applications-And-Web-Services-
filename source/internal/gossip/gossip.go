// Package gossip maintains cluster membership without a coordinator.
//
// Every Interval, a node increments its own heartbeat and does a push-pull
// exchange with up to Fanout random live peers (plus any seed that isn't
// currently a live member). Each side merges the other's view: a record with
// a higher (incarnation, heartbeat) wins. A peer whose heartbeat stops
// advancing everywhere stops being refreshed and expires after TTL.
//
// Information spreads epidemically: with fanout f, a change reaches all n
// nodes in roughly log_f(n) rounds, and no node talks to more than f+seeds
// others per round, however large the cluster is.
package gossip

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"p2pfs/gen/peerv1"
	"p2pfs/internal/config"
	"p2pfs/internal/rpc"
	"p2pfs/internal/state"
)

// Engine runs the gossip protocol for one node.
type Engine struct {
	Reg      *state.Registry
	Pool     *rpc.Pool
	Seeds    []config.PeerSpec // bootstrap contacts; not trusted any more than other peers
	Self     func() *peerv1.PeerEntry
	Interval time.Duration
	TTL      time.Duration
	Fanout   int
	Log      *slog.Logger
	OnExpire func(id, grpcAddr string) // e.g. close pooled connections

	heartbeat atomic.Uint64
	rounds    atomic.Uint64
	failures  atomic.Uint64
}

// Heartbeat is this node's current heartbeat counter.
func (e *Engine) Heartbeat() uint64 { return e.heartbeat.Load() }

// Stats for diagnostics.
type Stats struct {
	Rounds   uint64 `json:"rounds"`
	Failures uint64 `json:"failedExchanges"`
}

// Stats returns counters.
func (e *Engine) Stats() Stats { return Stats{Rounds: e.rounds.Load(), Failures: e.failures.Load()} }

// Run gossips until ctx is cancelled. The first round runs immediately, so
// a (re)started node announces itself to its seeds straight away.
func (e *Engine) Run(ctx context.Context) {
	t := time.NewTicker(e.Interval)
	defer t.Stop()
	for {
		e.Round(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Round performs one gossip round.
func (e *Engine) Round(ctx context.Context) {
	e.heartbeat.Add(1)
	e.rounds.Add(1)
	req := &peerv1.GossipRequest{Self: e.Self(), Known: e.view()}

	var wg sync.WaitGroup
	for _, t := range e.targets() {
		wg.Add(1)
		go func(t target) {
			defer wg.Done()
			c, cancel := context.WithTimeout(ctx, e.Interval)
			defer cancel()
			cl, err := e.Pool.Client(t.addr, t.id)
			if err != nil {
				return
			}
			resp, err := cl.Gossip(c, req)
			if err != nil {
				e.failures.Add(1)
				e.Log.Debug("gossip exchange failed", "peer", t.id, "err", err)
				return
			}
			if resp.GetSelf().GetNodeId() != t.id {
				e.Log.Warn("gossip reply from unexpected node", "want", t.id, "got", resp.GetSelf().GetNodeId())
				return
			}
			e.merge(append([]*peerv1.PeerEntry{resp.GetSelf()}, resp.GetKnown()...))
		}(t)
	}
	wg.Wait()

	addrs := map[string]string{}
	for _, p := range e.Reg.Peers() {
		addrs[p.ID] = p.Addrs.GRPC
	}
	for _, id := range e.Reg.ExpirePeers() {
		e.Log.Info("peer expired", "peer", id)
		if e.OnExpire != nil {
			e.OnExpire(id, addrs[id])
		}
	}
}

// Handle is the server side: merge the caller's view, reply with ours.
func (e *Engine) Handle(_ context.Context, _ string, req *peerv1.GossipRequest) (*peerv1.GossipResponse, error) {
	e.merge(append([]*peerv1.PeerEntry{req.GetSelf()}, req.GetKnown()...))
	return &peerv1.GossipResponse{Self: e.Self(), Known: e.view()}, nil
}

func (e *Engine) merge(entries []*peerv1.PeerEntry) {
	for _, pe := range entries {
		if pe == nil {
			continue
		}
		p := FromEntry(pe)
		joined, _, err := e.Reg.MergePeer(p, e.TTL)
		if err != nil {
			e.Log.Debug("gossip entry rejected", "peer", pe.GetNodeId(), "err", err)
			continue
		}
		if joined {
			e.Log.Info("peer joined via gossip", "peer", p.ID, "grpc", p.Addrs.GRPC)
		}
	}
}

// view is what we tell others: every live peer that has a gossip version.
func (e *Engine) view() []*peerv1.PeerEntry {
	var out []*peerv1.PeerEntry
	for _, p := range e.Reg.Peers() {
		if p.Incarnation > 0 && len(out) < state.MaxPeers {
			out = append(out, ToEntry(p))
		}
	}
	return out
}

type target struct{ id, addr string }

// targets picks up to Fanout random live peers, plus seeds that aren't
// currently members (that's how a restarted or partitioned node rejoins).
func (e *Engine) targets() []target {
	var live []target
	members := map[string]bool{}
	for _, p := range e.Reg.Peers() {
		members[p.ID] = true
		if p.Addrs.GRPC != "" {
			live = append(live, target{p.ID, p.Addrs.GRPC})
		}
	}
	rand.Shuffle(len(live), func(i, j int) { live[i], live[j] = live[j], live[i] })
	if len(live) > e.Fanout {
		live = live[:e.Fanout]
	}
	for _, s := range e.Seeds {
		if !members[s.ID] && s.GRPC != "" {
			live = append(live, target{s.ID, s.GRPC})
		}
	}
	return live
}

// ToEntry converts a registry peer to the wire format.
func ToEntry(p state.Peer) *peerv1.PeerEntry {
	return &peerv1.PeerEntry{
		NodeId: p.ID, GrpcAddr: p.Addrs.GRPC, TcpAddr: p.Addrs.TCP, UdpAddr: p.Addrs.UDP, HttpAddr: p.Addrs.HTTP,
		Incarnation: p.Incarnation, Heartbeat: p.Heartbeat, FilesDigest: p.FilesDigest,
	}
}

// FromEntry converts a wire entry to a registry peer.
func FromEntry(e *peerv1.PeerEntry) state.Peer {
	return state.Peer{
		ID:          e.GetNodeId(),
		Addrs:       state.Addresses{GRPC: e.GetGrpcAddr(), TCP: e.GetTcpAddr(), UDP: e.GetUdpAddr(), HTTP: e.GetHttpAddr()},
		Incarnation: e.GetIncarnation(), Heartbeat: e.GetHeartbeat(), FilesDigest: e.GetFilesDigest(),
	}
}
