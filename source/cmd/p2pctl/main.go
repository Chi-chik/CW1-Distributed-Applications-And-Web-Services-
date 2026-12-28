// Command p2pctl is an operator client for exercising a node's interfaces.
//
//	p2pctl tcp-ping  -addr 127.0.0.1:7081            (TCP, mutual TLS if -tls-* given)
//	p2pctl udp-ping  -addr 127.0.0.1:7081 -attempts 3
//	p2pctl tcp-echo  -addr 127.0.0.1:7081 -msg hello
//	p2pctl info      -addr 127.0.0.1:9081            (gRPC GetNodeInfo)
//	p2pctl files     -addr 127.0.0.1:9081 -prefix "" (gRPC ListFiles)
//	p2pctl token     -role writer -ttl 15m -sub kenny (mint a JWT; needs the signing key)
//
// TLS flags (or env P2P_TLS_CA, P2P_TLS_CERT, P2P_TLS_KEY) enable mutual TLS;
// -server-name is the node ID the server's certificate must carry.
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"p2pfs/gen/peerv1"
	"p2pfs/internal/ipc"
	"p2pfs/internal/rpc"
	"p2pfs/internal/security"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]

	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	addr := fs.String("addr", "127.0.0.1:7081", "target host:port")
	from := fs.String("from", "", "sender ID in the envelope (default: certificate identity, or 'operator')")
	timeout := fs.Duration("timeout", 3*time.Second, "overall deadline")
	attempts := fs.Int("attempts", 3, "UDP attempts")
	msg := fs.String("msg", "hello", "echo payload")
	prefix := fs.String("prefix", "", "file name prefix (files)")
	ca := fs.String("tls-ca", env("P2P_TLS_CA", ""), "CA certificate (enables TLS)")
	cert := fs.String("tls-cert", env("P2P_TLS_CERT", ""), "client certificate")
	key := fs.String("tls-key", env("P2P_TLS_KEY", ""), "client private key")
	serverName := fs.String("server-name", "", "node ID expected in the server certificate (required with TLS)")
	signKey := fs.String("signing-key", env("P2P_JWT_SIGNING_KEY", "certs/jwt-signing-key.pem"), "ES256 private key (token)")
	role := fs.String("role", security.RoleReader, "token role: reader or writer")
	sub := fs.String("sub", "operator", "token subject")
	ttl := fs.Duration("ttl", 15*time.Minute, "token lifetime (max 1h)")
	iss := fs.String("iss", "p2pfs-dev", "token issuer")
	aud := fs.String("aud", "p2pfs", "token audience")
	fs.Parse(args)

	if cmd == "token" {
		os.Exit(mintToken(*signKey, *iss, *aud, *sub, *role, *ttl))
	}

	var mat *security.Material
	if *ca != "" {
		if *serverName == "" {
			fmt.Fprintln(os.Stderr, "-server-name is required with TLS (the node ID in the server certificate)")
			os.Exit(2)
		}
		var err error
		if mat, err = security.LoadMaterial(*ca, *cert, *key); err != nil {
			fmt.Fprintln(os.Stderr, "tls:", err)
			os.Exit(2)
		}
	}
	if *from == "" {
		*from = "operator"
		if mat != nil {
			*from = mat.ID // under mutual TLS the sender must equal our certificate identity
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	req := ipc.Envelope{V: ipc.ProtocolVersion, ID: ipc.NewID(), From: *from, TS: time.Now().UnixMilli()}
	var resp ipc.Envelope
	var err error
	start := time.Now()

	switch cmd {
	case "tcp-ping", "tcp-echo":
		req.Type = ipc.TypePing
		if cmd == "tcp-echo" {
			req.Type = ipc.TypeEcho
			req.Body, _ = json.Marshal(map[string]string{"msg": *msg})
		}
		var cfg *tls.Config // nil = plaintext (insecure dev mode)
		if mat != nil {
			cfg = mat.ClientTLS(*serverName)
		}
		resp, err = ipc.TCPRequestTLS(ctx, *addr, req, cfg)
	case "udp-ping":
		req.Type = ipc.TypePing
		resp, err = ipc.UDPRequest(ctx, *addr, req, *attempts)
	case "info", "files":
		os.Exit(grpcCmd(ctx, cmd, *addr, *prefix, *serverName, mat))
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s failed after %s: %v\n", cmd, time.Since(start).Round(time.Millisecond), err)
		os.Exit(1)
	}
	out, _ := json.MarshalIndent(resp, "", "  ")
	fmt.Printf("%s\n(round trip %s)\n", out, time.Since(start).Round(time.Microsecond))
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: p2pctl <tcp-ping|udp-ping|tcp-echo|info|files|token> [flags]   (-h on any command for flags)")
}

func mintToken(keyPath, iss, aud, sub, role string, ttl time.Duration) int {
	if ttl > time.Hour {
		fmt.Fprintln(os.Stderr, "ttl must be at most 1h (nodes reject longer-lived tokens)")
		return 2
	}
	k, err := security.LoadPrivateKey(keyPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "signing key:", err)
		return 1
	}
	tok, err := security.Sign(k, iss, aud, sub, role, ttl, time.Now())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(tok)
	return 0
}

func grpcCmd(ctx context.Context, cmd, addr, prefix, serverName string, mat *security.Material) int {
	var credsFor func(string) credentials.TransportCredentials
	if mat != nil {
		credsFor = func(sn string) credentials.TransportCredentials { return credentials.NewTLS(mat.ClientTLS(sn)) }
	}
	pool := rpc.NewPool(credsFor)
	defer pool.Close()
	c, err := pool.Client(addr, serverName)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var out any
	if cmd == "info" {
		out, err = c.GetNodeInfo(ctx, &peerv1.GetNodeInfoRequest{})
	} else {
		var files []*peerv1.FileMetadata
		var node string
		files, node, err = rpc.ListAllFiles(ctx, c, prefix, 20)
		out = map[string]any{"nodeId": node, "count": len(files), "files": files}
	}
	if err != nil {
		st := status.Convert(err)
		fmt.Fprintf(os.Stderr, "%s failed: code=%s msg=%q\n", cmd, st.Code(), st.Message())
		return 1
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	fmt.Println(string(b))
	return 0
}
