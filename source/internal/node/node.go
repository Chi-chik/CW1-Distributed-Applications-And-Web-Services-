// Package node owns the lifecycle of one peer: bind every listener up front,
// serve until the context is cancelled, then shut down within a deadline.
package node

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"p2pfs/gen/peerv1"
	"p2pfs/internal/config"
	"p2pfs/internal/events"
	"p2pfs/internal/gossip"
	"p2pfs/internal/httpapi"
	"p2pfs/internal/ipc"
	"p2pfs/internal/rpc"
	"p2pfs/internal/security"
	"p2pfs/internal/state"
	"p2pfs/internal/storage"
	"p2pfs/internal/syncer"
)

// component is anything the node starts and stops.
type component struct {
	name  string
	serve func() error // blocks; returns nil after a clean stop
	stop  func(context.Context) error
}

// Node is one running peer.
type Node struct {
	cfg     config.Config
	log     *slog.Logger
	started time.Time
	reg     *state.Registry
	mat     *security.Material // nil in insecure mode

	httpLn      net.Listener
	httpSrv     *http.Server
	httpConns   *connTracker
	tcp         *ipc.TCPServer
	udp         *ipc.UDPServer
	grpcLn      net.Listener
	grpcSrv     *grpc.Server
	pool        *rpc.Pool
	store       *storage.Store
	bus         *events.Bus
	gossip      *gossip.Engine
	syncer      *syncer.Syncer
	incarnation int64
	counts      *eventCounter
	bgCtx       context.Context // cancelled when the node stops; for background loops
	bgStop      context.CancelFunc

	components []component
}

// New binds every listener immediately. If any bind fails, the ones already
// bound are closed before returning, so a failed start leaks nothing.
func New(cfg config.Config, log *slog.Logger) (n *Node, err error) {
	var closers []func() error
	defer func() {
		if err != nil {
			for i := len(closers) - 1; i >= 0; i-- {
				_ = closers[i]()
			}
		}
	}()

	// Security material is loaded and checked before anything binds.
	var mat *security.Material
	var verifier *security.Verifier
	if cfg.Insecure {
		log.Warn("INSECURE MODE: plaintext transports and no authentication. Development use only.")
	} else {
		if mat, err = security.LoadMaterial(cfg.TLSCA, cfg.TLSCert, cfg.TLSKey); err != nil {
			return nil, fmt.Errorf("tls: %w", err)
		}
		if mat.ID != cfg.NodeID {
			return nil, fmt.Errorf("tls: certificate identity %q does not match node id %q", mat.ID, cfg.NodeID)
		}
		pub, err := security.LoadPublicKey(cfg.JWTPublicKey)
		if err != nil {
			return nil, fmt.Errorf("jwt public key: %w", err)
		}
		verifier = &security.Verifier{Key: pub, Issuer: cfg.JWTIssuer, Audience: cfg.JWTAudience,
			MaxTTL: time.Hour, Leeway: 30 * time.Second}
	}

	httpLn, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		return nil, fmt.Errorf("bind http %s: %w", cfg.HTTPAddr, err)
	}
	closers = append(closers, httpLn.Close)

	tcpLn, err := net.Listen("tcp", cfg.TCPAddr)
	if err != nil {
		return nil, fmt.Errorf("bind tcp %s: %w", cfg.TCPAddr, err)
	}
	closers = append(closers, tcpLn.Close)
	if mat != nil {
		httpLn = tls.NewListener(httpLn, mat.ServerTLS())     // REST: server TLS + JWT
		tcpLn = tls.NewListener(tcpLn, mat.MutualServerTLS()) // node-to-node: mutual TLS
	}

	udpPC, err := net.ListenPacket("udp", cfg.UDPAddr)
	if err != nil {
		return nil, fmt.Errorf("bind udp %s: %w", cfg.UDPAddr, err)
	}
	closers = append(closers, udpPC.Close)

	grpcLn, err := net.Listen("tcp", cfg.GRPCAddr)
	if err != nil {
		return nil, fmt.Errorf("bind grpc %s: %w", cfg.GRPCAddr, err)
	}
	closers = append(closers, grpcLn.Close)

	n = &Node{cfg: cfg, log: log, started: time.Now(), httpLn: httpLn, grpcLn: grpcLn, mat: mat}
	n.reg = state.NewRegistry(cfg.NodeID, time.Now)

	n.store, err = storage.Open(cfg.DataDir, state.MaxFileSize, 8, log.With("component", "storage"))
	if err != nil {
		return nil, err
	}
	// Load what's already on disk *before* wiring events: restarting
	// shouldn't announce every existing file as new.
	for _, m := range n.store.List() {
		if _, _, err := n.reg.PutFile(toFileMeta(m)); err != nil {
			return nil, fmt.Errorf("load %s: %w", m.Name, err)
		}
	}
	n.store.OnChange = n.onStoreChange

	n.bus = events.New(cfg.NodeID)
	n.reg.SetPublisher(n.bus)
	n.counts = &eventCounter{byType: map[events.Type]uint64{}}
	n.bgCtx, n.bgStop = context.WithCancel(context.Background())
	if mat != nil {
		n.pool = rpc.NewPool(func(serverName string) credentials.TransportCredentials {
			return credentials.NewTLS(mat.ClientTLS(serverName))
		})
	} else {
		n.pool = rpc.NewPool(nil)
	}

	// CW1 mode (no gossip): configured peers are permanent static peers.
	// With gossip they are only seeds; membership comes from gossip.
	staticPeers := cfg.Peers
	if cfg.GossipInterval > 0 {
		staticPeers = nil
	}
	for _, ps := range staticPeers {
		if _, err := n.reg.AddPeer(state.Peer{ID: ps.ID, Source: "static",
			Addrs: state.Addresses{HTTP: ps.HTTP, TCP: ps.TCP, UDP: ps.UDP, GRPC: ps.GRPC}}); err != nil {
			return nil, fmt.Errorf("static peer %s: %w", ps.ID, err)
		}
	}

	stopping := make(chan struct{})
	n.httpSrv = &http.Server{
		Handler: httpapi.NewRouter(httpapi.Deps{
			NodeID: cfg.NodeID, Started: n.started, Now: time.Now, Registry: n.reg, Peers: n, Events: n.bus, Files: n, Diagnostics: n.Diagnostics, Stopping: stopping, Log: log,
			Auth: verifier, RateLimitRPS: cfg.RateLimitRPS,
		}),
		ReadHeaderTimeout: 5 * time.Second, // slowloris protection
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	n.httpConns = newConnTracker()
	n.httpSrv.ConnState = n.httpConns.hook
	n.httpSrv.RegisterOnShutdown(func() { close(stopping) })
	n.tcp = ipc.NewTCPServer(tcpLn, cfg.NodeID, n.handleTCP, log.With("transport", "tcp"))
	n.tcp.Identify = security.PeerIdentity
	n.udp = ipc.NewUDPServer(udpPC, cfg.NodeID, n.handleUDP, log.With("transport", "udp"))
	var grpcOpts []grpc.ServerOption
	if mat != nil {
		grpcOpts = append(grpcOpts, grpc.Creds(credentials.NewTLS(mat.MutualServerTLS())))
	}
	n.grpcSrv = rpc.NewGRPCServer(log.With("transport", "grpc"), grpcOpts...)
	n.incarnation = time.Now().UnixNano()
	n.initP2P(cfg, log)
	rpcSrv := &rpc.Server{Reg: n.reg, Started: n.started, Open: n.OpenFile}
	if n.gossip != nil {
		rpcSrv.OnGossip = n.gossip.Handle
	}
	peerv1.RegisterPeerServiceServer(n.grpcSrv, rpcSrv)

	// Subscribers are listed first so they are stopped last: events
	// published while the transports shut down still get logged.
	audit := n.bus.Subscribe("audit-log", 256, nil)
	counter := n.bus.Subscribe("diagnostics", 256, nil)
	n.components = []component{
		{"audit-subscriber", func() error { audit.Run(n.bgCtx, n.logEvent); return nil }, closeSub(audit)},
		{"counter-subscriber", func() error { counter.Run(n.bgCtx, n.counts.add); return nil }, closeSub(counter)},
		{"http", func() error {
			if err := n.httpSrv.Serve(httpLn); !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		}, n.stopHTTP},
		{"tcp", n.tcp.Serve, n.tcp.Shutdown},
		{"udp", n.udp.Serve, n.udp.Shutdown},
		{"grpc", func() error { return n.grpcSrv.Serve(grpcLn) }, n.stopGRPC},
	}
	// Background loops go last so they stop first, before the servers
	// they talk through.
	n.components = append(n.components, n.p2pComponents()...)
	return n, nil
}

// Registry exposes the state owner (used by tests and later components).
func (n *Node) Registry() *state.Registry { return n.reg }

// HTTPAddr, TCPAddr and UDPAddr are the actual bound addresses.
func (n *Node) HTTPAddr() string { return n.httpLn.Addr().String() }
func (n *Node) TCPAddr() string  { return n.tcp.Addr() }
func (n *Node) UDPAddr() string  { return n.udp.Addr() }
func (n *Node) GRPCAddr() string { return n.grpcLn.Addr().String() }

// stopHTTP drains in-flight requests. If the window expires it force-closes
// every connection. That is only an error if a request was still being
// served: connections that were idle or had not yet sent a request (net/http
// treats those as busy for 5 s) lose nothing when closed. See connTracker.
func (n *Node) stopHTTP(ctx context.Context) error {
	err := n.httpSrv.Shutdown(ctx)
	if err == nil {
		return nil
	}
	active := n.httpConns.active()
	_ = n.httpSrv.Close()
	if active > 0 {
		return fmt.Errorf("http forced close with %d request(s) in flight: %w", active, err)
	}
	n.log.Debug("http shutdown window expired with no request in flight; closed idle connections")
	return nil
}

// stopGRPC drains in-flight RPCs, but if that takes longer than the
// shutdown window it forces connections closed rather than hanging.
func (n *Node) stopGRPC(ctx context.Context) error {
	done := make(chan struct{})
	go func() { n.grpcSrv.GracefulStop(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		n.grpcSrv.Stop()
		<-done
		return fmt.Errorf("grpc forced stop: %w", ctx.Err())
	}
}

// Run serves every component until ctx is cancelled or one fails. Either way,
// all components are stopped in reverse start order within ShutdownTimeout.
func (n *Node) Run(ctx context.Context) error {
	errCh := make(chan error, len(n.components))
	var wg sync.WaitGroup
	for _, c := range n.components {
		wg.Add(1)
		go func(c component) {
			defer wg.Done()
			if err := c.serve(); err != nil {
				errCh <- fmt.Errorf("%s: %w", c.name, err)
			}
		}(c)
	}
	n.log.Info("node started", "id", n.cfg.NodeID,
		"http", n.HTTPAddr(), "tcp", n.TCPAddr(), "udp", n.UDPAddr(), "grpc", n.GRPCAddr(),
		"secure", n.mat != nil, "staticPeers", len(n.cfg.Peers), "dataDir", n.cfg.DataDir, "files", len(n.store.List()))

	var runErr error
	select {
	case <-ctx.Done():
		n.log.Info("shutdown requested")
	case runErr = <-errCh:
		n.log.Error("component failed; shutting down", "err", runErr)
	}

	// Fresh context: the parent is already cancelled, but draining
	// in-flight work deserves its own bounded window.
	sctx, cancel := context.WithTimeout(context.Background(), n.cfg.ShutdownTimeout)
	defer cancel()
	for i := len(n.components) - 1; i >= 0; i-- {
		c := n.components[i]
		if err := c.stop(sctx); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("stop %s: %w", c.name, err))
		}
	}
	n.bgStop()
	wg.Wait() // every serve goroutine has returned: nothing left running
	n.bus.Close()
	if err := n.pool.Close(); err != nil {
		runErr = errors.Join(runErr, fmt.Errorf("close rpc pool: %w", err))
	}
	n.log.Info("node stopped", "id", n.cfg.NodeID)
	return runErr
}
