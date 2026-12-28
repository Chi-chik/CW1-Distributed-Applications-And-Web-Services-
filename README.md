# 100872005 — 6CC545 CW2: secure peer-to-peer file sharing

Three independently configured Go nodes. After bootstrap they discover each other by gossip, accept authenticated uploads over HTTPS, replicate files over mutual TLS (SHA-256 verified before commit), resolve conflicts deterministically, and survive a peer crash and rejoin. There is no permanent coordinator.

This snapshot is the `final-cw2` source. Commands below are bash on macOS or Linux. The assessed three-node path is Docker Compose.

## Prerequisites

| Tool | Version | For |
|---|---|---|
| Go | 1.23+ (this run used 1.27) | build, test, `p2pctl` |
| Docker + Compose | v2 (tested with Compose 2.17.3) | three-node deployment |
| openssl | 3.x | `scripts/gen-certs.sh` |
| curl, sha256sum | any | demos |

```bash
go version
docker compose version
openssl version
curl --version
```

## Build and test (no Docker)

```bash
cd source
go mod download
go vet ./...
go test ./... -count=1 -timeout 90s
go test -race ./... -count=1 -timeout 180s
```

Expected: every package `ok` and no data race reported. Captured output: `docs/test-results.txt`.

## Certificate and token setup (once)

Secrets are **not** in this archive. Generate development material into `./certs` (git-ignored):

```bash
scripts/gen-certs.sh
cp .env.example .env          # Compose 2.17 requires the env file to exist
```

Creates a private CA, `node1`/`node2`/`node3` certificates (CN and DNS SAN = node ID), an operator client cert, ES256 JWT keys, and a rogue CA used only by negative tests. Never commit `certs/`. Never use these certificates outside this closed teaching environment.

Mint tokens (15 minutes, maximum 1 hour):

```bash
READER=$(go -C source run ./cmd/p2pctl token -signing-key ../certs/jwt-signing-key.pem -role reader)
WRITER=$(go -C source run ./cmd/p2pctl token -signing-key ../certs/jwt-signing-key.pem -role writer)
```

`reader` can GET everything except `/healthz` (which needs no token). `writer` can also upload, delete, and change peers or status.

## Start three nodes (Docker Compose)

```bash
scripts/gen-certs.sh          # once
cp .env.example .env          # once
docker compose up -d --build
docker compose ps             # wait until all three show (healthy)
```

| Node | Host (loopback only) | Inside the Compose network |
|---|---|---|
| node1 | `https://localhost:8081` | REST `:8080`, TCP+UDP `:7070`, gRPC `:9090` |
| node2 | `https://localhost:8082` | same ports, own identity and volume |
| node3 | `https://localhost:8083` | same |

Identity, ports, storage and peers are environment variables in `compose.yaml`. The image is identical for every node. Host ports bind `127.0.0.1` only.

Authenticated check:

```bash
curl --cacert certs/ca.pem -H "Authorization: Bearer $READER" https://localhost:8081/v1/peers
printf 'hello' | curl --cacert certs/ca.pem -H "Authorization: Bearer $WRITER" \
  -H 'Content-Type: application/octet-stream' -X PUT --data-binary @- \
  https://localhost:8081/v1/files/hello.txt
curl --cacert certs/ca.pem -H "Authorization: Bearer $READER" https://localhost:8083/v1/files
```

Expected: the upload returns `201` (or `200` on replace) with a `sha256` field. Within a few seconds node3 lists the same name and hash.

Full scripted flow (discovery, transfer, conflict, stop/restart node3, rejections):

```bash
scripts/demo-cw2.sh
```

## Negative cases

```bash
# no token -> 401
curl -s -o /dev/null -w '%{http_code}\n' --cacert certs/ca.pem -X PUT --data-binary x \
  -H 'Content-Type: application/octet-stream' https://localhost:8081/v1/files/x.txt

# reader cannot write -> 403
curl -s -o /dev/null -w '%{http_code}\n' --cacert certs/ca.pem -H "Authorization: Bearer $READER" \
  -X PUT --data-binary x -H 'Content-Type: application/octet-stream' https://localhost:8081/v1/files/x.txt

# untrusted certificate: omit --cacert, or point at certs/rogue-ca.pem
curl -s -o /dev/null -w '%{http_code}\n' https://localhost:8081/healthz
# Expected: curl exit 60 (certificate verify failed). Verification is never disabled.
```

## Stop and cleanup

```bash
docker compose down          # stop; named volumes keep /data
docker compose down -v       # stop and delete node data
rm -rf certs
```

Exit codes of the node binary: `0` clean, `1` runtime/startup failure, `2` bad configuration. Compose `stop_grace_period` is 10 s, longer than `NODE_SHUTDOWN_TIMEOUT` (5 s), so drain can finish.

## Run without Docker (optional local two-node)

Generate certs first. From `source/`:

```bash
go run ./cmd/node -id node1 -http 127.0.0.1:8081 -tcp 127.0.0.1:7081 -udp 127.0.0.1:7081 -grpc 127.0.0.1:9081 \
  -tls-ca ../certs/ca.pem -tls-cert ../certs/node1.pem -tls-key ../certs/node1-key.pem \
  -jwt-public-key ../certs/jwt-public.pem

go run ./cmd/node -id node2 -http 127.0.0.1:8082 -tcp 127.0.0.1:7082 -udp 127.0.0.1:7082 -grpc 127.0.0.1:9082 \
  -tls-ca ../certs/ca.pem -tls-cert ../certs/node2.pem -tls-key ../certs/node2-key.pem \
  -jwt-public-key ../certs/jwt-public.pem \
  -peer node1,grpc=127.0.0.1:9081
```

The CW1 plaintext regression (`-insecure`, static peers) is `scripts/demo-cw1.sh`. Stop Compose first: both demos use host ports 8081/8082.

## Configuration

Every flag has an environment variable. `go run ./cmd/node -h` lists them.

| Env | Default | Meaning |
|---|---|---|
| `NODE_ID` | required | DNS-safe identity; must match the certificate CN/SAN |
| `NODE_HTTP_ADDR` / `TCP` / `UDP` / `GRPC` | `127.0.0.1:8081` / `7081` / `7081` / `9081` | listen addresses |
| `NODE_DATA_DIR` | `data/<id>` | file storage |
| `NODE_PEERS` | — | seeds, `;`-separated: `node2,grpc=node2:9090,tcp=...` |
| `NODE_TLS_CA`, `NODE_TLS_CERT`, `NODE_TLS_KEY` | required unless insecure | PEM files |
| `NODE_JWT_PUBLIC_KEY` | required unless insecure | ES256 public key |
| `NODE_JWT_ISSUER` / `AUDIENCE` | `p2pfs-dev` / `p2pfs` | required claims |
| `NODE_GOSSIP_INTERVAL` | `1s` | `0` = CW1 static peers |
| `NODE_PEER_TTL` | `5s` | expiry without a fresh heartbeat (≥ 3× gossip interval) |
| `NODE_SYNC_INTERVAL` | `2s` | `0` disables sync |
| `NODE_RATE_LIMIT` | `50` | REST requests per second per client IP |
| `NODE_SHUTDOWN_TIMEOUT` | `5s` | drain window |
| `NODE_INSECURE` | false | development only: plaintext, no auth |

Copy `.env.example` to `.env` for optional Compose overrides. Do not put keys in `.env`.

## Repository map

```
README.md                 this file
repository.txt            repository URL + final-cw2 hash/tag
source/                   complete Go module and tests
Dockerfile                multi-stage, non-root, static binary
compose.yaml              three isolated nodes, external config
.env.example              optional Compose overrides (no secrets)
scripts/                  gen-certs.sh, demo-cw1.sh, demo-cw2.sh, package-cw2.sh
cw2-report.pdf            technical report (~2,000 words)
implementation-log.md     Weeks 6-10, integration
evidence/week06 .. week10 weekly checkpoint notes + captured output
evidence/final-acceptance discovery, transfer, recovery, CW1 regression
docs/architecture.png     component diagram
docs/api-and-protocols.md contracts, limits, sync rule
docs/threat-model.md      assets, STRIDE, residual risk
docs/test-results.txt     captured go test / race output
```

## Packaging the submission

```bash
scripts/package-cw2.sh            # packages the final-cw2 tag
scripts/package-cw2.sh <ref>      # or any other tag or commit, for a dry run
```

The script exports the tag with `git archive` (so the zip matches the tag exactly and contains no `.git`, `.env`, certificates or build output), writes `repository.txt` with the resolved commit hash, checks the required files, secrets and personal paths, and writes `../100872005_6CC545_CW2.zip` with its SHA-256.

## Known limitations

Last-writer-wins discards the losing edit. Deletes do not propagate (no tombstones). Tokens cannot be revoked before expiry. Certificates are 30-day development certs. Gossip trusts third-party records from authenticated peers. Rate limiting is per node and per IP. UDP is unauthenticated and never changes state. See `docs/threat-model.md`.
