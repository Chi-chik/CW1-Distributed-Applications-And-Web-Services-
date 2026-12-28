package events

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestTwoSubscribersBothReceiveFileAdded(t *testing.T) {
	b := New("node1")
	s1 := b.Subscribe("audit", 8, nil)
	s2 := b.Subscribe("sync", 8, nil)

	b.Publish(FileAdded, "a.txt", map[string]string{"sha256": "abc"})

	for _, s := range []*Subscription{s1, s2} {
		select {
		case e := <-s.C:
			if e.Type != FileAdded || e.Subject != "a.txt" || e.Source != "node1" || e.Seq != 1 {
				t.Fatalf("%s got %+v", s.Name, e)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s received nothing", s.Name)
		}
	}
}

func TestSlowSubscriberNeverBlocksPublisher(t *testing.T) {
	b := New("n")
	slow := b.Subscribe("slow", 1, nil) // never read
	fast := b.Subscribe("fast", 2000, nil)

	start := time.Now()
	for i := 0; i < 1000; i++ {
		b.Publish(FileAdded, "f", nil)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("publisher was held up: %s", elapsed)
	}
	if slow.Dropped() != 999 {
		t.Fatalf("slow dropped %d, want 999", slow.Dropped())
	}
	if fast.Dropped() != 0 || len(fast.C) != 1000 {
		t.Fatalf("fast subscriber affected by slow one: dropped=%d buffered=%d", fast.Dropped(), len(fast.C))
	}
	if st := b.Stats(); st.Published != 1000 || st.Dropped != 999 {
		t.Fatalf("stats %+v", st)
	}
}

func TestSequenceGapRevealsDrops(t *testing.T) {
	b := New("n")
	s := b.Subscribe("s", 1, nil)
	b.Publish(FileAdded, "1", nil) // delivered (seq 1)
	b.Publish(FileAdded, "2", nil) // dropped (seq 2)
	first := <-s.C
	b.Publish(FileAdded, "3", nil) // delivered (seq 3)
	second := <-s.C
	if second.Seq-first.Seq != 2 {
		t.Fatalf("expected visible gap, got %d then %d", first.Seq, second.Seq)
	}
}

func TestFilter(t *testing.T) {
	b := New("n")
	peers := b.Subscribe("peers", 4, func(e Event) bool { return e.Type == PeerJoined || e.Type == PeerLeft })
	b.Publish(FileAdded, "x", nil)
	b.Publish(PeerJoined, "node2", nil)
	if e := <-peers.C; e.Type != PeerJoined {
		t.Fatalf("filter let through %v", e.Type)
	}
	if len(peers.C) != 0 {
		t.Fatal("unexpected extra event")
	}
}

func TestCancelledSubscriberStopsAndPublisherContinues(t *testing.T) {
	b := New("n")
	s := b.Subscribe("s", 1, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx, func(Event) {}); close(done) }()
	cancel()
	<-done
	s.Close()
	s.Close() // idempotent
	b.Publish(FileAdded, "after", nil)
	if _, ok := <-s.C; ok {
		t.Fatal("closed subscription still delivering")
	}
}

func TestAttrsAreCopied(t *testing.T) {
	b := New("n")
	s := b.Subscribe("s", 1, nil)
	attrs := map[string]string{"k": "v"}
	b.Publish(FileAdded, "x", attrs)
	attrs["k"] = "changed"
	if e := <-s.C; e.Attrs["k"] != "v" {
		t.Fatal("publisher's later mutation leaked into the event")
	}
}

// Publish, Subscribe, Close and bus Close all at once. Run with -race; the
// pass condition is "no panic (send on closed channel), no race, no hang".
func TestConcurrentPublishSubscribeAndClose(t *testing.T) {
	b := New("n")
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					b.Publish(FileAdded, "x", nil)
				}
			}
		}()
	}
	for i := 0; i < 50; i++ {
		s := b.Subscribe("churn", 2, nil)
		go func() {
			for range s.C {
			}
		}()
		s.Close()
	}
	b.Close()
	close(stop)
	wg.Wait()
	if e := b.Publish(FileAdded, "x", nil); e.Seq != 0 {
		t.Fatal("publish after close should be a no-op")
	}
	if s := b.Subscribe("late", 1, nil); func() bool { _, ok := <-s.C; return ok }() {
		t.Fatal("subscribe after close should return a closed channel")
	}
}
