# Week 5: remote invocation with gRPC, and pulling it all together

## What was built

- `proto/peer/v1/peer.proto` defines the contract: `GetNodeInfo` and a paged `ListFiles`.
- `gen/peerv1` holds the generated Go code, committed, and `scripts/gen-proto.sh` regenerates it with pinned tool versions.
- `internal/rpc` has the server (on top of the registry), an interceptor (time cap, panic recovery, logging, error mapping) and `Pool`, which caches one connection per peer.
- `-peer` flags give **manual bootstrap**: static peers loaded at startup.
- `POST /v1/peers/{id}/probe` and `GET /v1/peers/{id}/files` let one REST call on node1 drive TCP, UDP and gRPC traffic to node2. This is the integration point for the whole of CW1.
- `scripts/demo-cw1.sh` runs the complete two-node flow, including failures. Its transcript is in `docs/evidence/cw1-demo-transcript.txt`.

```
scripts/demo-cw1.sh
```

## REST versus gRPC

| | REST/JSON (our `/v1/...`) | gRPC/Protobuf (our `PeerService`) |
|---|---|---|
| Contract | Implicit, so we documented it by hand | `.proto` file *is* the contract; code is generated from it |
| Encoding | Text JSON, self-describing, readable with curl | Binary, compact, needs the schema to decode |
| Transport | HTTP/1.1, one request per connection at a time | HTTP/2, many concurrent calls multiplexed on one connection |
| Errors | HTTP status + our JSON body | Status code (`UNAVAILABLE`, `INVALID_ARGUMENT`, …) + message |
| Deadlines | Each hop must invent its own | Deadline travels with the call (`grpc-timeout` header) |
| Evolution | Add JSON fields; hope clients ignore unknowns | Field numbers give defined forward/backward compatibility |
| Best for | Public/client-facing APIs, browsers, humans debugging | Internal service-to-service calls |

That's why the design uses **REST at the edge and gRPC between nodes**. It's the same split Kubernetes, Google and most microservice estates use.

## Decisions worth understanding

**Contract design.** Units are in field names (`size_bytes`, `updated_unix_ms`), so nobody has to guess between bytes and KiB or seconds and milliseconds. Proto3 has no 'unset' for scalars (zero means unset), so every zero default is chosen to be safe: `page_size: 0` means 'server default', not 'zero results'. `protocol_version` in `NodeInfo` lets a node detect an incompatible peer before it misinterprets anything.

**Pagination by last-seen key.** The page token is the last file name returned. That only works because Week 3 made the order deterministic. Offset paging (`page=3`) would skip or repeat items when files are added between calls.

**Server-side deadline cap.** The interceptor wraps every call in `context.WithTimeout(ctx, 10s)`. If the caller set 2 s, the earlier deadline (theirs) wins. If they set none, we still won't run for ever. The deadline *propagates*: a call made from inside a handler with that `ctx` inherits the remaining budget.

**Error mapping at both edges.** The same domain sentinels (`state.ErrInvalid`, `ErrNotFound`, …) map to HTTP codes in `httpapi` and to gRPC codes in `rpc`. Unknown errors become `INTERNAL: internal error`, and the test checks that a message containing 'hunter2' never reaches the caller. Going the other way, `node.fromStatus` turns gRPC `UNAVAILABLE` into `state.ErrUnavailable`, which REST reports as **502 Bad Gateway** (we're fine, our upstream isn't), and `DEADLINE_EXCEEDED` into **504**.

**`UnimplementedPeerServiceServer` is embedded on purpose.** If the `.proto` gains an RPC, old servers still compile and return `UNIMPLEMENTED` for it. That's forward compatibility for free.

**Connection reuse.** `grpc.NewClient` is lazy, and a `ClientConn` is concurrency-safe and expensive to set up (HTTP/2 now, a TLS handshake from Week 9). So the pool shares one per address. The demo shows the cost: the first gRPC call took 2.4 ms against 0.3 ms for UDP, because it included connection setup.

**Fast failure for unavailable peers.** Without `WaitForReady`, gRPC fails immediately with `UNAVAILABLE` when it can't connect, rather than waiting out the deadline. The demo stops node2 and node1 answers 502 in 7 ms.

**Probe checks identity, not just reachability.** If node2's gRPC address actually answers as node3, that's a configuration error and gets reported. A bare 'connected OK' would hide it.

**Generated code is committed.** A marker (or you, in a year's time) can build without installing `protoc`. The script pins plugin versions, because different generator versions produce different code.

## Learning to keep

1. Contracts first. A `.proto` file is a precise, versionable agreement. Design field names, units and defaults as carefully as you'd design a database schema.
2. Deadlines should flow through the whole call chain, and every server should cap them too.
3. Map errors at the boundary, in both directions, and never leak internals.
4. Reuse expensive connections and fail fast when a peer is down.
5. One scripted demo with negative cases beats twenty screenshots.

## CW1 retrospective: technical debt carried into CW2

- **Plaintext everywhere.** Anyone on the network can read or forge messages. Week 9 adds TLS, mutual TLS and JWT.
- **Static peers only.** Adding a node means reconfiguring the others. Week 10 adds gossip.
- **File metadata is just declared.** There's no content, so nothing proves the hash. Week 7 adds real storage with SHA-256 computed from the bytes.
- **State is in memory only**, so a restart forgets dynamic peers. Week 7 makes files durable on disk, and peers are rediscovered through gossip.
- **Sequential UDP handling** limits throughput. It's an acceptable bound for heartbeats, and the trade-off is documented.
