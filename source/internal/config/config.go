// Package config parses and validates node configuration.
//
// Every setting can come from a command-line flag or an environment
// variable. Flags win over environment variables, which win over defaults.
// Environment support matters later (Week 8) when nodes run in containers.
package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Config is the complete, validated configuration for one node.
type Config struct {
	NodeID          string
	HTTPAddr        string
	TCPAddr         string
	UDPAddr         string
	GRPCAddr        string
	Peers           []PeerSpec
	DataDir         string
	ShutdownTimeout time.Duration

	// Security. Insecure=false (the default) requires every file below.
	Insecure     bool
	TLSCA        string // PEM CA bundle that signs every node certificate
	TLSCert      string // this node's certificate (CN and DNS SAN = node ID)
	TLSKey       string // this node's private key
	JWTPublicKey string // ES256 public key used to verify bearer tokens
	JWTIssuer    string
	JWTAudience  string
	RateLimitRPS int // per-client REST requests per second (0 = off)

	// Peer-to-peer. GossipInterval 0 = CW1 mode: -peer entries are permanent
	// static peers. Otherwise they are only bootstrap seeds and membership is
	// maintained by gossip.
	GossipInterval time.Duration
	PeerTTL        time.Duration // a peer with no fresh heartbeat for this long expires
	SyncInterval   time.Duration // 0 disables file synchronisation
	AdvertiseHost  string        // host other nodes use to reach us (default: node ID, or 127.0.0.1 for loopback listeners)
}

// PeerSpec is a statically configured peer (manual bootstrap).
// Flag syntax: -peer node2,grpc=127.0.0.1:9082,tcp=127.0.0.1:7082,udp=127.0.0.1:7082
type PeerSpec struct {
	ID                   string
	HTTP, TCP, UDP, GRPC string
}

// peerFlags implements flag.Value so -peer can be repeated.
type peerFlags []PeerSpec

func (p *peerFlags) String() string { return fmt.Sprint(len(*p), " peers") }

func (p *peerFlags) Set(v string) error {
	spec, err := ParsePeerSpec(v)
	if err != nil {
		return err
	}
	*p = append(*p, spec)
	return nil
}

// ParsePeerSpec parses "id,key=addr,..." where key is http, tcp, udp or grpc.
func ParsePeerSpec(v string) (PeerSpec, error) {
	parts := strings.Split(strings.TrimSpace(v), ",")
	spec := PeerSpec{ID: parts[0]}
	if !nodeIDPattern.MatchString(spec.ID) {
		return PeerSpec{}, fmt.Errorf("peer %q: invalid id", v)
	}
	for _, kv := range parts[1:] {
		k, addr, ok := strings.Cut(kv, "=")
		if !ok {
			return PeerSpec{}, fmt.Errorf("peer %q: %q is not key=addr", v, kv)
		}
		if err := ValidateHostPort(addr); err != nil {
			return PeerSpec{}, fmt.Errorf("peer %q: %w", v, err)
		}
		switch k {
		case "http":
			spec.HTTP = addr
		case "tcp":
			spec.TCP = addr
		case "udp":
			spec.UDP = addr
		case "grpc":
			spec.GRPC = addr
		default:
			return PeerSpec{}, fmt.Errorf("peer %q: unknown key %q", v, k)
		}
	}
	if spec.GRPC == "" && spec.TCP == "" && spec.UDP == "" && spec.HTTP == "" {
		return PeerSpec{}, fmt.Errorf("peer %q: no addresses", v)
	}
	return spec, nil
}

// nodeIDPattern keeps IDs short, lowercase and DNS-safe, so the same ID
// can later be used as a container hostname and a TLS certificate name.
var nodeIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// ErrHelp is returned when the user asked for -h/-help.
var ErrHelp = flag.ErrHelp

// Parse reads flags from args, falling back to getenv for defaults.
// Usage and flag errors are written to out.
func Parse(args []string, getenv func(string) string, out io.Writer) (Config, error) {
	fs := flag.NewFlagSet("node", flag.ContinueOnError)
	fs.SetOutput(out)

	env := func(key, def string) string {
		if v := getenv(key); v != "" {
			return v
		}
		return def
	}
	envDur := func(key string, def time.Duration) time.Duration {
		if v := getenv(key); v != "" {
			if d, err := time.ParseDuration(v); err == nil {
				return d
			}
		}
		return def
	}

	envInt := func(key string, def int) int {
		if v, err := strconv.Atoi(getenv(key)); err == nil {
			return v
		}
		return def
	}

	var c Config
	fs.StringVar(&c.NodeID, "id", env("NODE_ID", ""), "unique node ID, e.g. node1 (env NODE_ID)")
	fs.StringVar(&c.HTTPAddr, "http", env("NODE_HTTP_ADDR", "127.0.0.1:8081"), "REST listen address host:port (env NODE_HTTP_ADDR)")
	fs.StringVar(&c.TCPAddr, "tcp", env("NODE_TCP_ADDR", "127.0.0.1:7081"), "TCP message listen address (env NODE_TCP_ADDR)")
	fs.StringVar(&c.UDPAddr, "udp", env("NODE_UDP_ADDR", "127.0.0.1:7081"), "UDP message listen address (env NODE_UDP_ADDR)")
	fs.StringVar(&c.GRPCAddr, "grpc", env("NODE_GRPC_ADDR", "127.0.0.1:9081"), "gRPC listen address (env NODE_GRPC_ADDR)")
	fs.StringVar(&c.DataDir, "data", env("NODE_DATA_DIR", ""), "file storage directory (env NODE_DATA_DIR; default data/<id>)")
	fs.BoolVar(&c.Insecure, "insecure", getenv("NODE_INSECURE") == "true", "DEVELOPMENT ONLY: plaintext transports and no authentication (env NODE_INSECURE=true)")
	fs.StringVar(&c.TLSCA, "tls-ca", env("NODE_TLS_CA", ""), "CA certificate PEM (env NODE_TLS_CA)")
	fs.StringVar(&c.TLSCert, "tls-cert", env("NODE_TLS_CERT", ""), "node certificate PEM (env NODE_TLS_CERT)")
	fs.StringVar(&c.TLSKey, "tls-key", env("NODE_TLS_KEY", ""), "node private key PEM (env NODE_TLS_KEY)")
	fs.StringVar(&c.JWTPublicKey, "jwt-public-key", env("NODE_JWT_PUBLIC_KEY", ""), "ES256 public key PEM for bearer tokens (env NODE_JWT_PUBLIC_KEY)")
	fs.StringVar(&c.JWTIssuer, "jwt-issuer", env("NODE_JWT_ISSUER", "p2pfs-dev"), "required token issuer")
	fs.StringVar(&c.JWTAudience, "jwt-audience", env("NODE_JWT_AUDIENCE", "p2pfs"), "required token audience")
	fs.IntVar(&c.RateLimitRPS, "rate-limit", envInt("NODE_RATE_LIMIT", 50), "REST requests/second per client IP (0 disables)")
	fs.DurationVar(&c.GossipInterval, "gossip-interval", envDur("NODE_GOSSIP_INTERVAL", time.Second), "gossip period; 0 = static peers only (env NODE_GOSSIP_INTERVAL)")
	fs.DurationVar(&c.PeerTTL, "peer-ttl", envDur("NODE_PEER_TTL", 5*time.Second), "expire peers without a fresh heartbeat (env NODE_PEER_TTL)")
	fs.DurationVar(&c.SyncInterval, "sync-interval", envDur("NODE_SYNC_INTERVAL", 2*time.Second), "file sync period; 0 disables (env NODE_SYNC_INTERVAL)")
	fs.StringVar(&c.AdvertiseHost, "advertise-host", env("NODE_ADVERTISE_HOST", ""), "host peers should dial (env NODE_ADVERTISE_HOST)")
	var peers peerFlags
	fs.Var(&peers, "peer", "static peer, repeatable: id,grpc=h:p,tcp=h:p,udp=h:p (env NODE_PEERS, ';'-separated)")
	fs.DurationVar(&c.ShutdownTimeout, "shutdown-timeout", envDur("NODE_SHUTDOWN_TIMEOUT", 5*time.Second), "max time to drain on shutdown")

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() > 0 {
		return Config{}, fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	c.Peers = peers
	if c.DataDir == "" && c.NodeID != "" {
		c.DataDir = "data/" + c.NodeID
	}
	if len(c.Peers) == 0 && getenv("NODE_PEERS") != "" {
		for _, v := range strings.Split(getenv("NODE_PEERS"), ";") {
			if strings.TrimSpace(v) == "" {
				continue
			}
			spec, err := ParsePeerSpec(v)
			if err != nil {
				return Config{}, fmt.Errorf("NODE_PEERS: %w", err)
			}
			c.Peers = append(c.Peers, spec)
		}
	}
	return c, c.Validate()
}

// Validate reports every problem at once rather than stopping at the first,
// which is friendlier when someone is fixing a broken config.
func (c Config) Validate() error {
	var errs []error
	if !nodeIDPattern.MatchString(c.NodeID) {
		errs = append(errs, fmt.Errorf("invalid node id %q: want 1-32 chars of a-z, 0-9 or '-'", c.NodeID))
	}
	// A slice, not a map: map order is random and error output should be stable.
	for _, a := range [][2]string{{"http", c.HTTPAddr}, {"tcp", c.TCPAddr}, {"udp", c.UDPAddr}, {"grpc", c.GRPCAddr}} {
		if err := ValidateHostPort(a[1]); err != nil {
			errs = append(errs, fmt.Errorf("%s address: %w", a[0], err))
		}
	}
	if c.DataDir == "" {
		errs = append(errs, errors.New("data directory is required"))
	}
	seen := map[string]bool{c.NodeID: true}
	for _, p := range c.Peers {
		if seen[p.ID] {
			errs = append(errs, fmt.Errorf("peer %q is duplicated or is this node", p.ID))
		}
		seen[p.ID] = true
	}
	if !c.Insecure {
		for _, f := range [][2]string{{"tls-ca", c.TLSCA}, {"tls-cert", c.TLSCert}, {"tls-key", c.TLSKey}, {"jwt-public-key", c.JWTPublicKey}} {
			if f[1] == "" {
				errs = append(errs, fmt.Errorf("-%s is required unless -insecure is set", f[0]))
			}
		}
	}
	if c.GossipInterval < 0 || c.SyncInterval < 0 {
		errs = append(errs, errors.New("intervals must not be negative"))
	}
	if c.GossipInterval > 0 && c.PeerTTL < 3*c.GossipInterval {
		errs = append(errs, fmt.Errorf("peer-ttl %s must be at least 3x gossip-interval %s, or healthy peers will flap", c.PeerTTL, c.GossipInterval))
	}
	if c.RateLimitRPS < 0 || c.RateLimitRPS > 10_000 {
		errs = append(errs, fmt.Errorf("rate limit %d out of range [0, 10000]", c.RateLimitRPS))
	}
	if c.ShutdownTimeout <= 0 || c.ShutdownTimeout > time.Minute {
		errs = append(errs, fmt.Errorf("shutdown timeout %s out of range (0, 1m]", c.ShutdownTimeout))
	}
	return errors.Join(errs...)
}

// ValidateHostPort checks a listen or peer address of the form host:port.
// An empty host means "all interfaces". Port 0 asks the OS for a free port,
// which tests rely on.
func ValidateHostPort(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%q is not host:port: %w", addr, err)
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 0 || p > 65535 {
		return fmt.Errorf("%q has invalid port", addr)
	}
	if len(host) > 253 {
		return fmt.Errorf("%q host too long", addr)
	}
	return nil
}
