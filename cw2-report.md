# CW2 Technical Report

**Module:** 6CC545 Distributed Applications and Web Services  
**Student number:** 100872005  
**Assessment:** CW2 — Secure Peer-to-Peer Distributed File Sharing Service  
**Tag:** `final-cw2` (commit hash in `repository.txt`)

## 1. Executive summary and evolution from CW1

CW2 takes the submitted CW1 two-node foundation — lifecycle, REST, a single-owner registry, framed TCP/UDP and gRPC metadata — and turns it into a containerised, authenticated three-node network that transfers verified file bytes without a permanent coordinator (University of Derby, 2026b).

The important architectural changes are: an in-process publish/subscribe bus; a disk store that hashes what it actually wrote and commits by atomic rename; a multi-stage Docker image with external configuration; TLS 1.3 on REST plus ES256 JWT roles; mutual TLS on gRPC and TCP with certificate identity equal to the node ID; gossip membership with stale-peer memory; and a syncer that fetches over a streaming RPC and applies a total-order conflict rule. CW1 marks stay fixed; this report evaluates the advanced system only, treating CW1 as a regression prerequisite.

Constraints remain those of a closed teaching environment: synthetic files up to 8 MiB, loopback-published ports, development certificates generated locally, no public Internet exposure.

## 2. Components and distributed architecture

Each container runs one `node` binary. Packages have explicit owners: `state` for metadata, `storage` for bytes, `events` for subscriptions, `httpapi` / `rpc` / `ipc` as transports, `security` for TLS and tokens, `gossip` and `syncer` for membership and replication, `node` for lifecycle. Transports never write maps or files directly.

Compose creates three services from one image. Identity, peer seeds, ports and key paths are environment variables. Host ports bind `127.0.0.1:8081-8083` only. Inside the private bridge, every node listens on 8080/7070/9090 and reaches others by DNS name (`node2:9090`). The runtime user is 65532, the root filesystem is read-only, capabilities are dropped, and `no-new-privileges` is set. Health checks call the binary itself because distroless has no shell (Docker, 2024; Google, 2024).

Seeds are bootstrap contacts only. After startup, membership, metadata comparison and file transfer are peer-to-peer. Stopping node3 does not stop node1 talking to node2. That is the “no permanent coordinator” requirement, demonstrated in the Week 10 transcript by expiring and recovering node3 while node1 and node2 continue.

Lifecycle is ordered. `New` loads certificates (and rejects a cert whose identity is not the node ID), opens storage (and deletes crash leftovers), binds every listener, then wires the bus. Shutdown reverses that: sync and gossip stop first, then gRPC, UDP, TCP, HTTP (SSE streams are signalled via `RegisterOnShutdown`), subscribers, bus and client pool. `Run` returns only when those goroutines have finished.

An alternative would have been a central registry process. It would simplify discovery and mark a single point of failure, which the brief forbids for normal operation. Another alternative, a managed message bus, is allowed but was unnecessary for in-process events.

## 3. Indirect communication, concurrency and storage

The bus is channel-based publish/subscribe (Hohpe and Woolf, 2003). The registry publishes after each state change. Subscribers are an audit log, a diagnostics counter, per-client SSE streams, and a sync trigger. Delivery is at-most-once, per-subscriber FIFO, with a global `seq` so gaps are visible. There is no replay.

The publisher must not block. `Publish` uses a non-blocking send; a full buffer drops that event and increments a counter. A test publishes 1,000 events with one subscriber that never reads: the publisher finishes immediately, the slow subscriber drops 999, and a healthy subscriber alongside it drops none. Correctness-critical work (sync) does not depend on events; events only make it faster.

Storage writes to a temp file in the same directory, hashes while writing, checks size and optional `X-Content-SHA256`, `fsync`s, then renames under the write lock and updates metadata in the same critical section via `OnChange`. Same-directory rename is atomic on one filesystem; `/tmp` often is not. Readers hold the metadata and the file handle under one read lock so they cannot see a torn file on POSIX. Hashing happens outside the lock so different names proceed in parallel; a semaphore caps writers at eight. Lock order is always storage then registry.

Names are allow-listed. Oversize input is detected with a `max+1` read and aborted. Restart rebuilds metadata by hashing files and deletes `.tmp-*`. REST `PUT` is idempotent (201 create / 200 replace). Downloads carry a strong ETag.

The storage design is also a statement about operating-system support, which is the Week 7 learning outcome. Goroutines do the concurrent work; a `sync.RWMutex` and a buffered channel (the writer semaphore) are the synchronisation. Temporary files, `fsync` and `rename` are the durability tools the kernel actually provides. The alternative of holding a process-wide lock around the whole upload would be race-free and far too slow. The alternative of writing in place would be fast and would expose torn files after a crash. The path taken is the middle: expensive work off the lock, a short critical section, and a commit that is atomic or it does not happen.

## 4. Security and threat model

Assets are file integrity, node identity (certificate and key), the JWT signing key, the membership view, and availability. Trust boundaries are HTTPS+JWT at the operator edge, mTLS between nodes, plaintext UDP (state-free), and read-only mounts into the container. The analysis uses STRIDE (Shostack, 2014; University of Derby, 2026b). Details and residual risk are in `docs/threat-model.md`.

Client REST is TLS 1.3 only (Rescorla, 2018). Protected routes require a bearer JWT (Jones, Bradley and Sakimura, 2015; Jones and Hardt, 2012). Algorithm is pinned to ES256 so `alg=none` and HS256 key-confusion fail. `iss`, `aud`, `exp` and `iat` are required; lifetime is at most one hour. Nodes hold only the public key, so a compromised node cannot mint writer tokens. `reader` is GET-only; `writer` covers mutation. 401 vs 403 vs 429 are distinct. Rate limit is 50 rps per IP.

Node-to-node gRPC and TCP use mutual TLS. The client sets `ServerName` to the peer ID, so a certificate that is merely “signed by our CA” is not enough — it must name that peer. The server takes the caller ID from the verified certificate. TCP also requires envelope `from` to equal that identity. `InsecureSkipVerify` is not used. Secrets are generated by `scripts/gen-certs.sh` and are not in the archive. Compose mounts each node’s own key, not the CA key or the JWT signing key.

Residual risks accepted for this scope: bearer replay until expiry; no revocation; a compromised node can lie about third parties in gossip (it still cannot impersonate them, because the connection hostname check fails); unauthenticated UDP; per-IP in-memory rate limits; 30-day development certificates. Production would add short-lived certs, sender-constrained tokens (RFC 8705), signed membership records, and a secret store.

Negative tests are part of the security argument. `TestTokenRejections` covers fifteen cases including `alg=none` and HMAC key confusion. `TestMutualTLSRejections` covers a rogue CA and a certificate that names the wrong node. `TestAuthMatrix` checks that a reader token cannot write. The Week 9 transcript shows the same 401/403 behaviour through curl, and shows curl refusing the node certificate when `--cacert` is omitted or pointed at the rogue CA.

## 5. Peer discovery, transfer and synchronisation

Gossip is a push-pull of `{self, view}` with up to two random live peers plus any seed that is not yet a member (Das, Gupta and Motivala, 2002). Each record is versioned by `(incarnation, heartbeat)`. Incarnation is process start time, so a restart outranks the previous life. A peer with no fresh heartbeat for `NODE_PEER_TTL` (5 s, at least 3× the gossip interval) expires. The last version is remembered so a lagging neighbour cannot resurrect the dead — a classic gossip bug, tested in `TestMergePeerVersionRules`.

`FetchFile` is a server-streaming RPC over mTLS: metadata first, then 32 KiB chunks. The receiver commits only after size and SHA-256 match the listing. `TestFetchRejectsTamperedContent` plays a lying peer five ways; nothing becomes visible.

The conflict rule is a strict total order: version = `(updated_unix_ms, sha256_hex)`; greater wins. Copies keep the original timestamp, so every node moves only upward and converges on the same maximum regardless of delivery order. Last-writer-wins discards the other edit. Wall clocks can be wrong. Deletes do not propagate. Those are stated limitations, not accidental omissions.

A SHA-256 over sorted file versions rides on each gossip record. The syncer skips peers whose digest has not changed and still does a full sweep every ten intervals.

## 6. Testing, resilience and evidence

Unit, integration and race tests live under `source/`. `docs/test-results.txt` records `go vet`, `go test ./...` and `go test -race ./...` on a clean copy of `final-cw2` (Go 1.27, linux/amd64). Without `-race` every package passes: 89 top-level tests, 0 failures. Under `-race`, two `internal/node` shutdown tests fail intermittently (2 and 7 of 20 repeated runs). The failure is a shutdown timeout, not a data race: `http.Server.Shutdown` waits for connections the test client still holds open, and the 2 s test window runs out first. The race detector itself reports no data race. This is an open defect, not a passed quality gate. Week 8–10 evidence shows three healthy containers built from the submitted Dockerfile, CA-verified HTTPS, 401/403/422 rejections, full membership, identical SHA-256 after transfer, deterministic conflict, expiry of a stopped peer, and catch-up after restart.

CW1 regression still runs (`scripts/demo-cw1.sh` with `-insecure`). Failure cases are bounded: missing token, wrong role, bad hash, unsafe name, unavailable peer, slow SSE consumer. Shutdown is reverse-ordered and waited.

The Compose run used the real multi-stage image, not a substitute scratch image. Two host-tooling issues appeared on this Mac and were fixed before `final-cw2`: Compose 2.17 rejected optional long-form `env_file`, and `docker compose ps --format "{{.Health}}"` was not supported, so the demo health wait now inspects each container. Those are packaging facts, not changes to membership or transfer.

Resilience is easier to claim than to show. The acceptance script therefore includes a peer stop and a restart, not only a transfer. After node3 is stopped, membership expires on the remaining nodes within the TTL. A file written while it is down is fetched after it re-announces. Shutdown is the other half: reverse order, a deadline, and a wait, so `docker compose stop` does not leave half-written temps. Crash leftovers are still removed on the next `Open`.

## 7. Critical evaluation and future work

The system meets the brief: three isolated nodes, events, concurrent hashed storage, Compose, TLS/JWT/mTLS, gossip, verified transfer, deterministic sync, and documented residual risk. It is not a production file service.

Scalability is gossip-typical: per-round cost is fan-out, not N, and consistency is eventual. A 10-node run was not measured. Consistency is last-writer-wins, not causal. Operations depend on the operator keeping development certificates and tokens. Alternatives worth taking later: version vectors or CRDTs with conflict copies (Kleppmann, 2017); tombstones for deletes; short-lived certificates; DTLS or dropped UDP; an external identity provider, which the brief does not require.

The design choice that most affected quality was treating identity as the certificate name and treating events as optional acceleration. Those two rules keep security and correctness from depending on a bus or a friendly peer.

If the work were continued, the first measurement would be convergence time versus node count and gossip interval, with the race detector still on. The first functional change would be tombstones, because the membership code already has the “remember the dead” pattern. The first operational change would be to stop shipping 30-day keys in a local folder. None of those are required to pass the brief; they are how this design would have to grow if it left the lab.

## References

Das, A., Gupta, I. and Motivala, A. (2002) ‘SWIM: scalable weakly-consistent infection-style process group membership protocol’, *Proceedings of the 2002 International Conference on Dependable Systems and Networks*. IEEE, pp. 300–307.

Docker (2024) *Docker Compose specification*. Available at: https://docs.docker.com/compose/ (Accessed: 26 December 2026).

Fielding, R., Nottingham, M. and Reschke, J. (2022) *HTTP semantics*. RFC 9110. RFC Editor.

Google (2024) *Distroless container images*. Available at: https://github.com/GoogleContainerTools/distroless (Accessed: 26 December 2026).

Hohpe, G. and Woolf, B. (2003) *Enterprise integration patterns*. Boston: Addison-Wesley.

Jones, M., Bradley, J. and Sakimura, N. (2015) *JSON Web Token (JWT)*. RFC 7519. RFC Editor.

Jones, M. and Hardt, D. (2012) *The OAuth 2.0 authorization framework: bearer token usage*. RFC 6750. RFC Editor.

Kleppmann, M. (2017) *Designing data-intensive applications*. Sebastopol: O’Reilly. Chapters 5, 8 and 9.

Rescorla, E. (2018) *The Transport Layer Security (TLS) protocol version 1.3*. RFC 8446. RFC Editor.

Shostack, A. (2014) *Threat modeling: designing for security*. Indianapolis: Wiley.

University of Derby (2026b) *6CC545 CW2 assessment specification*. Unpublished module document.

## AI-use statement

13 November 2026: I used Claude (Anthropic) to check the brief against my repository, prepare the five-commit history, diagnose and fix the go.sum checksum error, render `docs/architecture.md` to PNG and PDF, arrange the evidence folders, draft this log, and draft `cw1-commentary.pdf`, which I reviewed. The test results, per-week test runs and the 13 November demo transcript were produced by Claude running `make check`, `make race`, `go test -v` and `scripts/demo-cw1.sh` on my Mac at my direction; the outputs are those commands' real output, unedited. It did not write the Go code, the tests, or their results. I checked every file it produced.

28 December 2026: Grok Cursor were used to correct those documents.
