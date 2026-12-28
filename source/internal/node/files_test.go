package node

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"p2pfs/internal/state"
)

func put(t *testing.T, url string, body []byte, hdr map[string]string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPut, url, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/octet-stream")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp
}

func hexsha(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func TestUploadDownloadAndFailures(t *testing.T) {
	cfg := testConfig(t, "node-a")
	n, err := New(cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- n.Run(ctx) }()
	base := "http://" + n.HTTPAddr() + "/v1/files/"
	data := []byte("synthetic test content")

	if r := put(t, base+"doc.txt", data, map[string]string{"X-Content-SHA256": hexsha(data)}); r.StatusCode != http.StatusCreated {
		t.Fatalf("upload: %d", r.StatusCode)
	}
	resp, _ := http.Get(base + "doc.txt/content")
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Equal(got, data) || resp.Header.Get("X-Content-SHA256") != hexsha(data) {
		t.Fatal("download mismatch")
	}

	cases := []struct {
		name, file string
		body       []byte
		hdr        map[string]string
		want       int
	}{
		{"hash mismatch", "x.txt", data, map[string]string{"X-Content-SHA256": hexsha([]byte("other"))}, 422},
		{"oversize", "big.bin", make([]byte, state.MaxFileSize+1), nil, 413},
		{"bad name", "bad%20name", data, nil, 422},
		{"wrong media type", "y.txt", data, map[string]string{"Content-Type": "text/plain"}, 415},
	}
	for _, tc := range cases {
		if r := put(t, base+tc.file, tc.body, tc.hdr); r.StatusCode != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, r.StatusCode, tc.want)
		}
	}
	if len(n.store.List()) != 1 {
		t.Fatalf("failed uploads left files: %+v", n.store.List())
	}

	cancel()
	<-done

	// Restart on the same directory: the file survives and is re-hashed.
	n2, err := New(cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		c, cl := context.WithCancel(context.Background())
		go n2.Run(c)
		time.Sleep(20 * time.Millisecond)
		cl()
	}()
	if f, err := n2.Registry().File("doc.txt"); err != nil || f.SHA256 != hexsha(data) {
		t.Fatalf("after restart: %+v %v", f, err)
	}
}

// Registry metadata must always describe what is actually on disk, even
// when many uploads race on one name.
func TestConcurrentUploadsKeepRegistryAndDiskConsistent(t *testing.T) {
	n, stop := startNode(t, "node-a")
	defer stop()
	url := "http://" + n.HTTPAddr() + "/v1/files/race.bin"
	versions := [][]byte{bytes.Repeat([]byte("A"), 50_000), bytes.Repeat([]byte("B"), 90_000)}

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) { defer wg.Done(); put(t, url, versions[i%2], nil) }(i)
	}
	wg.Wait()
	// Well-behaved clients release idle connections; otherwise a spare
	// connection that never carried a request delays server shutdown.
	http.DefaultClient.CloseIdleConnections()

	reg, _ := n.Registry().File("race.bin")
	rc, disk, _ := n.store.Open("race.bin")
	b, _ := io.ReadAll(rc)
	rc.Close()
	if reg.SHA256 != disk.SHA256 || hexsha(b) != reg.SHA256 {
		t.Fatalf("registry %s, store %s, bytes %s", reg.SHA256[:8], disk.SHA256[:8], hexsha(b)[:8])
	}
}
