package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"p2pfs/internal/security"
	"p2pfs/internal/security/testpki"
	"p2pfs/internal/state"
)

func securedAPI(t *testing.T, rps int) (http.Handler, func(role string) string) {
	key, pubPath := testpki.JWTKeys(t, t.TempDir())
	pub, _ := security.LoadPublicKey(pubPath)
	v := &security.Verifier{Key: pub, Issuer: "iss", Audience: "aud", MaxTTL: time.Hour}
	h := NewRouter(Deps{
		NodeID: "node1", Started: time.Now(), Registry: state.NewRegistry("node1", nil),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Auth: v, RateLimitRPS: rps,
	})
	mint := func(role string) string {
		tok, _ := security.Sign(key, "iss", "aud", "tester", role, 10*time.Minute, time.Now())
		return tok
	}
	return h, mint
}

func call(h http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestAuthMatrix(t *testing.T) {
	h, mint := securedAPI(t, 0)
	reader, writer := mint(security.RoleReader), mint(security.RoleWriter)
	statusBody := `{"status":"draining"}`

	cases := []struct {
		name, method, path, token, body string
		want                            int
	}{
		{"health needs no token", "GET", "/healthz", "", "", 200},
		{"no token", "GET", "/v1/node", "", "", 401},
		{"garbage token", "GET", "/v1/node", "abc.def.ghi", "", 401},
		{"reader can read", "GET", "/v1/node", reader, "", 200},
		{"reader cannot write", "POST", "/v1/node/status", reader, statusBody, 403},
		{"writer can write", "POST", "/v1/node/status", writer, statusBody, 200},
		{"writer can read", "GET", "/v1/peers", writer, "", 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := call(h, tc.method, tc.path, tc.token, tc.body)
			if rec.Code != tc.want {
				t.Fatalf("got %d, want %d: %s", rec.Code, tc.want, rec.Body)
			}
			if tc.want == 401 && !strings.HasPrefix(rec.Header().Get("WWW-Authenticate"), "Bearer") {
				t.Fatal("401 without WWW-Authenticate")
			}
			if strings.Contains(rec.Body.String(), "signature") || strings.Contains(rec.Body.String(), "crypto") {
				t.Fatal("error body leaks verification details")
			}
		})
	}
}

func TestRateLimit(t *testing.T) {
	h, _ := securedAPI(t, 5) // burst 10
	got429 := false
	for i := 0; i < 30; i++ {
		if rec := call(h, "GET", "/healthz", "", ""); rec.Code == http.StatusTooManyRequests {
			got429 = rec.Header().Get("Retry-After") == "1"
			break
		}
	}
	if !got429 {
		t.Fatal("expected 429 with Retry-After after exceeding burst")
	}
}
