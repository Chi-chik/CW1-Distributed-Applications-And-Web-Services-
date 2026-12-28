# API and protocol reference

All limits below are enforced in code. The constant names are given so you can find them.

**Security (CW2 default):** REST is HTTPS (TLS 1.3). Every route except `/healthz` requires `Authorization: Bearer <JWT>` (ES256, `iss`/`aud`/`exp`/`iat` required, lifetime ≤ 1 h). Role `reader` covers every GET, and `writer` covers everything. Errors: **401** (`WWW-Authenticate: Bearer`) for a missing or invalid token, **403** for the wrong role, **429** (`Retry-After: 1`) over 50 rps per IP. gRPC and TCP are **mutual TLS**: the client verifies the server certificate names the expected node ID, and the server identifies the caller from its certificate.

## REST (JSON over HTTP)

Every response carries `X-Request-ID`, `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Content-Security-Policy: default-src 'none'` and `Cache-Control: no-store`. Every error has this shape:

```json
{ "error": { "code": "invalid_value", "message": "…", "requestId": "b25f1ec3e339092e" } }
```

| Method & path | Purpose | Success | Notable errors |
|---|---|---|---|
| `GET /healthz` | Liveness and identity | 200 | |
| `GET /v1/node` | This node's state | 200 | |
| `POST /v1/node/status` | Change status `{"status":"active\|draining\|maintenance","reason":"…"}` | 200 + new state | 400, 413, 415, 422 |
| `GET /v1/state` | Consistent snapshot: self, peers, files | 200 | |
| `GET /v1/peers` | List peers (sorted by ID) | 200 | |
| `POST /v1/peers` | Register `{"id":"node2","addrs":{"http","tcp","udp","grpc"}}` | 201 + `Location` | 409 duplicate, 422 invalid |
| `GET /v1/peers/{id}` | One peer | 200 | 404 |
| `DELETE /v1/peers/{id}` | Remove peer | 204 | 404 |
| `POST /v1/peers/{id}/probe` | Contact the peer over TCP, UDP and gRPC and report RTTs | 200 | 404 |
| `GET /v1/peers/{id}/files` | The peer's file list, fetched over gRPC | 200 | 404, 422 no gRPC addr, **502** unavailable, **504** timeout |
| `GET /v1/files` | Local file metadata (sorted by name) | 200 | |
| `GET /v1/files/{name}` | One file's metadata | 200 | 404 |
| `PUT /v1/files/{name}` | Upload raw bytes (`Content-Type: application/octet-stream`; optional `X-Content-SHA256`) | 201 new / 200 replaced | 413 > 8 MiB, 415, 422 bad name or hash mismatch |
| `GET /v1/files/{name}/content` | Download; `X-Content-SHA256` and strong `ETag` | 200 / 304 | 404 |
| `DELETE /v1/files/{name}` | Delete locally (not propagated) | 204 | 404 |
| `GET /v1/events` | Server-Sent Events stream of bus events (max 16 streams, 32-event buffer each) | 200 stream | 503 at limit |
| `GET /v1/diagnostics` | Peer, file, event, gossip and sync counters | 200 | |

*CW1 history:* `POST /v1/files` (declared metadata) existed up to `week06` and was replaced by real uploads in Week 7.

Request bodies: `Content-Type: application/json` required (415 otherwise), maximum 64 KiB (`httpapi.DefaultMaxBodyBytes`, 413), unknown fields rejected (400 `unknown_field`), exactly one JSON value.

Validation: node and peer IDs `^[a-z0-9][a-z0-9-]{0,31}$`; file names `^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$` with no `..`; `sha256` is 64 lowercase hex characters; size 0 to 8 MiB; at most 256 peers and 10,000 files.

## TCP and UDP message protocol (`internal/ipc`)

Envelope (protocol version 1):

```json
{ "v": 1, "type": "ping", "id": "85019f1573e60e57", "from": "node1", "ts": 1761048858000, "body": { } }
```

| Field | Rule |
|---|---|
| `v` | Must equal 1. Other versions are rejected, never guessed at |
| `type` | `ping`→`pong`, `echo`→`echo_reply`, `heartbeat`→`ack`; `error` for failures |
| `id` | Correlation ID `^[A-Za-z0-9-]{1,64}$`. The reply carries the same ID |
| `from` | Sender node ID |
| `body` | Optional JSON, maximum 32 KiB (`MaxBodyBytes`) |

**Security:** TCP runs over mutual TLS, and the envelope `from` must equal the certificate identity. UDP is plaintext and never changes state in secure mode.

**TCP framing:** `[uint32 big-endian length][JSON]`. Maximum frame 64 KiB (`MaxTCPFrame`). Connections are persistent, with requests answered in order. The server closes a connection after 30 s idle. A bad message in a good frame gets an `error` reply and the connection stays up. A bad *frame* (oversize or truncated) gets an `error` reply and the connection is closed. At most 64 concurrent connections.

**UDP:** one envelope per datagram, maximum 1200 bytes (`MaxUDPPayload`). Oversize datagrams are dropped with no reply (anti-amplification). Malformed ones get a small `error` reply. Clients retry up to 3 times within the overall deadline, so request types must be idempotent.

**Timeouts:** client default 3 s (`DefaultTimeout`), server handler 5 s (TCP) or 1 s (UDP).

## gRPC (`proto/peer/v1/peer.proto`)

Service `p2pfs.peer.v1.PeerService`:

| RPC | Request | Response | Errors |
|---|---|---|---|
| `GetNodeInfo` | `{}` | `node_id, status, started_unix_ms, peer_count, file_count, protocol_version` | |
| `ListFiles` | `name_prefix, page_size (0→100, max 1000), page_token` | `node_id, files[], next_page_token` | `INVALID_ARGUMENT` for a bad prefix, size or token |
| `Gossip` | `self: PeerEntry, known: PeerEntry[] (≤256)` | same shape: callee's self and view | `PERMISSION_DENIED` if `self.node_id` ≠ caller certificate |
| `FetchFile` (server stream) | `name, expected_sha256_hex?` | first `FileChunk{meta}`, then `FileChunk{data ≤ 32 KiB}` | `NOT_FOUND`, `INVALID_ARGUMENT`, `FAILED_PRECONDITION` (changed since listing) |

`PeerEntry`: `node_id, grpc/tcp/udp/http_addr, incarnation (start time ns), heartbeat, files_digest`. A record with a higher `(incarnation, heartbeat)` replaces an older one. Streams are capped at 60 s (`MaxStreamTime`).

## Gossip and synchronisation rules

- Every `NODE_GOSSIP_INTERVAL` (1 s): heartbeat++, push-pull with ≤ 2 random live peers plus any seed that isn't a member.
- A peer with no fresh heartbeat for `NODE_PEER_TTL` (5 s) expires. Its last version is remembered, so stale gossip can't resurrect it.
- Every `NODE_SYNC_INTERVAL` (2 s), or straight away when a peer joins: for each live peer whose `files_digest` changed (full sweep every 10 intervals), list its files and fetch any that are missing or whose version is greater. At most 2 fetches run in parallel per peer, with a 30 s limit each.
- **Conflict rule:** version = `(updated_unix_ms, sha256_hex)`; greater wins (newest, then greater hash). Copies keep the original timestamp, so all nodes converge on the maximum version.
- Commit only after size and SHA-256 match the listing; otherwise nothing is stored and a `file.rejected` event fires.

Contract notes: sizes are `int64 size_bytes` and times are `int64 *_unix_ms`, with units in the field names. The page token is the last name returned, which works because the order is deterministic. `protocol_version` lets callers detect an incompatible peer.

Server limits: 1 MiB per message, a 10 s cap per call (`MaxHandlerTime`; a shorter caller deadline wins), panic recovery. Domain errors map to `INVALID_ARGUMENT`, `NOT_FOUND`, `ALREADY_EXISTS` or `DEADLINE_EXCEEDED`. Anything else becomes `INTERNAL` with a generic message.

Client: one cached `ClientConn` per peer address (`rpc.Pool`), 3 s default deadline, and paging bounded at 20 pages. `UNAVAILABLE` becomes REST 502 and `DEADLINE_EXCEEDED` becomes 504.

Compatibility: never renumber or reuse a field number. Reserve removed numbers. Adding fields is safe because old readers ignore them.
