// Package state holds the node's shared mutable state. It is the single owner:
// transports (REST, TCP, UDP, gRPC) call its methods and never touch the data
// directly. Every method takes the lock, so callers need no synchronisation.
//
// Ownership rule: maps live only inside Registry and are guarded by mu.
// Values go in and come out by copy, so no caller can hold a reference into
// shared state. Read methods return sorted slices, so output is deterministic.
package state

import (
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"p2pfs/internal/events"
)

// Sentinel errors let transports map failures to protocol-specific codes
// (HTTP 422/404/409, gRPC InvalidArgument/NotFound/AlreadyExists).
var (
	ErrInvalid  = errors.New("invalid")
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("conflict")
	// ErrUnavailable means a remote peer could not be reached.
	ErrUnavailable = errors.New("peer unavailable")
	// ErrTooLarge means content exceeded a size limit.
	ErrTooLarge = errors.New("too large")
	// ErrIntegrity means content did not match its expected size or hash.
	ErrIntegrity = errors.New("integrity check failed")
)

// NodeStatus is the operator-controlled mode of this node.
type NodeStatus string

const (
	StatusActive      NodeStatus = "active"
	StatusDraining    NodeStatus = "draining"
	StatusMaintenance NodeStatus = "maintenance"
)

func (s NodeStatus) valid() bool {
	switch s {
	case StatusActive, StatusDraining, StatusMaintenance:
		return true
	}
	return false
}

// SelfInfo describes this node.
type SelfInfo struct {
	ID        string     `json:"id"`
	Status    NodeStatus `json:"status"`
	Reason    string     `json:"reason,omitempty"`
	UpdatedAt time.Time  `json:"updatedAt"`
}

// Snapshot is an immutable, deterministic copy of the whole state.
type Snapshot struct {
	Self  SelfInfo   `json:"self"`
	Peers []Peer     `json:"peers"`
	Files []FileMeta `json:"files"`
}

// Publisher receives a notification after every state change. It is called
// *after* the lock is released, so a subscriber reacting to an event can
// safely call back into the Registry without deadlocking.
type Publisher interface {
	Publish(typ events.Type, subject string, attrs map[string]string) events.Event
}

type nopPublisher struct{}

func (nopPublisher) Publish(events.Type, string, map[string]string) events.Event {
	return events.Event{}
}

// Registry is the node's state owner.
type Registry struct {
	pub   Publisher
	mu    sync.RWMutex
	now   func() time.Time
	self  SelfInfo
	peers map[string]Peer
	files map[string]FileMeta
	// dead remembers the last version of each expired peer, so stale gossip
	// from slower nodes can't resurrect it. Only a strictly newer version (a
	// fresh heartbeat or a restart) readmits it.
	dead map[string]Peer
}

// NewRegistry creates state for the node with the given ID.
func NewRegistry(nodeID string, now func() time.Time) *Registry {
	if now == nil {
		now = time.Now
	}
	return &Registry{
		pub:   nopPublisher{},
		now:   now,
		self:  SelfInfo{ID: nodeID, Status: StatusActive, UpdatedAt: now().UTC()},
		peers: make(map[string]Peer),
		files: make(map[string]FileMeta),
		dead:  make(map[string]Peer),
	}
}

// SetPublisher wires an event sink. Call before the registry is shared.
func (r *Registry) SetPublisher(p Publisher) {
	if p != nil {
		r.pub = p
	}
}

// ---- self ----

// Self returns a copy of this node's info.
func (r *Registry) Self() SelfInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.self
}

// SetStatus validates first, then writes, so a bad request changes nothing.
func (r *Registry) SetStatus(status NodeStatus, reason string) (SelfInfo, error) {
	if !status.valid() {
		return SelfInfo{}, fmt.Errorf("%w: status %q must be active, draining or maintenance", ErrInvalid, status)
	}
	if len(reason) > MaxReasonLen {
		return SelfInfo{}, fmt.Errorf("%w: reason longer than %d characters", ErrInvalid, MaxReasonLen)
	}
	r.mu.Lock()
	r.self.Status = status
	r.self.Reason = reason
	r.self.UpdatedAt = r.now().UTC()
	self := r.self
	r.mu.Unlock()
	r.pub.Publish(events.NodeStatus, self.ID, map[string]string{"status": string(status)})
	return self, nil
}

// ---- peers ----

// AddPeer inserts a new peer. Duplicates are a conflict, not a silent update:
// the API caller should know they're about to replace something.
func (r *Registry) AddPeer(p Peer) (Peer, error) {
	if err := p.Validate(); err != nil {
		return Peer{}, err
	}
	added, err := r.addPeerLocked(p)
	if err == nil {
		r.pub.Publish(events.PeerJoined, added.ID, map[string]string{"source": added.Source})
	}
	return added, err
}

func (r *Registry) addPeerLocked(p Peer) (Peer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p.ID == r.self.ID {
		return Peer{}, fmt.Errorf("%w: a node cannot add itself as a peer", ErrInvalid)
	}
	if _, exists := r.peers[p.ID]; exists {
		return Peer{}, fmt.Errorf("%w: peer %q already registered", ErrConflict, p.ID)
	}
	if len(r.peers) >= MaxPeers {
		return Peer{}, fmt.Errorf("%w: peer table full (%d)", ErrConflict, MaxPeers)
	}
	now := r.now().UTC()
	p.AddedAt, p.LastSeen = now, now
	if p.Source == "" {
		p.Source = "api"
	}
	r.peers[p.ID] = p
	return p, nil
}

// MergePeer applies one gossip record. A record about this node is ignored
// (nobody else is an authority on us). A record about an unknown peer adds it
// with an expiry; a record with a newer (incarnation, heartbeat) refreshes
// addresses, digest, lastSeen and expiry. Older or equal records change
// nothing, so stale gossip can't resurrect or roll back a peer.
func (r *Registry) MergePeer(p Peer, ttl time.Duration) (joined, updated bool, err error) {
	if err := p.Validate(); err != nil {
		return false, false, err
	}
	r.mu.Lock()
	if p.ID == r.self.ID {
		r.mu.Unlock()
		return false, false, nil
	}
	now := r.now().UTC()
	cur, known := r.peers[p.ID]
	if d, wasDead := r.dead[p.ID]; !known && wasDead && !p.NewerThan(d) {
		r.mu.Unlock()
		return false, false, nil // an echo of a peer we already declared dead
	}
	switch {
	case !known:
		delete(r.dead, p.ID)
		if len(r.peers) >= MaxPeers {
			r.mu.Unlock()
			return false, false, fmt.Errorf("%w: peer table full (%d)", ErrConflict, MaxPeers)
		}
		p.Source, p.AddedAt, p.LastSeen, p.ExpiresAt = "gossip", now, now, now.Add(ttl)
		r.peers[p.ID] = p
		joined = true
	case p.NewerThan(cur):
		cur.Addrs, cur.Incarnation, cur.Heartbeat, cur.FilesDigest = p.Addrs, p.Incarnation, p.Heartbeat, p.FilesDigest
		cur.LastSeen = now
		if !cur.ExpiresAt.IsZero() || cur.Source == "gossip" {
			cur.ExpiresAt = now.Add(ttl)
		}
		r.peers[p.ID] = cur
		updated = true
	}
	r.mu.Unlock()
	if joined {
		r.pub.Publish(events.PeerJoined, p.ID, map[string]string{"source": "gossip"})
	}
	return joined, updated, nil
}

// TouchPeer records that we heard from a peer, extending its expiry.
func (r *Registry) TouchPeer(id string, ttl time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.peers[id]
	if !ok {
		return fmt.Errorf("%w: peer %q", ErrNotFound, id)
	}
	p.LastSeen = r.now().UTC()
	if ttl > 0 {
		p.ExpiresAt = p.LastSeen.Add(ttl)
	}
	r.peers[id] = p
	return nil
}

// ExpirePeers removes peers whose ExpiresAt has passed and returns their IDs
// (sorted). Peers with a zero ExpiresAt (static config) never expire.
func (r *Registry) ExpirePeers() []string {
	gone := r.expirePeersLocked()
	for _, id := range gone {
		r.pub.Publish(events.PeerLeft, id, map[string]string{"reason": "expired"})
	}
	return gone
}

func (r *Registry) expirePeersLocked() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	var gone []string
	for id, p := range r.peers {
		if !p.ExpiresAt.IsZero() && now.After(p.ExpiresAt) {
			delete(r.peers, id)
			gone = append(gone, id)
			if p.Incarnation > 0 && len(r.dead) < MaxPeers {
				r.dead[id] = p
			}
		}
	}
	sort.Strings(gone)
	return gone
}

// RemovePeer deletes a peer.
func (r *Registry) RemovePeer(id string) error {
	r.mu.Lock()
	_, ok := r.peers[id]
	delete(r.peers, id)
	r.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: peer %q", ErrNotFound, id)
	}
	r.pub.Publish(events.PeerLeft, id, map[string]string{"reason": "removed"})
	return nil
}

// Peer returns one peer by ID.
func (r *Registry) Peer(id string) (Peer, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.peers[id]
	if !ok {
		return Peer{}, fmt.Errorf("%w: peer %q", ErrNotFound, id)
	}
	return p, nil
}

// Peers returns all peers sorted by ID. Go map iteration order is random
// on purpose, so sorting is what makes the output deterministic.
func (r *Registry) Peers() []Peer {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.peersLocked()
}

func (r *Registry) peersLocked() []Peer {
	out := make([]Peer, 0, len(r.peers))
	for _, p := range r.peers {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ---- files ----

// PutFile inserts or replaces metadata for a file this node holds. Content
// lives in storage; the registry is the queryable view of it. The caller
// sets UpdatedAt (the version time); Owner defaults to this node.
func (r *Registry) PutFile(f FileMeta) (FileMeta, bool, error) {
	if err := f.Validate(); err != nil {
		return FileMeta{}, false, err
	}
	r.mu.Lock()
	_, existed := r.files[f.Name]
	if !existed && len(r.files) >= MaxFiles {
		r.mu.Unlock()
		return FileMeta{}, false, fmt.Errorf("%w: file table full (%d)", ErrConflict, MaxFiles)
	}
	if f.Owner == "" {
		f.Owner = r.self.ID
	}
	if f.UpdatedAt.IsZero() {
		f.UpdatedAt = r.now().UTC()
	}
	r.files[f.Name] = f
	r.mu.Unlock()

	typ := events.FileAdded
	if existed {
		typ = events.FileUpdated
	}
	r.pub.Publish(typ, f.Name, map[string]string{"sha256": f.SHA256, "size": fmt.Sprint(f.Size)})
	return f, !existed, nil
}

// RemoveFile deletes a file's metadata.
func (r *Registry) RemoveFile(name string) error {
	r.mu.Lock()
	_, ok := r.files[name]
	delete(r.files, name)
	r.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: file %q", ErrNotFound, name)
	}
	r.pub.Publish(events.FileDeleted, name, nil)
	return nil
}

// File returns metadata for one file.
func (r *Registry) File(name string) (FileMeta, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	f, ok := r.files[name]
	if !ok {
		return FileMeta{}, fmt.Errorf("%w: file %q", ErrNotFound, name)
	}
	return f, nil
}

// Files returns all file metadata sorted by name.
func (r *Registry) Files() []FileMeta {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.filesLocked()
}

func (r *Registry) filesLocked() []FileMeta {
	out := make([]FileMeta, 0, len(r.files))
	for _, f := range r.files {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Snapshot returns a consistent copy of everything under one read lock,
// so peers and files are from the same instant.
func (r *Registry) Snapshot() Snapshot {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return Snapshot{Self: r.self, Peers: r.peersLocked(), Files: r.filesLocked()}
}
