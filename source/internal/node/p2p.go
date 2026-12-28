package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net"

	"p2pfs/gen/peerv1"
	"p2pfs/internal/config"
	"p2pfs/internal/events"
	"p2pfs/internal/gossip"
	"p2pfs/internal/syncer"
)

func (n *Node) initP2P(cfg config.Config, log *slog.Logger) {
	if cfg.GossipInterval > 0 {
		n.gossip = &gossip.Engine{
			Reg: n.reg, Pool: n.pool, Seeds: cfg.Peers, Self: n.selfEntry,
			Interval: cfg.GossipInterval, TTL: cfg.PeerTTL, Fanout: 2,
			Log:      log.With("component", "gossip"),
			OnExpire: func(_, addr string) { n.pool.Forget(addr) },
		}
	}
	if cfg.SyncInterval > 0 {
		n.syncer = &syncer.Syncer{
			Reg: n.reg, Store: n.store, Pool: n.pool, Bus: n.bus,
			Log: log.With("component", "sync"), Interval: cfg.SyncInterval, MaxParallel: 2,
		}
	}
}

// p2pComponents are the background loops plus the event subscriber that
// turns "a peer joined" into "sync with it now" instead of waiting a tick.
func (n *Node) p2pComponents() []component {
	var out []component
	if n.gossip != nil {
		ctx, cancel := context.WithCancel(n.bgCtx)
		out = append(out, component{"gossip", func() error { n.gossip.Run(ctx); return nil },
			func(context.Context) error { cancel(); return nil }})
	}
	if n.syncer != nil {
		ctx, cancel := context.WithCancel(n.bgCtx)
		out = append(out, component{"sync", func() error { n.syncer.Run(ctx); return nil },
			func(context.Context) error { cancel(); return nil }})

		joins := n.bus.Subscribe("sync-trigger", 16, func(e events.Event) bool { return e.Type == events.PeerJoined })
		out = append(out, component{"sync-trigger-subscriber",
			func() error { joins.Run(n.bgCtx, func(events.Event) { n.syncer.Kick() }); return nil },
			closeSub(joins)})
	}
	return out
}

// selfEntry is this node's gossip record.
func (n *Node) selfEntry() *peerv1.PeerEntry {
	var hb uint64
	if n.gossip != nil {
		hb = n.gossip.Heartbeat()
	}
	return &peerv1.PeerEntry{
		NodeId:      n.cfg.NodeID,
		GrpcAddr:    n.advertise(n.GRPCAddr()),
		TcpAddr:     n.advertise(n.TCPAddr()),
		UdpAddr:     n.advertise(n.UDPAddr()),
		HttpAddr:    n.advertise(n.HTTPAddr()),
		Incarnation: n.incarnation,
		Heartbeat:   hb,
		FilesDigest: n.filesDigest(),
	}
}

// advertise turns a bound address (maybe 0.0.0.0:9090) into one peers can
// dial: the configured advertise host, else loopback for loopback listeners,
// else our node ID (which is the container hostname under Compose).
func (n *Node) advertise(bound string) string {
	host, port, err := net.SplitHostPort(bound)
	if err != nil {
		return ""
	}
	switch {
	case n.cfg.AdvertiseHost != "":
		host = n.cfg.AdvertiseHost
	case net.ParseIP(host) != nil && net.ParseIP(host).IsLoopback():
	default:
		host = n.cfg.NodeID
	}
	return net.JoinHostPort(host, port)
}

// filesDigest summarises our file versions. Peers compare it with the value
// they last synced against, so an unchanged node costs no ListFiles calls.
func (n *Node) filesDigest() string {
	h := sha256.New()
	for _, f := range n.reg.Files() {
		fmt.Fprintf(h, "%s\x00%s\x00%d\n", f.Name, f.SHA256, f.UpdatedAt.UnixMilli())
	}
	return hex.EncodeToString(h.Sum(nil))
}
