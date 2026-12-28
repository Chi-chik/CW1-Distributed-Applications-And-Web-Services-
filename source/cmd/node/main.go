// Command node starts one peer of the distributed file sharing service.
//
//	go run ./cmd/node -id node1 -http 127.0.0.1:8081
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"p2pfs/internal/config"
	"p2pfs/internal/node"
)

// Exit codes: 0 clean stop, 1 runtime/startup failure, 2 bad configuration.
func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck())
	}
	os.Exit(run())
}

// healthcheck is for container HEALTHCHECK: the runtime image has no shell or
// curl, so the binary checks itself. It reads the same env as the node.
func healthcheck() int {
	addr := os.Getenv("NODE_HTTP_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8081"
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		return 1
	}
	c := http.Client{Timeout: 2 * time.Second}
	url := "http://127.0.0.1:" + port + "/healthz"
	if os.Getenv("NODE_INSECURE") != "true" {
		// Secure mode: HTTPS, verified against our CA. The node cert carries
		// DNS:localhost and IP:127.0.0.1 precisely so this check can verify it.
		caPEM, err := os.ReadFile(os.Getenv("NODE_TLS_CA"))
		if err != nil {
			fmt.Fprintln(os.Stderr, "healthcheck: CA:", err)
			return 1
		}
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM(caPEM)
		c.Transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13}}
		url = "https://127.0.0.1:" + port + "/healthz"
	}
	resp, err := c.Get(url)
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "healthcheck: status", resp.StatusCode)
		return 1
	}
	return 0
}

func run() int {
	cfg, err := config.Parse(os.Args[1:], os.Getenv, os.Stderr)
	if errors.Is(err, config.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "configuration error:\n%v\n", err)
		return 2
	}

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil)).With("node", cfg.NodeID)

	n, err := node.New(cfg, log)
	if err != nil {
		log.Error("startup failed", "err", err)
		return 1
	}

	// SIGINT (Ctrl+C) and SIGTERM (docker stop) both trigger graceful shutdown.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := n.Run(ctx); err != nil {
		log.Error("node failed", "err", err)
		return 1
	}
	return 0
}
