// Package syncer makes every node converge on the same set of files.
//
// Conflict policy (deterministic, documented, and the same on every node):
//
//	A file version is the pair (updatedAt in Unix ms, sha256 hex).
//	The greater version wins: newest timestamp first; on an exact timestamp
//	tie, the lexicographically greater SHA-256.
//
// Because every node orders versions identically and only ever moves to a
// greater version, all nodes converge on the maximum version regardless of
// the order in which they hear about changes ("last writer wins" with a
// deterministic tiebreak). A copied file keeps its original timestamp, so
// copying never creates a "newer" version.
//
// Known limitation: deletions aren't propagated (no tombstones), so a file
// deleted on one node comes back from a peer that still has it.
package syncer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"p2pfs/gen/peerv1"
	"p2pfs/internal/events"
	"p2pfs/internal/rpc"
	"p2pfs/internal/state"
	"p2pfs/internal/storage"
)

// Version identifies one version of a file.
type Version struct {
	UpdatedMs int64
	SHA256    string
}

// Greater reports whether a beats b under the conflict policy.
func (a Version) Greater(b Version) bool {
	if a.UpdatedMs != b.UpdatedMs {
		return a.UpdatedMs > b.UpdatedMs
	}
	return a.SHA256 > b.SHA256
}

// Syncer pulls missing or newer files from live peers.
type Syncer struct {
	Reg         *state.Registry
	Store       *storage.Store
	Pool        *rpc.Pool
	Bus         *events.Bus
	Log         *slog.Logger
	Interval    time.Duration
	MaxParallel int // concurrent fetches per peer
	FullEvery   int // full sweep every N intervals even if digests look unchanged

	kick    chan struct{}
	once    sync.Once
	mu      sync.Mutex
	synced  map[string]string // peer ID -> digest we last completed a sync against
	fetched atomic.Uint64
	failed  atomic.Uint64
	skipped atomic.Uint64
	wins    atomic.Uint64 // conflicts resolved in the remote's favour
}

func (s *Syncer) init() {
	s.once.Do(func() {
		s.kick = make(chan struct{}, 1)
		s.synced = map[string]string{}
		if s.MaxParallel < 1 {
			s.MaxParallel = 2
		}
		if s.FullEvery < 1 {
			s.FullEvery = 10
		}
	})
}

// Kick asks for a sync soon (non-blocking; repeated kicks coalesce).
func (s *Syncer) Kick() {
	s.init()
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Stats for diagnostics.
type Stats struct {
	Fetched         uint64 `json:"fetched"`
	Failed          uint64 `json:"failed"`
	UpToDate        uint64 `json:"upToDate"`
	ConflictsRemote uint64 `json:"conflictsResolvedForRemote"`
}

// Stats returns counters.
func (s *Syncer) Stats() Stats {
	return Stats{Fetched: s.fetched.Load(), Failed: s.failed.Load(), UpToDate: s.skipped.Load(), ConflictsRemote: s.wins.Load()}
}

// Run syncs on a timer and whenever kicked, until ctx is cancelled.
func (s *Syncer) Run(ctx context.Context) {
	s.init()
	t := time.NewTicker(s.Interval)
	defer t.Stop()
	for round := 1; ; round++ {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.kick:
		}
		s.SyncAll(ctx, round%s.FullEvery == 0)
	}
}

// SyncAll syncs from every live peer whose advertised digest changed since
// our last successful sync (or all of them when full is true).
func (s *Syncer) SyncAll(ctx context.Context, full bool) {
	s.init()
	for _, p := range s.Reg.Peers() {
		if ctx.Err() != nil {
			return
		}
		if p.Addrs.GRPC == "" {
			continue
		}
		s.mu.Lock()
		last, seen := s.synced[p.ID]
		s.mu.Unlock()
		if !full && seen && p.FilesDigest != "" && last == p.FilesDigest {
			continue // nothing changed on that peer since we last synced
		}
		if err := s.SyncPeer(ctx, p); err != nil {
			s.Log.Warn("sync from peer incomplete", "peer", p.ID, "err", err)
			continue
		}
		s.mu.Lock()
		s.synced[p.ID] = p.FilesDigest
		s.mu.Unlock()
	}
}

// SyncPeer compares one peer's file list with ours and fetches what we need.
func (s *Syncer) SyncPeer(ctx context.Context, p state.Peer) error {
	cl, err := s.Pool.Client(p.Addrs.GRPC, p.ID)
	if err != nil {
		return err
	}
	lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	remote, _, err := rpc.ListAllFiles(lctx, cl, "", 20)
	cancel()
	if err != nil {
		return err
	}

	sem := make(chan struct{}, s.MaxParallel) // bounded concurrency
	var wg sync.WaitGroup
	var errMu sync.Mutex
	var errs []error
	for _, f := range remote {
		rv := Version{f.GetUpdatedUnixMs(), f.GetSha256Hex()}
		if local, err := s.Reg.File(f.GetName()); err == nil {
			lv := Version{local.UpdatedAt.UnixMilli(), local.SHA256}
			if lv == rv || !rv.Greater(lv) {
				s.skipped.Add(1)
				continue // same version, or ours wins
			}
			s.wins.Add(1)
			s.Log.Info("conflict resolved in favour of peer", "file", f.GetName(), "peer", p.ID,
				"local", fmt.Sprintf("%d/%.8s", lv.UpdatedMs, lv.SHA256), "remote", fmt.Sprintf("%d/%.8s", rv.UpdatedMs, rv.SHA256))
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(f *peerv1.FileMetadata) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := s.Fetch(ctx, cl, p.ID, f); err != nil {
				s.failed.Add(1)
				errMu.Lock()
				errs = append(errs, err)
				errMu.Unlock()
				return
			}
			s.fetched.Add(1)
		}(f)
	}
	wg.Wait()
	return errors.Join(errs...)
}

// Fetch streams one file from a peer into storage. Storage verifies the
// size and SHA-256 we expect *before* the atomic rename, so a corrupt or
// malicious transfer never becomes visible.
func (s *Syncer) Fetch(ctx context.Context, cl peerv1.PeerServiceClient, peerID string, f *peerv1.FileMetadata) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	stream, err := cl.FetchFile(ctx, &peerv1.FetchFileRequest{Name: f.GetName(), ExpectedSha256Hex: f.GetSha256Hex()})
	if err != nil {
		return err
	}
	first, err := stream.Recv()
	if err != nil {
		return fmt.Errorf("fetch %s: %w", f.GetName(), err)
	}
	m := first.GetMeta()
	if m == nil || m.GetName() != f.GetName() || m.GetSha256Hex() != f.GetSha256Hex() || m.GetSizeBytes() != f.GetSizeBytes() {
		return s.reject(peerID, f, errors.New("stream metadata does not match listing"))
	}

	// Pipe chunks into storage as they arrive: memory use stays at one chunk.
	pr, pw := io.Pipe()
	go func() {
		for {
			c, err := stream.Recv()
			if err == io.EOF {
				pw.Close()
				return
			}
			if err != nil {
				pw.CloseWithError(err)
				return
			}
			if _, err := pw.Write(c.GetData()); err != nil {
				return // reader gave up (e.g. size limit hit); stream ends with ctx
			}
		}
	}()
	_, _, err = s.Store.Put(ctx, f.GetName(), pr, storage.PutOptions{
		ExpectedSize:   f.GetSizeBytes(),
		ExpectedSHA256: f.GetSha256Hex(),
		ModTime:        time.UnixMilli(f.GetUpdatedUnixMs()), // keep the original version time
	})
	pr.CloseWithError(errors.New("done")) // unblock the pump goroutine if Put stopped early
	if err != nil {
		if errors.Is(err, state.ErrIntegrity) || errors.Is(err, state.ErrTooLarge) {
			return s.reject(peerID, f, err)
		}
		return fmt.Errorf("fetch %s from %s: %w", f.GetName(), peerID, err)
	}
	s.Log.Info("file synced", "file", f.GetName(), "from", peerID, "sha256", f.GetSha256Hex(), "size", f.GetSizeBytes())
	return nil
}

func (s *Syncer) reject(peerID string, f *peerv1.FileMetadata, err error) error {
	s.Log.Warn("file rejected", "file", f.GetName(), "from", peerID, "err", err)
	if s.Bus != nil {
		s.Bus.Publish(events.FileRejected, f.GetName(), map[string]string{"peer": peerID, "reason": err.Error()})
	}
	return fmt.Errorf("%s from %s rejected: %w", f.GetName(), peerID, err)
}
