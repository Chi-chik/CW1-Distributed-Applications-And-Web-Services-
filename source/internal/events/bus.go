// Package events is an in-process publish/subscribe bus built on channels.
//
// Delivery semantics (deliberately simple, and stated so nobody assumes more):
//   - At-most-once: if a subscriber's buffer is full, the event is dropped
//     for that subscriber and counted. The publisher NEVER blocks.
//   - Per-subscriber FIFO: a subscriber sees events in publication order.
//   - Gap detection: events carry a global sequence number, so a subscriber
//     can tell it missed something (Seq jumps).
//   - No durability, no replay: subscribers only see events published while
//     they are subscribed, and nothing survives a restart.
package events

import (
	"context"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Type names an event.
type Type string

const (
	FileAdded    Type = "file.added"
	FileUpdated  Type = "file.updated"
	FileDeleted  Type = "file.deleted"
	FileRejected Type = "file.rejected" // integrity or validation failure during sync
	PeerJoined   Type = "peer.joined"
	PeerLeft     Type = "peer.left" // removed or expired
	NodeStatus   Type = "node.status"
)

// Event is immutable once published. Attrs is copied on publish.
type Event struct {
	Seq     uint64            `json:"seq"`
	Type    Type              `json:"type"`
	At      time.Time         `json:"at"`
	Source  string            `json:"source"`  // node that published it
	Subject string            `json:"subject"` // file name or peer ID
	Attrs   map[string]string `json:"attrs,omitempty"`
}

// Subscription is one consumer's view of the bus.
type Subscription struct {
	Name    string
	C       <-chan Event // closed when the subscription or the bus closes
	ch      chan Event
	filter  func(Event) bool
	bus     *Bus
	dropped atomic.Uint64
	got     atomic.Uint64
	once    sync.Once
}

// Dropped is how many events this subscriber missed because it was slow.
func (s *Subscription) Dropped() uint64 { return s.dropped.Load() }

// Close unsubscribes. Safe to call more than once and concurrently with Publish.
func (s *Subscription) Close() { s.bus.remove(s) }

// Run calls fn for every event until ctx is cancelled or the subscription
// closes. fn runs on this goroutine, so a slow fn makes *this* subscriber
// slow (and drop events), never the publisher.
func (s *Subscription) Run(ctx context.Context, fn func(Event)) {
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-s.C:
			if !ok {
				return
			}
			fn(e)
		}
	}
}

// Bus fans events out to subscribers.
type Bus struct {
	source string
	now    func() time.Time
	seq    atomic.Uint64

	mu     sync.RWMutex
	subs   map[*Subscription]struct{}
	closed bool

	published atomic.Uint64
	dropped   atomic.Uint64
}

// New creates a bus; source is stamped on every event.
func New(source string) *Bus {
	return &Bus{source: source, now: time.Now, subs: make(map[*Subscription]struct{})}
}

// Subscribe registers a consumer with a buffer of size buffer (min 1).
// filter may be nil to receive everything.
func (b *Bus) Subscribe(name string, buffer int, filter func(Event) bool) *Subscription {
	if buffer < 1 {
		buffer = 1
	}
	ch := make(chan Event, buffer)
	s := &Subscription{Name: name, C: ch, ch: ch, filter: filter, bus: b}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		close(ch)
		return s
	}
	b.subs[s] = struct{}{}
	return s
}

// Publish stamps and delivers an event to every matching subscriber without
// blocking. It returns the stamped event (Seq 0 if the bus is closed).
//
// Why holding RLock while sending is safe: sends are non-blocking (select
// with default), so the lock is held for microseconds. And because Close
// and remove take the write lock before closing a channel, no send can
// ever hit a closed channel.
func (b *Bus) Publish(typ Type, subject string, attrs map[string]string) Event {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.closed {
		return Event{}
	}
	e := Event{Seq: b.seq.Add(1), Type: typ, At: b.now().UTC(), Source: b.source, Subject: subject}
	if len(attrs) > 0 {
		e.Attrs = make(map[string]string, len(attrs))
		for k, v := range attrs {
			e.Attrs[k] = v
		}
	}
	b.published.Add(1)
	for s := range b.subs {
		if s.filter != nil && !s.filter(e) {
			continue
		}
		select {
		case s.ch <- e:
			s.got.Add(1)
		default: // back-pressure policy: drop for this subscriber only
			s.dropped.Add(1)
			b.dropped.Add(1)
		}
	}
	return e
}

func (b *Bus) remove(s *Subscription) {
	s.once.Do(func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if _, ok := b.subs[s]; ok {
			delete(b.subs, s)
			close(s.ch)
		}
	})
}

// Close closes every subscription; later Publish calls are no-ops.
func (b *Bus) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	for s := range b.subs {
		close(s.ch)
		delete(b.subs, s)
	}
}

// SubscriberStats describes one subscriber, for diagnostics.
type SubscriberStats struct {
	Name      string `json:"name"`
	Delivered uint64 `json:"delivered"`
	Dropped   uint64 `json:"dropped"`
	Buffered  int    `json:"buffered"`
	Capacity  int    `json:"capacity"`
}

// Stats is a diagnostic snapshot of the bus.
type Stats struct {
	Published   uint64            `json:"published"`
	Dropped     uint64            `json:"dropped"`
	Subscribers []SubscriberStats `json:"subscribers"`
}

// Stats returns counters, with subscribers sorted by name.
func (b *Bus) Stats() Stats {
	b.mu.RLock()
	defer b.mu.RUnlock()
	st := Stats{Published: b.published.Load(), Dropped: b.dropped.Load()}
	for s := range b.subs {
		st.Subscribers = append(st.Subscribers, SubscriberStats{
			Name: s.Name, Delivered: s.got.Load(), Dropped: s.dropped.Load(), Buffered: len(s.ch), Capacity: cap(s.ch),
		})
	}
	sort.Slice(st.Subscribers, func(i, j int) bool { return st.Subscribers[i].Name < st.Subscribers[j].Name })
	return st
}
