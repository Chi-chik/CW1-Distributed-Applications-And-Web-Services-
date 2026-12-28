package gossip

import (
	"fmt"
	"testing"

	"p2pfs/internal/config"
	"p2pfs/internal/state"
)

func TestTargetsRespectFanoutAndRetrySeedsOnlyWhileAbsent(t *testing.T) {
	reg := state.NewRegistry("me", nil)
	for i := 0; i < 10; i++ {
		reg.MergePeer(state.Peer{ID: fmt.Sprintf("p%d", i), Addrs: state.Addresses{GRPC: "h:1"}, Incarnation: 1}, 1e9)
	}
	e := &Engine{Reg: reg, Fanout: 2, Seeds: []config.PeerSpec{
		{ID: "p3", GRPC: "h:1"},    // already a member: not contacted as a seed
		{ID: "seed9", GRPC: "s:9"}, // absent: contacted every round until it joins
	}}
	for round := 0; round < 20; round++ {
		ts := e.targets()
		if len(ts) != 3 {
			t.Fatalf("want fanout 2 + 1 absent seed, got %d: %v", len(ts), ts)
		}
		if ts[2].id != "seed9" {
			t.Fatalf("absent seed missing: %v", ts)
		}
	}
}

func TestEntryRoundTrip(t *testing.T) {
	p := state.Peer{ID: "n1", Addrs: state.Addresses{GRPC: "a:1", TCP: "a:2", UDP: "a:3", HTTP: "a:4"},
		Incarnation: 42, Heartbeat: 7, FilesDigest: "abc"}
	got := FromEntry(ToEntry(p))
	if got.ID != p.ID || got.Addrs != p.Addrs || got.Incarnation != 42 || got.Heartbeat != 7 || got.FilesDigest != "abc" {
		t.Fatalf("%+v", got)
	}
}
