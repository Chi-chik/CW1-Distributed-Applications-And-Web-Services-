package syncer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"google.golang.org/grpc"

	"p2pfs/gen/peerv1"
	"p2pfs/internal/events"
	"p2pfs/internal/state"
	"p2pfs/internal/storage"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func hexsha(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// The conflict rule must be a strict total order: for distinct versions
// exactly one is greater, whichever way round you ask.
func TestVersionOrderIsDeterministic(t *testing.T) {
	vs := []Version{
		{100, "aaaa"}, {100, "bbbb"}, {200, "0000"}, {50, "ffff"},
	}
	for _, a := range vs {
		for _, b := range vs {
			if a == b {
				if a.Greater(b) {
					t.Fatal("irreflexivity violated")
				}
				continue
			}
			if a.Greater(b) == b.Greater(a) {
				t.Fatalf("%v vs %v: not exactly one winner", a, b)
			}
		}
	}
	if !(Version{200, "0000"}).Greater(Version{100, "ffff"}) {
		t.Fatal("newer timestamp must win")
	}
	if !(Version{100, "bbbb"}).Greater(Version{100, "aaaa"}) {
		t.Fatal("tie must break on hash")
	}
}

// ---- a peer that lies ----

type fakeStream struct {
	grpc.ClientStream
	chunks []*peerv1.FileChunk
}

func (f *fakeStream) Recv() (*peerv1.FileChunk, error) {
	if len(f.chunks) == 0 {
		return nil, io.EOF
	}
	c := f.chunks[0]
	f.chunks = f.chunks[1:]
	return c, nil
}

type fakeClient struct {
	peerv1.PeerServiceClient
	chunks []*peerv1.FileChunk
}

func (f *fakeClient) FetchFile(context.Context, *peerv1.FetchFileRequest, ...grpc.CallOption) (grpc.ServerStreamingClient[peerv1.FileChunk], error) {
	return &fakeStream{chunks: f.chunks}, nil
}

func newSyncer(t *testing.T) (*Syncer, *events.Subscription) {
	st, err := storage.Open(t.TempDir(), 1<<20, 2, quiet)
	if err != nil {
		t.Fatal(err)
	}
	bus := events.New("me")
	return &Syncer{Store: st, Bus: bus, Log: quiet}, bus.Subscribe("test", 8, nil)
}

func TestFetchRejectsTamperedContent(t *testing.T) {
	s, sub := newSyncer(t)
	honest := []byte("the real content")
	listing := &peerv1.FileMetadata{Name: "doc.txt", SizeBytes: int64(len(honest)), Sha256Hex: hexsha(honest), UpdatedUnixMs: time.Now().UnixMilli()}

	cases := map[string][]*peerv1.FileChunk{
		"same size, different bytes": {{Meta: listing}, {Data: []byte("the fake content")}},
		"truncated":                  {{Meta: listing}, {Data: honest[:5]}},
		"padded":                     {{Meta: listing}, {Data: append(append([]byte{}, honest...), "extra"...)}},
		"metadata swapped":           {{Meta: &peerv1.FileMetadata{Name: "doc.txt", SizeBytes: 3, Sha256Hex: hexsha([]byte("abc"))}}, {Data: []byte("abc")}},
		"no metadata":                {{Data: honest}},
	}
	for name, chunks := range cases {
		t.Run(name, func(t *testing.T) {
			err := s.Fetch(context.Background(), &fakeClient{chunks: chunks}, "liar", listing)
			if err == nil {
				t.Fatal("tampered transfer accepted")
			}
			if len(s.Store.List()) != 0 {
				t.Fatal("tampered content became visible")
			}
			select {
			case e := <-sub.C:
				if e.Type != events.FileRejected || e.Attrs["peer"] != "liar" {
					t.Fatalf("unexpected event %+v", e)
				}
			case <-time.After(time.Second):
				t.Fatal("no file.rejected event")
			}
		})
	}
	if !errors.Is(s.Fetch(context.Background(), &fakeClient{chunks: cases["truncated"]}, "liar", listing), state.ErrIntegrity) {
		t.Fatal("want ErrIntegrity for truncated content")
	}
}

func TestFetchAcceptsHonestContentInChunks(t *testing.T) {
	s, _ := newSyncer(t)
	data := []byte("chunk-one|chunk-two|chunk-three")
	when := time.Date(2026, 3, 1, 9, 30, 0, 0, time.UTC)
	listing := &peerv1.FileMetadata{Name: "ok.txt", SizeBytes: int64(len(data)), Sha256Hex: hexsha(data), UpdatedUnixMs: when.UnixMilli()}
	chunks := []*peerv1.FileChunk{{Meta: listing}, {Data: data[:10]}, {Data: data[10:20]}, {Data: data[20:]}}
	if err := s.Fetch(context.Background(), &fakeClient{chunks: chunks}, "honest", listing); err != nil {
		t.Fatal(err)
	}
	m, err := s.Store.Stat("ok.txt")
	if err != nil || m.SHA256 != listing.Sha256Hex || !m.ModTime.Equal(when) {
		t.Fatalf("stored %+v %v", m, err)
	}
}
