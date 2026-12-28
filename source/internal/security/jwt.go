package security

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Roles. Permissions are cumulative: writer can do everything reader can.
const (
	RoleReader = "reader"
	RoleWriter = "writer"
)

var roleRank = map[string]int{RoleReader: 1, RoleWriter: 2}

// Allows reports whether role grants at least the required role.
func Allows(role, required string) bool {
	return roleRank[role] >= roleRank[required] && roleRank[required] > 0
}

// Claims are our token claims.
type Claims struct {
	Role string `json:"role"`
	jwt.RegisteredClaims
}

// Errors returned by Verify (deliberately coarse: enough to debug, never
// enough to help forge).
var (
	ErrNoToken      = errors.New("missing bearer token")
	ErrInvalidToken = errors.New("invalid token")
)

// Verifier validates ES256 tokens with a public key. Nodes hold only the
// public key, so a compromised node can verify tokens but never mint them.
type Verifier struct {
	Key      *ecdsa.PublicKey
	Issuer   string
	Audience string
	MaxTTL   time.Duration // tokens valid for longer than this are rejected
	Leeway   time.Duration // tolerated clock skew
	Now      func() time.Time
}

// Verify checks algorithm, signature, issuer, audience, expiry, not-before,
// issued-at, lifetime and role. Every check is explicit.
func (v *Verifier) Verify(token string) (*Claims, error) {
	if token == "" {
		return nil, ErrNoToken
	}
	now := time.Now
	if v.Now != nil {
		now = v.Now
	}
	claims := &Claims{}
	parsed, err := jwt.ParseWithClaims(token, claims,
		func(t *jwt.Token) (any, error) { return v.Key, nil },
		// Algorithm pinning defeats "alg":"none" and the classic RS/HS
		// confusion attack where an attacker signs with HS256 using the
		// public key as the HMAC secret.
		jwt.WithValidMethods([]string{jwt.SigningMethodES256.Alg()}),
		jwt.WithIssuer(v.Issuer),
		jwt.WithAudience(v.Audience),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithLeeway(v.Leeway),
		jwt.WithTimeFunc(now),
	)
	if err != nil || !parsed.Valid {
		return nil, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}
	if claims.IssuedAt == nil {
		return nil, fmt.Errorf("%w: iat required", ErrInvalidToken)
	}
	if ttl := claims.ExpiresAt.Sub(claims.IssuedAt.Time); ttl > v.MaxTTL {
		return nil, fmt.Errorf("%w: lifetime %s exceeds %s", ErrInvalidToken, ttl, v.MaxTTL)
	}
	if _, ok := roleRank[claims.Role]; !ok {
		return nil, fmt.Errorf("%w: unknown role %q", ErrInvalidToken, claims.Role)
	}
	if claims.Subject == "" {
		return nil, fmt.Errorf("%w: sub required", ErrInvalidToken)
	}
	return claims, nil
}

// Sign issues a token (used by the operator CLI, never by nodes).
func Sign(key *ecdsa.PrivateKey, issuer, audience, subject, role string, ttl time.Duration, now time.Time) (string, error) {
	c := Claims{
		Role: role,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    issuer,
			Audience:  jwt.ClaimStrings{audience},
			Subject:   subject,
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
		},
	}
	return jwt.NewWithClaims(jwt.SigningMethodES256, c).SignedString(key)
}

// LoadPublicKey reads a PEM "PUBLIC KEY" (PKIX) ECDSA key.
func LoadPublicKey(path string) (*ecdsa.PublicKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, errors.New("no PEM block in public key file")
	}
	k, err := x509.ParsePKIXPublicKey(blk.Bytes)
	if err != nil {
		return nil, err
	}
	ek, ok := k.(*ecdsa.PublicKey)
	if !ok {
		return nil, errors.New("public key is not ECDSA")
	}
	return ek, nil
}

// LoadPrivateKey reads a PEM ECDSA private key (PKCS#8 or SEC1).
func LoadPrivateKey(path string) (*ecdsa.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, errors.New("no PEM block in private key file")
	}
	if k, err := x509.ParsePKCS8PrivateKey(blk.Bytes); err == nil {
		if ek, ok := k.(*ecdsa.PrivateKey); ok {
			return ek, nil
		}
		return nil, errors.New("private key is not ECDSA")
	}
	return x509.ParseECPrivateKey(blk.Bytes)
}
