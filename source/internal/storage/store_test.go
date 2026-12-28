package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"p2pfs/internal/state"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func newStore(t *testing.T, max int64) *Store {
	t.Helper()
	s, err := Open(t.TempDir(), max, 4, quiet)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func sha(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func noOpts() PutOptions { return PutOptions{ExpectedSize: -1} }

func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	es, _ := os.ReadDir(dir)
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

func TestPutAndOpenRoundTrip(t *testing.T) {
	s := newStore(t, 1024)
	data := []byte("hello world")
	m, created, err := s.Put(context.Background(), "hello.txt", bytes.NewReader(data), noOpts())
	if err != nil || !created {
		t.Fatalf("put: %v created=%v", err, created)
	}
	if m.SHA256 != sha(data) || m.Size != 11 {
		t.Fatalf("meta %+v", m)
	}
	rc, m2, err := s.Open("hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(got, data) || m2 != m {
		t.Fatal("content or metadata mismatch")
	}
	if _, created, _ := s.Put(context.Background(), "hello.txt", strings.NewReader("v2"), noOpts()); created {
		t.Fatal("overwrite reported as create")
	}
}

func TestUnsafeNamesRejected(t *testing.T) {
	s := newStore(t, 1024)
	for _, name := range []string{"../escape", "a/b", ".hidden", "", "..", "x..y", `a\b`, ".tmp-123"} {
		if _, _, err := s.Put(context.Background(), name, strings.NewReader("x"), noOpts()); !errors.Is(err, state.ErrInvalid) {
			t.Errorf("%q: want ErrInvalid, got %v", name, err)
		}
	}
	if len(dirEntries(t, s.Dir())) != 0 {
		t.Fatal("rejected writes left files behind")
	}
}

func TestOversizeAbortsAndLeavesNothing(t *testing.T) {
	s := newStore(t, 10)
	_, _, err := s.Put(context.Background(), "big.bin", bytes.NewReader(make([]byte, 11)), noOpts())
	if !errors.Is(err, state.ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v", err)
	}
	if n := dirEntries(t, s.Dir()); len(n) != 0 {
		t.Fatalf("left behind: %v", n)
	}
	// Stream that never ends: Put must stop reading at the limit.
	_, _, err = s.Put(context.Background(), "inf.bin", zeroes{}, noOpts())
	if !errors.Is(err, state.ErrTooLarge) {
		t.Fatalf("infinite stream: %v", err)
	}
	if _, _, err := s.Put(context.Background(), "x", strings.NewReader("x"), PutOptions{ExpectedSize: 99}); !errors.Is(err, state.ErrTooLarge) {
		t.Fatalf("declared size over limit should fail early: %v", err)
	}
}

type zeroes struct{}

func (zeroes) Read(p []byte) (int, error) { return len(p), nil }

func TestIntegrityMismatchKeepsOldVersion(t *testing.T) {
	s := newStore(t, 1024)
	s.Put(context.Background(), "doc.txt", strings.NewReader("original"), noOpts())

	_, _, err := s.Put(context.Background(), "doc.txt", strings.NewReader("tampered"),
		PutOptions{ExpectedSize: -1, ExpectedSHA256: sha([]byte("something else"))})
	if !errors.Is(err, state.ErrIntegrity) {
		t.Fatalf("want ErrIntegrity, got %v", err)
	}
	_, _, err = s.Put(context.Background(), "doc.txt", strings.NewReader("short"), PutOptions{ExpectedSize: 100})
	if !errors.Is(err, state.ErrIntegrity) {
		t.Fatalf("size mismatch: want ErrIntegrity, got %v", err)
	}
	rc, m, _ := s.Open("doc.txt")
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "original" || m.SHA256 != sha([]byte("original")) {
		t.Fatalf("old version damaged: %q", got)
	}
	if n := dirEntries(t, s.Dir()); len(n) != 1 {
		t.Fatalf("temp files left: %v", n)
	}
}

func TestCancelledPutCleansUp(t *testing.T) {
	s := newStore(t, 1<<20)
	ctx, cancel := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	go func() {
		pw.Write([]byte("partial"))
		cancel()
		pw.Write([]byte("more")) // unblock the reader so it notices cancellation
		pw.Close()
	}()
	if _, _, err := s.Put(ctx, "c.txt", pr, noOpts()); !errors.Is(err, context.Canceled) {
		t.Fatalf("want Canceled, got %v", err)
	}
	if n := dirEntries(t, s.Dir()); len(n) != 0 {
		t.Fatalf("left behind: %v", n)
	}
}

func TestReopenRebuildsMetadataAndRemovesTemps(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, 1024, 2, quiet)
	when := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	s.Put(context.Background(), "keep.txt", strings.NewReader("keep"), PutOptions{ExpectedSize: -1, ModTime: when})
	os.WriteFile(filepath.Join(dir, ".tmp-crashed"), []byte("half"), 0o600) // simulated crash leftover
	os.WriteFile(filepath.Join(dir, "bad name!"), []byte("x"), 0o600)       // not a valid name

	s2, err := Open(dir, 1024, 2, quiet)
	if err != nil {
		t.Fatal(err)
	}
	list := s2.List()
	if len(list) != 1 || list[0].Name != "keep.txt" || list[0].SHA256 != sha([]byte("keep")) || !list[0].ModTime.Equal(when) {
		t.Fatalf("rebuilt %+v", list)
	}
	if _, err := os.Stat(filepath.Join(dir, ".tmp-crashed")); !os.IsNotExist(err) {
		t.Fatal("temp file not cleaned")
	}
}

// The core concurrency invariant: while writers repeatedly replace a file
// with different contents, every reader must get bytes whose hash equals the
// metadata it was given. A partial or mixed read would break the equality.
// Run under -race.
func TestConcurrentReadersNeverSeePartialWrites(t *testing.T) {
	s := newStore(t, 1<<20)
	versions := [][]byte{bytes.Repeat([]byte("A"), 300_000), bytes.Repeat([]byte("B"), 700_000)}
	s.Put(context.Background(), "hot.bin", bytes.NewReader(versions[0]), noOpts())

	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	var wg sync.WaitGroup
	for w := 0; w < 3; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; ctx.Err() == nil; i++ {
				if _, _, err := s.Put(context.Background(), "hot.bin", bytes.NewReader(versions[(i+w)%2]), noOpts()); err != nil {
					t.Errorf("put: %v", err)
					return
				}
			}
		}(w)
	}
	reads := 0
	var mu sync.Mutex
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				rc, m, err := s.Open("hot.bin")
				if err != nil {
					t.Errorf("open: %v", err)
					return
				}
				b, _ := io.ReadAll(rc)
				rc.Close()
				if sha(b) != m.SHA256 || int64(len(b)) != m.Size {
					t.Errorf("partial or mismatched read: %d bytes, meta %d", len(b), m.Size)
					return
				}
				mu.Lock()
				reads++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if reads == 0 {
		t.Fatal("no reads happened")
	}
	t.Logf("%d verified concurrent reads", reads)
}

func TestConcurrentDistinctWrites(t *testing.T) {
	s := newStore(t, 1024)
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := "f" + string(rune('a'+i%26)) + string(rune('a'+i/26))
			if _, _, err := s.Put(context.Background(), name, strings.NewReader(name), noOpts()); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if len(s.List()) != 40 {
		t.Fatalf("got %d files", len(s.List()))
	}
}

func BenchmarkPut1MiB(b *testing.B) {
	s, _ := Open(b.TempDir(), 2<<20, 4, quiet)
	data := bytes.Repeat([]byte("x"), 1<<20)
	b.SetBytes(int64(len(data)))
	for i := 0; i < b.N; i++ {
		if _, _, err := s.Put(context.Background(), "bench.bin", bytes.NewReader(data), noOpts()); err != nil {
			b.Fatal(err)
		}
	}
}
