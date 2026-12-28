package httpapi

import (
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"p2pfs/internal/events"
	"p2pfs/internal/security"
	"p2pfs/internal/state"
)

// DefaultMaxBodyBytes bounds every JSON request body.
const DefaultMaxBodyBytes = 64 << 10 // 64 KiB: metadata only, never file content

// Deps are the collaborators the REST layer needs. The router depends on
// the state owner; it holds no state of its own.
type Deps struct {
	NodeID      string
	Started     time.Time
	Now         func() time.Time
	Registry    *state.Registry
	Peers       PeerOps     // optional: enables /v1/peers/{id}/probe and /files
	Events      *events.Bus // optional: enables GET /v1/events (SSE)
	Files       FileService // optional: enables upload/download/delete
	Diagnostics func() any  // optional: enables GET /v1/diagnostics
	// Stopping is closed when the server begins shutting down. Long-lived
	// handlers (SSE) must watch it: http.Server.Shutdown waits for handlers
	// to return but never cancels their request contexts.
	Stopping     <-chan struct{}
	Log          *slog.Logger
	MaxBodyBytes int64
	// Auth, if set, requires a valid bearer token on every route except
	// /healthz. nil means insecure development mode.
	Auth *security.Verifier
	// RateLimitRPS > 0 enables per-client-IP rate limiting.
	RateLimitRPS int
}

type api struct {
	Deps
	streams atomic.Int32 // open SSE streams on this router
}

// NewRouter builds the full REST surface.
func NewRouter(d Deps) http.Handler {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.MaxBodyBytes <= 0 {
		d.MaxBodyBytes = DefaultMaxBodyBytes
	}
	a := &api{Deps: d}

	mux := http.NewServeMux()
	R, W := security.RoleReader, security.RoleWriter

	// Health stays unauthenticated: orchestrators must be able to probe it.
	mux.Handle("GET /healthz", HealthHandler(d.NodeID, d.Started, d.Now))

	mux.HandleFunc("GET /v1/node", a.need(R, a.getNode))
	mux.HandleFunc("POST /v1/node/status", a.need(W, a.setStatus))
	mux.HandleFunc("GET /v1/state", a.need(R, a.getState))
	if d.Events != nil {
		mux.HandleFunc("GET /v1/events", a.need(R, a.streamEvents))
	}
	if d.Diagnostics != nil {
		mux.HandleFunc("GET /v1/diagnostics", a.need(R, a.diagnostics))
	}

	mux.HandleFunc("GET /v1/peers", a.need(R, a.listPeers))
	mux.HandleFunc("POST /v1/peers", a.need(W, a.addPeer))
	mux.HandleFunc("GET /v1/peers/{id}", a.need(R, a.getPeer))
	mux.HandleFunc("DELETE /v1/peers/{id}", a.need(W, a.deletePeer))
	if d.Peers != nil {
		mux.HandleFunc("POST /v1/peers/{id}/probe", a.need(W, a.probePeer))
		mux.HandleFunc("GET /v1/peers/{id}/files", a.need(R, a.remoteFiles))
	}

	mux.HandleFunc("GET /v1/files", a.need(R, a.listFiles))
	mux.HandleFunc("GET /v1/files/{name}", a.need(R, a.getFile))
	if d.Files != nil {
		mux.HandleFunc("PUT /v1/files/{name}", a.need(W, a.putFile))
		mux.HandleFunc("GET /v1/files/{name}/content", a.need(R, a.getFileContent))
		mux.HandleFunc("DELETE /v1/files/{name}", a.need(W, a.deleteFile))
	}

	var h http.Handler = jsonMuxErrors(mux)
	if d.RateLimitRPS > 0 {
		h = newRateLimiter(d.RateLimitRPS).middleware(h)
	}
	return withCommon(h, d.Log)
}

// jsonMuxErrors rewrites the mux's built-in plain-text 404 and 405 replies
// into the standard JSON error body. A catch-all "/" route would not work:
// it would match every path and hide the mux's 405 Method Not Allowed.
func jsonMuxErrors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&muxErrorWriter{ResponseWriter: w, r: r}, r)
	})
}

type muxErrorWriter struct {
	http.ResponseWriter
	r       *http.Request
	swallow bool
}

func (m *muxErrorWriter) WriteHeader(code int) {
	isPlain := m.Header().Get("Content-Type") == "text/plain; charset=utf-8"
	if isPlain && (code == http.StatusNotFound || code == http.StatusMethodNotAllowed) {
		m.swallow = true
		codeName := "not_found"
		if code == http.StatusMethodNotAllowed {
			codeName = "method_not_allowed"
		}
		writeError(m.ResponseWriter, m.r, newAPIError(code, codeName, "%s %s: %s", m.r.Method, m.r.URL.Path, http.StatusText(code)))
		return
	}
	m.ResponseWriter.WriteHeader(code)
}

func (m *muxErrorWriter) Write(b []byte) (int, error) {
	if m.swallow {
		return len(b), nil // drop the mux's plain-text body
	}
	return m.ResponseWriter.Write(b)
}

func (a *api) getNode(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.Registry.Self())
}

// StatusRequest is the body for POST /v1/node/status.
type StatusRequest struct {
	Status state.NodeStatus `json:"status"`
	Reason string           `json:"reason"`
}

func (a *api) setStatus(w http.ResponseWriter, r *http.Request) {
	var req StatusRequest
	if err := decodeJSON(w, r, &req, a.MaxBodyBytes); err != nil {
		writeError(w, r, err)
		return
	}
	self, err := a.Registry.SetStatus(req.Status, req.Reason)
	if err != nil {
		writeError(w, r, err)
		return
	}
	loggerFrom(r).Info("node status changed", "status", self.Status)
	writeJSON(w, http.StatusOK, self)
}

// Unwrap exposes the underlying writer to http.ResponseController.
func (m *muxErrorWriter) Unwrap() http.ResponseWriter { return m.ResponseWriter }
