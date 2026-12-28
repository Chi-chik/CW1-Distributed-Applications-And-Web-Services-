package security

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"p2pfs/internal/security/testpki"
)

var t0 = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

func verifier(t *testing.T) (*Verifier, *ecdsa.PrivateKey) {
	key, pubPath := testpki.JWTKeys(t, t.TempDir())
	pub, err := LoadPublicKey(pubPath)
	if err != nil {
		t.Fatal(err)
	}
	return &Verifier{Key: pub, Issuer: "iss", Audience: "aud", MaxTTL: time.Hour, Leeway: 30 * time.Second,
		Now: func() time.Time { return t0 }}, key
}

func TestValidTokenAndRoles(t *testing.T) {
	v, key := verifier(t)
	tok, _ := Sign(key, "iss", "aud", "kenny", RoleWriter, 15*time.Minute, t0)
	c, err := v.Verify(tok)
	if err != nil || c.Role != RoleWriter || c.Subject != "kenny" {
		t.Fatalf("%+v %v", c, err)
	}
	if !Allows(RoleWriter, RoleReader) || Allows(RoleReader, RoleWriter) || Allows("admin", RoleReader) {
		t.Fatal("role hierarchy wrong")
	}
}

func TestTokenRejections(t *testing.T) {
	v, key := verifier(t)
	otherKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	sign := func(c jwt.Claims, k *ecdsa.PrivateKey) string {
		s, _ := jwt.NewWithClaims(jwt.SigningMethodES256, c).SignedString(k)
		return s
	}
	claims := func(mut func(*Claims)) *Claims {
		c := &Claims{Role: RoleReader, RegisteredClaims: jwt.RegisteredClaims{
			Issuer: "iss", Audience: jwt.ClaimStrings{"aud"}, Subject: "u",
			IssuedAt: jwt.NewNumericDate(t0), ExpiresAt: jwt.NewNumericDate(t0.Add(10 * time.Minute))}}
		mut(c)
		return c
	}
	good := sign(claims(func(*Claims) {}), key)
	parts := strings.Split(good, ".")

	// alg=none: header says no signature.
	none := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`)) + "." + parts[1] + "."
	// Key confusion: HS256 using the public key bytes as the HMAC secret.
	pubDER, _ := x509.MarshalPKIXPublicKey(v.Key)
	hs, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, claims(func(*Claims) {})).SignedString(pubDER)
	// Tampered payload: role upgraded, signature unchanged.
	upgraded := base64.RawURLEncoding.EncodeToString([]byte(`{"role":"writer","iss":"iss","aud":["aud"],"sub":"u","iat":1790000000,"exp":1890000000}`))

	cases := map[string]string{
		"empty":            "",
		"garbage":          "not.a.jwt",
		"alg none":         none,
		"hs256 confusion":  hs,
		"tampered payload": parts[0] + "." + upgraded + "." + parts[2],
		"wrong signer":     sign(claims(func(*Claims) {}), otherKey),
		"expired":          sign(claims(func(c *Claims) { c.ExpiresAt = jwt.NewNumericDate(t0.Add(-time.Minute)) }), key),
		"not yet valid":    sign(claims(func(c *Claims) { c.NotBefore = jwt.NewNumericDate(t0.Add(time.Hour)) }), key),
		"wrong issuer":     sign(claims(func(c *Claims) { c.Issuer = "evil" }), key),
		"wrong audience":   sign(claims(func(c *Claims) { c.Audience = jwt.ClaimStrings{"other"} }), key),
		"no expiry":        sign(claims(func(c *Claims) { c.ExpiresAt = nil }), key),
		"no iat":           sign(claims(func(c *Claims) { c.IssuedAt = nil }), key),
		"too long-lived":   sign(claims(func(c *Claims) { c.ExpiresAt = jwt.NewNumericDate(t0.Add(48 * time.Hour)) }), key),
		"unknown role":     sign(claims(func(c *Claims) { c.Role = "admin" }), key),
		"no subject":       sign(claims(func(c *Claims) { c.Subject = "" }), key),
	}
	for name, tok := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := v.Verify(tok); err == nil {
				t.Fatal("accepted")
			} else if !errors.Is(err, ErrInvalidToken) && !errors.Is(err, ErrNoToken) {
				t.Fatalf("unexpected error type: %v", err)
			}
		})
	}
}

// ---- TLS ----

type tlsFixture struct {
	server, client, rogue *Material
}

func fixture(t *testing.T) tlsFixture {
	dir := t.TempDir()
	ca := testpki.NewCA(t, "test-ca")
	s, err := LoadMaterial(ca.Issue(t, dir, "node1"))
	if err != nil {
		t.Fatal(err)
	}
	c, _ := LoadMaterial(ca.Issue(t, dir, "node2"))
	rdir := t.TempDir()
	rogue, _ := LoadMaterial(testpki.NewCA(t, "rogue-ca").Issue(t, rdir, "node2"))
	return tlsFixture{s, c, rogue}
}

// handshake runs a mutual-TLS server and returns (client error, identity
// the server saw).
func handshake(t *testing.T, server *tls.Config, client *tls.Config) (error, string) {
	ln, err := tls.Listen("tcp", "127.0.0.1:0", server)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	seen := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			seen <- ""
			return
		}
		defer c.Close()
		tc := c.(*tls.Conn)
		tc.SetDeadline(time.Now().Add(2 * time.Second))
		if tc.Handshake() != nil {
			seen <- ""
			return
		}
		id, _ := PeerIdentity(tc.ConnectionState())
		seen <- id
		tc.Write([]byte("x"))
	}()
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 2 * time.Second}, "tcp", ln.Addr().String(), client)
	if err == nil {
		// TLS 1.3: client cert rejection surfaces on first read, not in Dial.
		c.SetDeadline(time.Now().Add(2 * time.Second))
		_, err = c.Read(make([]byte, 1))
		c.Close()
	}
	return err, <-seen
}

func TestMutualTLSAcceptsTrustedPeerAndLearnsIdentity(t *testing.T) {
	f := fixture(t)
	err, id := handshake(t, f.server.MutualServerTLS(), f.client.ClientTLS("node1"))
	if err != nil || id != "node2" {
		t.Fatalf("err=%v id=%q", err, id)
	}
}

func TestMutualTLSRejections(t *testing.T) {
	f := fixture(t)
	noCert := f.client.ClientTLS("node1")
	noCert.Certificates = nil

	cases := map[string]*tls.Config{
		"client cert from untrusted CA": f.rogue.ClientTLS("node1"),
		"no client cert":                noCert,
		"wrong server name (hostname)":  f.client.ClientTLS("node9"),
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			if name == "client cert from untrusted CA" {
				cfg.RootCAs = f.server.CAs // trust the server so only the client side is wrong
			}
			if err, _ := handshake(t, f.server.MutualServerTLS(), cfg); err == nil {
				t.Fatal("handshake succeeded")
			}
		})
	}
	// Server from a rogue CA: our client must refuse it.
	if err, _ := handshake(t, f.rogue.MutualServerTLS(), f.client.ClientTLS("node2")); err == nil {
		t.Fatal("client trusted a server signed by an unknown CA")
	}
}

func TestIdentityRequiresCNInSANs(t *testing.T) {
	c := &x509.Certificate{DNSNames: []string{"localhost"}}
	c.Subject.CommonName = "node1"
	if _, err := IdentityOf(c); err == nil {
		t.Fatal("CN not in SANs should be rejected")
	}
}
