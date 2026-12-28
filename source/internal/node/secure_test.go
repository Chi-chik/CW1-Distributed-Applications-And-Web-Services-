package node

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/credentials"

	"p2pfs/gen/peerv1"
	"p2pfs/internal/config"
	"p2pfs/internal/httpapi"
	"p2pfs/internal/ipc"
	"p2pfs/internal/rpc"
	"p2pfs/internal/security"
	"p2pfs/internal/security/testpki"
)

type securePKI struct {
	ca     *testpki.CA
	dir    string
	mint   func(role string) string
	jwtPub string
}

func newSecurePKI(t *testing.T) securePKI {
	dir := t.TempDir()
	key, pub := testpki.JWTKeys(t, dir)
	return securePKI{ca: testpki.NewCA(t, "test-ca"), dir: dir, jwtPub: pub, mint: func(role string) string {
		tok, _ := security.Sign(key, "p2pfs-dev", "p2pfs", "tester", role, 10*time.Minute, time.Now())
		return tok
	}}
}

func (p securePKI) config(t *testing.T, id string) config.Config {
	c := testConfig(t, id)
	c.Insecure = false
	c.TLSCA, c.TLSCert, c.TLSKey = p.ca.Issue(t, p.dir, id)
	c.JWTPublicKey, c.JWTIssuer, c.JWTAudience = p.jwtPub, "p2pfs-dev", "p2pfs"
	return c
}

func (p securePKI) start(t *testing.T, id string) (*Node, func()) {
	n, err := New(p.config(t, id), quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- n.Run(ctx) }()
	return n, func() { cancel(); <-done }
}

func (p securePKI) httpsClient() *http.Client {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(p.ca.PEM)
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "localhost", MinVersion: tls.VersionTLS13}}}
}

func TestSecureTwoNodeFlow(t *testing.T) {
	pki := newSecurePKI(t)
	a, stopA := pki.start(t, "node-a")
	defer stopA()
	b, stopB := pki.start(t, "node-b")
	defer stopB()
	hc := pki.httpsClient()
	defer hc.CloseIdleConnections()
	base := "https://" + a.HTTPAddr()

	do := func(method, path, token, body string) *http.Response {
		req, _ := http.NewRequest(method, base+path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return resp
	}
	status := func(r *http.Response) int { r.Body.Close(); return r.StatusCode }

	if s := status(do("GET", "/healthz", "", "")); s != 200 {
		t.Fatalf("healthz over TLS: %d", s)
	}
	if s := status(do("GET", "/v1/node", "", "")); s != 401 {
		t.Fatalf("no token: %d", s)
	}
	if s := status(do("GET", "/v1/node", pki.mint("reader"), "")); s != 200 {
		t.Fatalf("reader: %d", s)
	}
	peerBody := fmt.Sprintf(`{"id":"node-b","addrs":{"tcp":%q,"udp":%q,"grpc":%q}}`, b.TCPAddr(), b.UDPAddr(), b.GRPCAddr())
	if s := status(do("POST", "/v1/peers", pki.mint("reader"), peerBody)); s != 403 {
		t.Fatalf("reader adding peer: %d", s)
	}
	if s := status(do("POST", "/v1/peers", pki.mint("writer"), peerBody)); s != 201 {
		t.Fatalf("writer adding peer: %d", s)
	}

	// Node-to-node over mutual TLS: TCP and gRPC both verify node-b's cert.
	r := do("POST", "/v1/peers/node-b/probe", pki.mint("writer"), "")
	var probe httpapi.ProbeResult
	json.NewDecoder(r.Body).Decode(&probe)
	r.Body.Close()
	if !probe.TCP.OK || !probe.GRPC.OK || !probe.UDP.OK {
		t.Fatalf("secure probe: tcp=%+v grpc=%+v udp=%+v", probe.TCP, probe.GRPC, probe.UDP)
	}

	// Plain HTTP against the HTTPS port must not work.
	if resp, err := http.Get("http://" + a.HTTPAddr() + "/healthz"); err == nil {
		resp.Body.Close()
		if resp.StatusCode == 200 {
			t.Fatal("plaintext request served on TLS port")
		}
	}
}

func TestSecureRejectsUntrustedAndSpoofedPeers(t *testing.T) {
	pki := newSecurePKI(t)
	a, stopA := pki.start(t, "node-a")
	defer stopA()

	// A gRPC client whose certificate comes from a different CA.
	rogueDir := t.TempDir()
	rogue, _ := security.LoadMaterial(testpki.NewCA(t, "rogue").Issue(t, rogueDir, "node-b"))
	rogue.CAs = func() *x509.CertPool { p := x509.NewCertPool(); p.AppendCertsFromPEM(pki.ca.PEM); return p }()
	pool := rpc.NewPool(func(sn string) credentials.TransportCredentials { return credentials.NewTLS(rogue.ClientTLS(sn)) })
	defer pool.Close()
	cl, _ := pool.Client(a.GRPCAddr(), "node-a")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := cl.GetNodeInfo(ctx, &peerv1.GetNodeInfoRequest{}); err == nil {
		t.Fatal("gRPC accepted a client certificate from an untrusted CA")
	}

	// A legitimate node-b certificate, but the envelope claims to be node-c.
	good, _ := security.LoadMaterial(pki.ca.Issue(t, pki.dir, "node-b"))
	spoof := ipc.Envelope{V: ipc.ProtocolVersion, Type: ipc.TypePing, ID: ipc.NewID(), From: "node-c"}
	if _, err := ipc.TCPRequestTLS(ctx, a.TCPAddr(), spoof, good.ClientTLS("node-a")); err == nil {
		t.Fatal("TCP accepted a sender that does not match its certificate")
	}
	honest := ipc.Envelope{V: ipc.ProtocolVersion, Type: ipc.TypePing, ID: ipc.NewID(), From: "node-b"}
	if _, err := ipc.TCPRequestTLS(ctx, a.TCPAddr(), honest, good.ClientTLS("node-a")); err != nil {
		t.Fatalf("honest TCP sender rejected: %v", err)
	}
	// Plaintext TCP to the mutual-TLS port fails.
	if _, err := ipc.TCPRequest(ctx, a.TCPAddr(), honest); err == nil {
		t.Fatal("plaintext TCP accepted on TLS port")
	}
}

func TestNodeRefusesSomeoneElsesCertificate(t *testing.T) {
	pki := newSecurePKI(t)
	cfg := pki.config(t, "node-a")
	cfg.TLSCA, cfg.TLSCert, cfg.TLSKey = pki.ca.Issue(t, pki.dir, "node-z")
	if _, err := New(cfg, quietLogger()); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("want identity mismatch error, got %v", err)
	}
}
