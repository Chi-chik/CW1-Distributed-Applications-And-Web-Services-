// Package storage keeps file content on local disk.
//
// Invariants (each one is tested):
//  1. Confinement: every file lives directly in one directory. Names are
//     allow-listed (no '/', no leading '.', no '..'), so no path can escape.
//  2. Bounded: no stored file exceeds MaxSize; an oversize write is aborted
//     as soon as the limit is crossed, not after reading everything.
//  3. No partial visibility: content is written to a temp file, verified,
//     fsynced, then renamed over the target. rename(2) within one directory is
//     atomic, so a reader sees the complete old file or the complete new one.
//  4. Metadata matches content: SHA-256 and size are computed from the bytes
//     actually written, and are published under the same lock as the rename.
//  5. Crash cleanup: leftover temp files (".tmp-*") are deleted on Open.
package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"p2pfs/internal/state"
)

const tmpPrefix = ".tmp-" // can never collide: valid names can't start with '.'

// Meta describes one stored file.
type Meta struct {
	Name    string
	Size    int64
	SHA256  string
	ModTime time.Time // the version time; preserved when a file is synced
}

// PutOptions are optional expectations a write must meet before commit.
type PutOptions struct {
	ExpectedSize   int64     // -1 = unknown
	ExpectedSHA256 string    // "" = unknown
	ModTime        time.Time // zero = now
}

// Store is a directory of verified files.
type Store struct {
	dir     string
	maxSize int64
	log     *slog.Logger
	writers chan struct{} // semaphore bounding concurrent writes

	mu    sync.RWMutex // guards files AND the rename step
	files map[string]Meta

	// OnChange, if set, runs inside the commit critical section, in commit
	// order. The node uses it to keep the registry's metadata identical to
	// what's on disk. deleted=true for removals. It must not call back into
	// the Store (lock order is always Store.mu -> anything else).
	OnChange func(m Meta, deleted bool)
}

// Open prepares dir (creating it with 0700), removes crash leftovers and
// rebuilds metadata by hashing every valid file.
func Open(dir string, maxSize int64, maxWriters int, log *slog.Logger) (*Store, error) {
	if maxWriters < 1 {
		maxWriters = 1
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("storage dir: %w", err)
	}
	s := &Store{dir: dir, maxSize: maxSize, log: log, writers: make(chan struct{}, maxWriters), files: map[string]Meta{}}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		name := e.Name()
		path := filepath.Join(dir, name)
		if strings.HasPrefix(name, tmpPrefix) {
			log.Warn("removing leftover temp file", "file", name)
			_ = os.Remove(path)
			continue
		}
		if !e.Type().IsRegular() || state.ValidateName(name) != nil {
			log.Warn("ignoring unexpected entry in storage dir", "entry", name)
			continue
		}
		m, err := hashFile(path, maxSize)
		if err != nil {
			log.Warn("ignoring unreadable or oversize file", "file", name, "err", err)
			continue
		}
		m.Name = name
		s.files[name] = m
	}
	return s, nil
}

// Dir is the storage directory.
func (s *Store) Dir() string { return s.dir }

// MaxSize is the per-file limit in bytes.
func (s *Store) MaxSize() int64 { return s.maxSize }

func hashFile(path string, max int64) (Meta, error) {
	f, err := os.Open(path)
	if err != nil {
		return Meta{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return Meta{}, err
	}
	if st.Size() > max {
		return Meta{}, fmt.Errorf("%w: %d bytes", state.ErrTooLarge, st.Size())
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return Meta{}, err
	}
	return Meta{Size: n, SHA256: hex.EncodeToString(h.Sum(nil)), ModTime: st.ModTime().UTC()}, nil
}

// ctxReader aborts a long copy promptly when ctx is cancelled.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// Put streams r into the store under name. It returns the committed metadata
// and whether the name was new. On any error nothing becomes visible and no
// temp file is left behind.
func (s *Store) Put(ctx context.Context, name string, r io.Reader, opt PutOptions) (Meta, bool, error) {
	if err := state.ValidateName(name); err != nil {
		return Meta{}, false, err
	}
	if opt.ExpectedSize > s.maxSize {
		return Meta{}, false, fmt.Errorf("%w: %d > %d bytes", state.ErrTooLarge, opt.ExpectedSize, s.maxSize)
	}

	select { // bounded concurrency; waiting respects cancellation
	case s.writers <- struct{}{}:
		defer func() { <-s.writers }()
	case <-ctx.Done():
		return Meta{}, false, ctx.Err()
	}

	tmp, err := os.CreateTemp(s.dir, tmpPrefix+"*")
	if err != nil {
		return Meta{}, false, fmt.Errorf("create temp: %w", err)
	}
	tmpPath := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			tmp.Close()
			_ = os.Remove(tmpPath) // invariant 3 and 5: failures leave nothing behind
		}
	}()

	// Read at most maxSize+1 bytes: if we get the extra byte, it's too big,
	// and we stop reading immediately (invariant 2).
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(ctxReader{ctx, r}, s.maxSize+1))
	if err != nil {
		return Meta{}, false, fmt.Errorf("write %s: %w", name, err)
	}
	if n > s.maxSize {
		return Meta{}, false, fmt.Errorf("%w: exceeds %d bytes", state.ErrTooLarge, s.maxSize)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if opt.ExpectedSize >= 0 && n != opt.ExpectedSize {
		return Meta{}, false, fmt.Errorf("%w: size %d, expected %d", state.ErrIntegrity, n, opt.ExpectedSize)
	}
	if opt.ExpectedSHA256 != "" && sum != opt.ExpectedSHA256 {
		return Meta{}, false, fmt.Errorf("%w: sha256 %s, expected %s", state.ErrIntegrity, sum, opt.ExpectedSHA256)
	}

	// Durability: data must be on disk *before* the rename makes it visible,
	// or a crash could leave a visible, empty file.
	if err := tmp.Sync(); err != nil {
		return Meta{}, false, err
	}
	if err := tmp.Close(); err != nil {
		return Meta{}, false, err
	}
	mod := opt.ModTime
	if mod.IsZero() {
		mod = time.Now()
	}
	mod = mod.UTC().Truncate(time.Millisecond) // ms precision survives the gRPC contract unchanged
	if err := os.Chtimes(tmpPath, mod, mod); err != nil {
		return Meta{}, false, err
	}

	m := Meta{Name: name, Size: n, SHA256: sum, ModTime: mod}
	s.mu.Lock()
	err = os.Rename(tmpPath, filepath.Join(s.dir, name)) // invariant 3: the atomic step
	if err == nil {
		committed = true
		_, existed := s.files[name]
		s.files[name] = m // invariant 4: metadata changes with the rename
		if s.OnChange != nil {
			s.OnChange(m, false)
		}
		s.mu.Unlock()
		syncDir(s.dir)
		return m, !existed, nil
	}
	s.mu.Unlock()
	return Meta{}, false, fmt.Errorf("commit %s: %w", name, err)
}

// syncDir persists the rename itself (the directory entry) on POSIX systems.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

// Open returns a reader for name and the metadata describing exactly the
// bytes that reader will produce. Both are taken under the read lock, so a
// concurrent Put can't slip between them. If a Put renames over the file
// afterwards, this open handle keeps reading the old version.
func (s *Store) Open(name string) (io.ReadCloser, Meta, error) {
	if err := state.ValidateName(name); err != nil {
		return nil, Meta{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.files[name]
	if !ok {
		return nil, Meta{}, fmt.Errorf("%w: file %q", state.ErrNotFound, name)
	}
	f, err := os.Open(filepath.Join(s.dir, name))
	if err != nil {
		return nil, Meta{}, err
	}
	return f, m, nil
}

// Stat returns metadata without opening the file.
func (s *Store) Stat(name string) (Meta, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.files[name]
	if !ok {
		return Meta{}, fmt.Errorf("%w: file %q", state.ErrNotFound, name)
	}
	return m, nil
}

// Delete removes a file.
func (s *Store) Delete(name string) error {
	if err := state.ValidateName(name); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.files[name]; !ok {
		return fmt.Errorf("%w: file %q", state.ErrNotFound, name)
	}
	if err := os.Remove(filepath.Join(s.dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	delete(s.files, name)
	if s.OnChange != nil {
		s.OnChange(Meta{Name: name}, true)
	}
	return nil
}

// List returns all metadata sorted by name.
func (s *Store) List() []Meta {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Meta, 0, len(s.files))
	for _, m := range s.files {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
