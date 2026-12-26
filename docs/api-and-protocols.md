# API and protocol reference

All limits below are enforced in code. The constant names are given so you can find them.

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
| `POST /v1/files` | Register metadata `{"name","size","sha256"}` (CW1; replaced by real uploads in CW2) | 201 | 409, 422 |
| `GET /v1/files/{name}` | One file's metadata | 200 | 404 |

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

**TCP framing:** `[uint32 big-endian length][JSON]`. Maximum frame 64 KiB (`MaxTCPFrame`). Connections are persistent, with requests answered in order. The server closes a connection after 30 s idle. A bad message in a good frame gets an `error` reply and the connection stays up. A bad *frame* (oversize or truncated) gets an `error` reply and the connection is closed. At most 64 concurrent connections.

**UDP:** one envelope per datagram, maximum 1200 bytes (`MaxUDPPayload`). Oversize datagrams are dropped with no reply (anti-amplification). Malformed ones get a small `error` reply. Clients retry up to 3 times within the overall deadline, so request types must be idempotent.

**Timeouts:** client default 3 s (`DefaultTimeout`), server handler 5 s (TCP) or 1 s (UDP).

## gRPC (`proto/peer/v1/peer.proto`)

Service `p2pfs.peer.v1.PeerService`:

| RPC | Request | Response | Errors |
|---|---|---|---|
| `GetNodeInfo` | `{}` | `node_id, status, started_unix_ms, peer_count, file_count, protocol_version` | |
| `ListFiles` | `name_prefix, page_size (0→100, max 1000), page_token` | `node_id, files[], next_page_token` | `INVALID_ARGUMENT` for a bad prefix, size or token |

Contract notes: sizes are `int64 size_bytes` and times are `int64 *_unix_ms`, with units in the field names. The page token is the last name returned, which works because the order is deterministic. `protocol_version` lets callers detect an incompatible peer.

Server limits: 1 MiB per message, a 10 s cap per call (`MaxHandlerTime`; a shorter caller deadline wins), panic recovery. Domain errors map to `INVALID_ARGUMENT`, `NOT_FOUND`, `ALREADY_EXISTS` or `DEADLINE_EXCEEDED`. Anything else becomes `INTERNAL` with a generic message.

Client: one cached `ClientConn` per peer address (`rpc.Pool`), 3 s default deadline, and paging bounded at 20 pages. `UNAVAILABLE` becomes REST 502 and `DEADLINE_EXCEEDED` becomes 504.

Compatibility: never renumber or reuse a field number. Reserve removed numbers. Adding fields is safe because old readers ignore them.
