package node

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"p2pfs/gen/peerv1"
	"p2pfs/internal/config"
	"p2pfs/internal/rpc"
	"p2pfs/internal/security"
	"p2pfs/internal/syncer"
)

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for: %s", timeout, what)
}

type running struct {
	n    *Node
	stop func()
}

func (p securePKI) p2pConfig(t *testing.T, id, dataDir string, seeds ...*Node) config.Config {
	c := p.config(t, id)
	c.DataDir = dataDir
	c.GossipInterval, c.PeerTTL, c.SyncInterval = 100*time.Millisecond, 600*time.Millisecond, 150*time.Millisecond
	for i, s := range seeds {
		c.Peers = append(c.Peers, config.PeerSpec{ID: []string{"n1", "n2", "n3"}[i], GRPC: s.GRPCAddr()})
	}
	return c
}

func (p securePKI) run(t *testing.T, cfg config.Config) running {
	n, err := New(cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- n.Run(ctx) }()
	var once sync.Once
	return running{n, func() { once.Do(func() { cancel(); <-done }) }}
}

func peersOf(n *Node) map[string]bool {
	m := map[string]bool{}
	for _, p := range n.Registry().Peers() {
		m[p.ID] = true
	}
	return m
}

func shaOf(n *Node, name string) string {
	f, err := n.Registry().File(name)
	if err != nil {
		return ""
	}
	return f.SHA256
}

func readAll(t *testing.T, n *Node, name string) []byte {
	rc, _, err := n.OpenFile(name)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	return b
}

// The CW2 acceptance flow end to end, over mutual TLS.
func TestThreeNodeDiscoveryTransferConflictAndRecovery(t *testing.T) {
	pki := newSecurePKI(t)
	d1, d2, d3 := t.TempDir(), t.TempDir(), t.TempDir()

	n1 := pki.run(t, pki.p2pConfig(t, "n1", d1))
	defer n1.stop()
	n2 := pki.run(t, pki.p2pConfig(t, "n2", d2, n1.n)) // seeds: n1 only
	defer n2.stop()
	n3 := pki.run(t, pki.p2pConfig(t, "n3", d3, n1.n)) // seeds: n1 only

	// 1. Discovery: n2 and n3 were never told about each other.
	waitFor(t, "all three nodes to discover each other", 5*time.Second, func() bool {
		return peersOf(n1.n)["n2"] && peersOf(n1.n)["n3"] && peersOf(n2.n)["n3"] && peersOf(n3.n)["n2"]
	})

	// 2. Secure transfer: a file put on n1 appears, verified, on n2 and n3.
	data := []byte("synthetic payload for replication")
	meta, _, err := n1.n.PutFile(context.Background(), "report.txt", bytes.NewReader(data), -1, "")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "report.txt to replicate", 5*time.Second, func() bool {
		return shaOf(n2.n, "report.txt") == meta.SHA256 && shaOf(n3.n, "report.txt") == meta.SHA256
	})
	if h := sha256.Sum256(readAll(t, n3.n, "report.txt")); hex.EncodeToString(h[:]) != meta.SHA256 {
		t.Fatal("bytes on n3 don't match the hash")
	}
	if got := n3.n.Registry(); func() bool { f, _ := got.File("report.txt"); return !f.UpdatedAt.Equal(meta.UpdatedAt) }() {
		t.Fatal("replica must keep the original version time")
	}

	// 3. Conflict: different content under one name on two nodes at once.
	mb, _, _ := n2.n.PutFile(context.Background(), "shared.txt", bytes.NewReader([]byte("version from n2")), -1, "")
	mc, _, _ := n3.n.PutFile(context.Background(), "shared.txt", bytes.NewReader([]byte("version from n3, longer")), -1, "")
	want := mb.SHA256
	if (syncer.Version{UpdatedMs: mc.UpdatedAt.UnixMilli(), SHA256: mc.SHA256}).Greater(syncer.Version{UpdatedMs: mb.UpdatedAt.UnixMilli(), SHA256: mb.SHA256}) {
		want = mc.SHA256
	}
	waitFor(t, "all nodes to converge on the conflict winner", 5*time.Second, func() bool {
		return shaOf(n1.n, "shared.txt") == want && shaOf(n2.n, "shared.txt") == want && shaOf(n3.n, "shared.txt") == want
	})

	// 4. Failure: n3 stops; the others expire it after the TTL.
	n3.stop()
	waitFor(t, "n3 to expire on n1 and n2", 3*time.Second, func() bool {
		return !peersOf(n1.n)["n3"] && !peersOf(n2.n)["n3"]
	})
	// Changes keep flowing between the survivors.
	missed, _, _ := n2.n.PutFile(context.Background(), "while-down.txt", bytes.NewReader([]byte("n3 missed this")), -1, "")
	waitFor(t, "survivors to keep syncing", 3*time.Second, func() bool { return shaOf(n1.n, "while-down.txt") == missed.SHA256 })

	// 5. Recovery: n3 restarts (new ports, same data, new incarnation),
	// re-announces itself to its seed and catches up on what it missed.
	n3b := pki.run(t, pki.p2pConfig(t, "n3", d3, n1.n))
	defer n3b.stop()
	waitFor(t, "n3 to rejoin and catch up", 5*time.Second, func() bool {
		return peersOf(n1.n)["n3"] && peersOf(n2.n)["n3"] && shaOf(n3b.n, "while-down.txt") == missed.SHA256
	})
	if shaOf(n3b.n, "report.txt") != meta.SHA256 {
		t.Fatal("n3 lost data across restart")
	}
	if st := n3b.n.syncer.Stats(); st.Fetched == 0 {
		t.Fatalf("expected fetches after rejoin, got %+v", st)
	}

	// 6. No permanent coordinator: stop the seed. n2 and n3 were only ever
	// told about n1, yet they keep membership and replication going.
	n1.stop()
	after, _, _ := n2.n.PutFile(context.Background(), "after-seed-gone.txt", bytes.NewReader([]byte("still peer to peer")), -1, "")
	waitFor(t, "n2 -> n3 replication without the seed", 5*time.Second, func() bool {
		return shaOf(n3b.n, "after-seed-gone.txt") == after.SHA256
	})
	waitFor(t, "seed to expire while n2 and n3 stay connected", 3*time.Second, func() bool {
		return !peersOf(n2.n)["n1"] && peersOf(n2.n)["n3"] && peersOf(n3b.n)["n2"]
	})
}

func TestGossipCannotSpeakForAnotherNode(t *testing.T) {
	pki := newSecurePKI(t)
	n1 := pki.run(t, pki.p2pConfig(t, "n1", t.TempDir()))
	defer n1.stop()

	n2cert, _ := security.LoadMaterial(pki.ca.Issue(t, pki.dir, "n2"))
	pool := rpc.NewPool(func(sn string) credentials.TransportCredentials { return credentials.NewTLS(n2cert.ClientTLS(sn)) })
	defer pool.Close()
	cl, _ := pool.Client(n1.n.GRPCAddr(), "n1")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	forged := &peerv1.GossipRequest{Self: &peerv1.PeerEntry{NodeId: "n9", GrpcAddr: "127.0.0.1:1", Incarnation: 1}}
	if _, err := cl.Gossip(ctx, forged); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("want PermissionDenied, got %v", err)
	}
	honest := &peerv1.GossipRequest{Self: &peerv1.PeerEntry{NodeId: "n2", GrpcAddr: "127.0.0.1:1", Incarnation: 1}}
	resp, err := cl.Gossip(ctx, honest)
	if err != nil || resp.GetSelf().GetNodeId() != "n1" {
		t.Fatalf("honest gossip: %v %v", resp, err)
	}
	if !peersOf(n1.n)["n2"] || peersOf(n1.n)["n9"] {
		t.Fatalf("membership after gossip: %v", peersOf(n1.n))
	}
}
