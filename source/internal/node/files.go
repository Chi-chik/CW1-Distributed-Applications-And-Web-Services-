package node

import (
	"context"
	"io"

	"p2pfs/internal/state"
	"p2pfs/internal/storage"
)

func toFileMeta(m storage.Meta) state.FileMeta {
	return state.FileMeta{Name: m.Name, Size: m.Size, SHA256: m.SHA256, UpdatedAt: m.ModTime}
}

// onStoreChange runs inside the storage commit lock, so the registry is
// updated in exactly the order files are committed to disk.
func (n *Node) onStoreChange(m storage.Meta, deleted bool) {
	if deleted {
		_ = n.reg.RemoveFile(m.Name)
		return
	}
	if _, _, err := n.reg.PutFile(toFileMeta(m)); err != nil {
		n.log.Error("registry rejected committed file", "file", m.Name, "err", err)
	}
}

// PutFile stores content; the registry follows via onStoreChange.
func (n *Node) PutFile(ctx context.Context, name string, r io.Reader, size int64, sha string) (state.FileMeta, bool, error) {
	m, created, err := n.store.Put(ctx, name, r, storage.PutOptions{ExpectedSize: size, ExpectedSHA256: sha})
	if err != nil {
		return state.FileMeta{}, false, err
	}
	fm, err := n.reg.File(m.Name)
	return fm, created, err
}

// OpenFile returns content plus the metadata describing exactly those bytes.
func (n *Node) OpenFile(name string) (io.ReadCloser, state.FileMeta, error) {
	rc, m, err := n.store.Open(name)
	if err != nil {
		return nil, state.FileMeta{}, err
	}
	fm := toFileMeta(m)
	fm.Owner = n.cfg.NodeID
	return rc, fm, nil
}

// DeleteFile removes content and metadata.
func (n *Node) DeleteFile(name string) error { return n.store.Delete(name) }

// MaxFileSize is the upload limit.
func (n *Node) MaxFileSize() int64 { return n.store.MaxSize() }
