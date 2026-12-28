# Week 8: packaging nodes as isolated components (Docker and Compose)

## What was built

- `Dockerfile`: a multi-stage build. The Go toolchain compiles a static binary, and only the binary ships, in `distroless/static` as a non-root user.
- `compose.yaml`: three nodes on a private bridge network, each with its own identity, named volume and host port, all configured through environment variables.
- `node healthcheck`: the binary checks its own `/healthz`, because the runtime image has no shell or curl.

```
docker compose up -d --build
docker compose ps                                   # wait for (healthy)
curl -s -X POST localhost:8081/v1/peers/node2/probe # node1 -> node2 across the container network
docker compose exec node3 p2pctl info -addr node1:9090
docker compose down -v
```

## Deployment

```
host (127.0.0.1 only)          compose network "p2p" (bridge, private)
  :8081 ───────────────►  node1  :8080 REST  :7070 tcp+udp  :9090 gRPC   [vol node1-data:/data]
  :8082 ───────────────►  node2  (same ports: separate network namespace) [vol node2-data:/data]
  :8083 ───────────────►  node3                                           [vol node3-data:/data]
                          peers reach each other by service name: node2:9090, node3:7070 …
```

Evidence: `docs/evidence/week08-compose.txt`. **Honest note:** this environment couldn't pull the `golang` or `distroless` base images, so the evidence used an image built `FROM scratch` with the same static binary, user, volume and healthcheck as the Dockerfile's final stage. `compose.yaml` ran unchanged. Run `docker compose up --build` on your machine to exercise the real Dockerfile.

## Decisions worth understanding

**Multi-stage build.** The build stage has the compiler, module cache and source (about 800 MB). The final image has a ~9 MB binary on a ~2 MB base. There's less to download, and more importantly far less to attack: no shell, no package manager, no compiler. `CGO_ENABLED=0` makes the binary fully static, so it runs on an image with no libc.

**Layer caching order.** `go.mod`/`go.sum` are copied and `go mod download` runs *before* the source is copied. Editing a `.go` file then reuses the cached dependency layer, so rebuilds take seconds rather than minutes.

**Same ports in every container.** Each container has its own network namespace, so all three listen on 8080/7070/9090 without colliding. Only the *host* mappings differ (8081/8082/8083). Inside the network, peers use DNS names (`node2:9090`) that Compose provides automatically.

**Host ports bound to `127.0.0.1`.** `"127.0.0.1:8081:8080"` rather than `"8081:8080"`. The default binds every interface, which on a laptop on café Wi-Fi exposes the API to the room. The brief says services must not be exposed publicly, and this is how you guarantee it. Note too that Docker's port publishing bypasses `ufw` on Linux.

**Least privilege, layered:**

| Control | Where | Effect |
|---|---|---|
| `USER 65532` | Dockerfile | Not root inside the container |
| `read_only: true` | compose | Root filesystem immutable; only `/data` is writable |
| `cap_drop: [ALL]` | compose | No Linux capabilities (we don't need ports < 1024) |
| `no-new-privileges` | compose | setuid binaries can't escalate |

Evidence shows `65532:65532 readonly=true capdrop=[ALL]`.

**The volume ownership trap.** A named volume starts empty and owned by root, so the non-root process would fail to write `/data`. Docker copies the image's directory *ownership* into a new named volume, so the Dockerfile creates `/data` owned by 65532 (`COPY --chown`). Gotcha: a *bind mount* (`./data:/data`) doesn't get this treatment and needs `chown` on the host.

**Data lifecycle is documented, not accidental.** `docker compose down` keeps volumes, so data survives (proven: `keep.txt` survived `restart`). `down -v` deletes them. Each node's storage is isolated in its own volume.

**Graceful stop.** `docker stop` sends SIGTERM and waits `stop_grace_period` (10 s) before SIGKILL. That's set above the node's 5 s shutdown timeout, so draining always finishes. The evidence shows node3 logging 'node stopped' and exiting 0.

**Healthchecks.** `HEALTHCHECK` lets `docker compose ps` show `(healthy)`, and `restart: unless-stopped` brings crashed nodes back. Liveness here means 'the HTTP server answers'. It doesn't prove peers are reachable, which is deliberate: a health check that depends on *other* nodes can cascade one failure into restarts everywhere.

## Learning to keep

1. Build images in stages and ship only the artefact.
2. Order Dockerfile layers from least to most frequently changed.
3. Run as non-root, read-only and capability-free by default, then add back only what's needed.
4. Bind published ports to loopback unless you mean to expose them.
5. Health checks should test the component, not its dependencies.
