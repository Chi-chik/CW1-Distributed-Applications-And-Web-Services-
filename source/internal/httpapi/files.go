package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strconv"

	"p2pfs/internal/state"
)

// FileService stores and serves file content. The node implements it by
// combining storage (bytes on disk) and the registry (queryable metadata).
type FileService interface {
	PutFile(ctx context.Context, name string, r io.Reader, expectedSize int64, expectedSHA string) (state.FileMeta, bool, error)
	OpenFile(name string) (io.ReadCloser, state.FileMeta, error)
	DeleteFile(name string) error
	MaxFileSize() int64
}

var sha256Header = regexp.MustCompile(`^[0-9a-f]{64}$`)

// putFile: PUT /v1/files/{name}, body is the raw bytes.
// PUT, not POST: the client names the resource and repeating the same
// upload leaves the same result (idempotent).
// Optional X-Content-SHA256 makes the server verify end-to-end integrity.
func (a *api) putFile(w http.ResponseWriter, r *http.Request) {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt != "application/octet-stream" {
		writeError(w, r, newAPIError(http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/octet-stream"))
		return
	}
	expectedSHA := r.Header.Get("X-Content-SHA256")
	if expectedSHA != "" && !sha256Header.MatchString(expectedSHA) {
		writeError(w, r, newAPIError(http.StatusBadRequest, "invalid_header", "X-Content-SHA256 must be 64 lowercase hex characters"))
		return
	}
	max := a.Files.MaxFileSize()
	if r.ContentLength > max {
		// Reject before reading a byte when the client declares the size.
		writeError(w, r, newAPIError(http.StatusRequestEntityTooLarge, "body_too_large", "file exceeds %d bytes", max))
		return
	}
	body := http.MaxBytesReader(w, r.Body, max+1) // storage enforces the exact limit
	meta, created, err := a.Files.PutFile(r.Context(), r.PathValue("name"), body, r.ContentLength, expectedSHA)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) || errors.Is(err, state.ErrTooLarge) {
			err = newAPIError(http.StatusRequestEntityTooLarge, "body_too_large", "file exceeds %d bytes", max)
		}
		writeError(w, r, err)
		return
	}
	code := http.StatusOK
	if created {
		code = http.StatusCreated
		w.Header().Set("Location", "/v1/files/"+meta.Name)
	}
	loggerFrom(r).Info("file stored", "file", meta.Name, "size", meta.Size, "sha256", meta.SHA256)
	writeJSON(w, code, meta)
}

// getFileContent: GET /v1/files/{name}/content streams the bytes. The hash
// travels in X-Content-SHA256 and as a strong ETag so clients can verify.
func (a *api) getFileContent(w http.ResponseWriter, r *http.Request) {
	rc, meta, err := a.Files.OpenFile(r.PathValue("name"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	defer rc.Close()
	etag := `"` + meta.SHA256 + `"`
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.FormatInt(meta.Size, 10))
	h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, meta.Name))
	h.Set("X-Content-SHA256", meta.SHA256)
	h.Set("ETag", etag)
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, rc); err != nil {
		loggerFrom(r).Warn("download interrupted", "file", meta.Name, "err", err)
	}
}

func (a *api) deleteFile(w http.ResponseWriter, r *http.Request) {
	if err := a.Files.DeleteFile(r.PathValue("name")); err != nil {
		writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
