package state

import (
	"errors"
	"fmt"
	"p2pfs/internal/events"
	"sync"
	"testing"
	"time"
)

const hashA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func clock(start time.Time) (func() time.Time, func(time.Duration)) {
	var mu sync.Mutex
	t := start
	return func() time.Time { mu.Lock(); defer mu.Unlock(); return t },
		func(d time.Duration) { mu.Lock(); t = t.Add(d); mu.Unlock() }
}

func peer(id string) Peer { return Peer{ID: id, Addrs: Addresses{GRPC: "127.0.0.1:9001"}} }

func TestPeersListedInDeterministicOrder(t *testing.T) {
	r := NewRegistry("self", nil)
	for _, id := range []string{"node3", "node1", "node2"} {
		if _, err := r.AddPeer(peer(id)); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 20; i++ { // map order is randomised; repeat to catch flakiness
		got := r.Peers()
		if got[0].ID != "node1" || got[1].ID != "node2" || got[2].ID != "node3" {
			t.Fatalf("not sorted: %v", got)
		}
	}
}

func TestPeerRejections(t *testing.T) {
	cases := []struct {
		name string
		p    Peer
		want error
	}{
		{"bad id", Peer{ID: "Bad_ID", Addrs: Addresses{GRPC: "h:1"}}, ErrInvalid},
		{"no addrs", Peer{ID: "n2"}, ErrInvalid},
		{"port zero", Peer{ID: "n2", Addrs: Addresses{TCP: "h:0"}}, ErrInvalid},
		{"no host", Peer{ID: "n2", Addrs: Addresses{TCP: ":9000"}}, ErrInvalid},
		{"self", peer("self"), ErrInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRegistry("self", nil)
			if _, err := r.AddPeer(tc.p); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if len(r.Peers()) != 0 {
				t.Fatal("rejected peer was stored")
			}
		})
	}
}

func TestDuplicatePeerIsConflictAndOriginalKept(t *testing.T) {
	r := NewRegistry("self", nil)
	first := peer("n1")
	r.AddPeer(first)
	dup := Peer{ID: "n1", Addrs: Addresses{GRPC: "10.0.0.9:1"}}
	if _, err := r.AddPeer(dup); !errors.Is(err, ErrConflict) {
		t.Fatalf("want conflict, got %v", err)
	}
	got, _ := r.Peer("n1")
	if got.Addrs.GRPC != first.Addrs.GRPC {
		t.Fatal("duplicate overwrote original")
	}
}

func TestPeerTableIsBounded(t *testing.T) {
	r := NewRegistry("self", nil)
	for i := 0; i < MaxPeers; i++ {
		if _, err := r.AddPeer(peer(fmt.Sprintf("p%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.AddPeer(peer("one-too-many")); !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict at limit, got %v", err)
	}
}

func TestSnapshotIsACopy(t *testing.T) {
	r := NewRegistry("self", nil)
	r.AddPeer(peer("n1"))
	snap := r.Snapshot()
	snap.Peers[0].ID = "tampered"
	if got, _ := r.Peer("n1"); got.ID != "n1" {
		t.Fatal("mutating a snapshot changed shared state")
	}
}

func TestPeerExpiry(t *testing.T) {
	now, advance := clock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	r := NewRegistry("self", now)
	r.AddPeer(peer("static"))
	r.AddPeer(peer("dynamic"))
	r.TouchPeer("dynamic", 10*time.Second)

	advance(5 * time.Second)
	if gone := r.ExpirePeers(); len(gone) != 0 {
		t.Fatalf("expired too early: %v", gone)
	}
	advance(6 * time.Second)
	if gone := r.ExpirePeers(); len(gone) != 1 || gone[0] != "dynamic" {
		t.Fatalf("want [dynamic], got %v", gone)
	}
	if _, err := r.Peer("static"); err != nil {
		t.Fatal("static peer must never expire")
	}
}

func TestFileValidation(t *testing.T) {
	r := NewRegistry("self", nil)
	bad := []FileMeta{
		{Name: "../etc/passwd", Size: 1, SHA256: hashA},
		{Name: ".hidden", Size: 1, SHA256: hashA},
		{Name: "a..b", Size: 1, SHA256: hashA},
		{Name: "dir/file", Size: 1, SHA256: hashA},
		{Name: "ok.txt", Size: -1, SHA256: hashA},
		{Name: "ok.txt", Size: MaxFileSize + 1, SHA256: hashA},
		{Name: "ok.txt", Size: 1, SHA256: "ABC"},
	}
	for _, f := range bad {
		if _, _, err := r.PutFile(f); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: want ErrInvalid, got %v", f, err)
		}
	}
	got, _, err := r.PutFile(FileMeta{Name: "notes-1.txt", Size: 12, SHA256: hashA})
	if err != nil || got.Owner != "self" {
		t.Fatalf("valid file rejected or owner unset: %+v %v", got, err)
	}
}

// Many goroutines add, read and snapshot at once. Run with -race: the
// detector, not just the final count, is what proves there is no corruption.
func TestConcurrentAccessKeepsStateConsistent(t *testing.T) {
	r := NewRegistry("self", nil)
	const workers, perWorker = 15, 16 // 240 + "shared" stays under MaxPeers

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				id := fmt.Sprintf("w%d-p%d", w, i)
				if _, err := r.AddPeer(peer(id)); err != nil {
					t.Errorf("add %s: %v", id, err)
				}
				_ = r.Snapshot()
				_, _ = r.AddPeer(peer("shared")) // contended duplicate
			}
		}(w)
	}
	wg.Wait()

	got := r.Peers()
	want := workers*perWorker + 1 // +1 for "shared", inserted exactly once
	if len(got) != want {
		t.Fatalf("got %d peers, want %d", len(got), want)
	}
	for i := 1; i < len(got); i++ {
		if got[i-1].ID >= got[i].ID {
			t.Fatal("snapshot not strictly sorted")
		}
	}
}

// A subscriber that reacts to an event by reading the registry must not
// deadlock: the registry publishes only after releasing its lock.
func TestRegistryPublishesAfterUnlocking(t *testing.T) {
	bus := events.New("self")
	r := NewRegistry("self", nil)
	r.SetPublisher(bus)
	sub := bus.Subscribe("reader", 8, nil)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 3; i++ {
			e := <-sub.C
			_ = r.Snapshot() // call back into the registry
			_ = e
		}
	}()
	r.AddPeer(peer("n1"))
	r.PutFile(FileMeta{Name: "a.txt", Size: 1, SHA256: hashA})
	r.RemovePeer("n1")

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("subscriber deadlocked against registry")
	}
	if st := bus.Stats(); st.Published != 3 {
		t.Fatalf("published %d events, want 3", st.Published)
	}
}

func gossipPeer(id string, inc int64, hb uint64) Peer {
	return Peer{ID: id, Addrs: Addresses{GRPC: "10.0.0.1:9090"}, Incarnation: inc, Heartbeat: hb}
}

func TestMergePeerVersionRules(t *testing.T) {
	now, advance := clock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	r := NewRegistry("self", now)
	ttl := 5 * time.Second

	if j, _, _ := r.MergePeer(gossipPeer("n2", 100, 1), ttl); !j {
		t.Fatal("unknown peer should join")
	}
	if _, u, _ := r.MergePeer(gossipPeer("n2", 100, 1), ttl); u {
		t.Fatal("equal version must not update")
	}
	advance(4 * time.Second)
	if _, u, _ := r.MergePeer(gossipPeer("n2", 100, 5), ttl); !u {
		t.Fatal("higher heartbeat should update")
	}
	if _, u, _ := r.MergePeer(gossipPeer("n2", 100, 3), ttl); u {
		t.Fatal("stale heartbeat must be ignored")
	}
	// Restart: new incarnation with heartbeat reset to 0 still wins.
	if _, u, _ := r.MergePeer(gossipPeer("n2", 200, 0), ttl); !u {
		t.Fatal("new incarnation must win despite lower heartbeat")
	}
	if _, _, _ = r.MergePeer(gossipPeer("self", 999, 999), ttl); len(r.Peers()) != 1 {
		t.Fatal("record about ourselves must be ignored")
	}
	// No fresh heartbeat for longer than ttl -> expires.
	advance(6 * time.Second)
	if gone := r.ExpirePeers(); len(gone) != 1 || gone[0] != "n2" {
		t.Fatalf("expected n2 to expire, got %v", gone)
	}
	// A slower node still gossips n2's last version: it must not resurrect.
	if j, _, _ := r.MergePeer(gossipPeer("n2", 200, 0), ttl); j {
		t.Fatal("stale gossip resurrected an expired peer")
	}
	// A genuinely newer heartbeat (n2 is alive after all) readmits it.
	if j, _, _ := r.MergePeer(gossipPeer("n2", 200, 1), ttl); !j {
		t.Fatal("newer version should readmit the peer")
	}
	if _, _, err := r.MergePeer(Peer{ID: "BAD"}, ttl); !errors.Is(err, ErrInvalid) {
		t.Fatal("invalid gossip record accepted")
	}
}
