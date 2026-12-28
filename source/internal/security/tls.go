// Package security holds the node's transport security (TLS and mutual TLS)
// and authentication (JWT bearer tokens).
//
// Trust model:
//   - One private development CA signs every node certificate.
//   - A node's identity IS its certificate: CN = node ID, and the ID must
//     also appear as a DNS SAN (that's what hostname verification checks).
//   - Node-to-node traffic (gRPC, TCP) uses mutual TLS: both sides prove
//     their identity. Client-facing REST uses server-only TLS plus JWT.
//   - Verification is never disabled. There is no InsecureSkipVerify anywhere.
package security

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"regexp"
)

var nodeIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// Material is the loaded trust root plus this node's certificate.
type Material struct {
	CAs  *x509.CertPool
	Cert tls.Certificate
	ID   string // identity taken from our own certificate
}

// LoadMaterial reads PEM files. It fails if the key doesn't match the cert
// or the cert carries no usable node identity.
func LoadMaterial(caFile, certFile, keyFile string) (*Material, error) {
	caPEM, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("CA file contains no certificates")
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load cert/key: %w", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return nil, err
	}
	id, err := IdentityOf(leaf)
	if err != nil {
		return nil, err
	}
	cert.Leaf = leaf
	return &Material{CAs: pool, Cert: cert, ID: id}, nil
}

// IdentityOf extracts a node or client identity from a verified certificate:
// the CN, which must also be listed as a DNS SAN.
func IdentityOf(c *x509.Certificate) (string, error) {
	cn := c.Subject.CommonName
	if !nodeIDPattern.MatchString(cn) {
		return "", fmt.Errorf("certificate CN %q is not a valid identity", cn)
	}
	for _, d := range c.DNSNames {
		if d == cn {
			return cn, nil
		}
	}
	return "", fmt.Errorf("certificate CN %q is not among its DNS SANs", cn)
}

func base() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS13} // 1.3 only: no legacy ciphers to misconfigure
}

// ServerTLS is for client-facing REST: the server proves who it is; clients
// authenticate with JWT instead of certificates.
func (m *Material) ServerTLS() *tls.Config {
	c := base()
	c.Certificates = []tls.Certificate{m.Cert}
	return c
}

// MutualServerTLS is for node-to-node listeners: the caller must present a
// certificate signed by our CA.
func (m *Material) MutualServerTLS() *tls.Config {
	c := m.ServerTLS()
	c.ClientAuth = tls.RequireAndVerifyClientCert
	c.ClientCAs = m.CAs
	return c
}

// ClientTLS dials a peer, verifying that the server's certificate is signed
// by our CA AND is for serverName (the peer's node ID). It also presents our
// own certificate so mutual-TLS servers can identify us.
func (m *Material) ClientTLS(serverName string) *tls.Config {
	c := base()
	c.RootCAs = m.CAs
	c.ServerName = serverName
	c.Certificates = []tls.Certificate{m.Cert}
	return c
}

// PeerIdentity returns the identity from a completed TLS handshake.
func PeerIdentity(cs tls.ConnectionState) (string, error) {
	if len(cs.VerifiedChains) == 0 || len(cs.VerifiedChains[0]) == 0 {
		return "", errors.New("no verified client certificate")
	}
	return IdentityOf(cs.VerifiedChains[0][0])
}
