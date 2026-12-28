package httpapi

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"p2pfs/internal/security"
)

const keyPrincipal ctxKey = 100

// Principal is the authenticated caller.
type Principal struct {
	Subject string
	Role    string
}

// PrincipalFrom returns the caller set by the auth middleware.
func PrincipalFrom(r *http.Request) (Principal, bool) {
	p, ok := r.Context().Value(keyPrincipal).(Principal)
	return p, ok
}

// need wraps h so it runs only for callers holding at least role.
// With no verifier configured (insecure dev mode) it is a pass-through.
func (a *api) need(role string, h http.HandlerFunc) http.HandlerFunc {
	if a.Auth == nil {
		return h
	}
	return func(w http.ResponseWriter, r *http.Request) {
		raw, ok := bearer(r)
		if !ok {
			unauthorised(w, r, "missing bearer token")
			return
		}
		claims, err := a.Auth.Verify(raw)
		if err != nil {
			// The precise reason goes to the log, not the response: an
			// attacker probing tokens learns nothing useful.
			loggerFrom(r).Warn("authentication failed", "err", err)
			unauthorised(w, r, "invalid bearer token")
			return
		}
		if !security.Allows(claims.Role, role) {
			loggerFrom(r).Warn("authorisation failed", "sub", claims.Subject, "role", claims.Role, "need", role)
			writeError(w, r, newAPIError(http.StatusForbidden, "forbidden", "role %q cannot perform this operation", claims.Role))
			return
		}
		ctx := context.WithValue(r.Context(), keyPrincipal, Principal{Subject: claims.Subject, Role: claims.Role})
		h(w, r.WithContext(ctx))
	}
}

func bearer(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	scheme, tok, ok := strings.Cut(h, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || tok == "" || len(tok) > 4096 {
		return "", false
	}
	return tok, true
}

func unauthorised(w http.ResponseWriter, r *http.Request, msg string) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="p2pfs", error="invalid_token"`)
	writeError(w, r, newAPIError(http.StatusUnauthorized, "unauthorised", "%s", msg))
}

// ---- rate limiting ----

// rateLimiter is a token bucket per client IP: each IP may make up to burst
// requests at once, refilled at rps per second. It bounds abuse such as
// token guessing or upload floods from a single client.
type rateLimiter struct {
	rps, burst float64
	mu         sync.Mutex
	buckets    map[string]*bucket
	now        func() time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

const maxTrackedClients = 10_000

func newRateLimiter(rps int) *rateLimiter {
	return &rateLimiter{rps: float64(rps), burst: float64(2 * rps), buckets: map[string]*bucket{}, now: time.Now}
}

func (l *rateLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= maxTrackedClients {
			l.buckets = map[string]*bucket{} // bounded memory: crude but safe reset
		}
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rps)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func (l *rateLimiter) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		if !l.allow(host) {
			w.Header().Set("Retry-After", "1")
			writeError(w, r, newAPIError(http.StatusTooManyRequests, "rate_limited", "too many requests"))
			return
		}
		next.ServeHTTP(w, r)
	})
}
