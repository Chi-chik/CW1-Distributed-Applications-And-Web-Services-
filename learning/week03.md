# Week 3: modelling distributed state, and who is allowed to touch it

## What was built

`state.Peer` and `state.FileMeta` are the models. `state.Registry` is the only owner of peer and file data. The REST layer gained `/v1/peers`, `/v1/peers/{id}`, `/v1/files`, `/v1/files/{name}` and `/v1/state` (a full snapshot).

```
curl -s -X POST localhost:8081/v1/peers -H 'Content-Type: application/json' \
  -d '{"id":"node2","addrs":{"grpc":"127.0.0.1:9002","tcp":"127.0.0.1:7002"}}'
curl -s localhost:8081/v1/state
```

## The state boundary

```
 REST handler ─┐
 TCP handler  ─┼──► Registry methods ──► [mu] peers map, files map
 gRPC handler ─┘     (copy in, copy out)
```

Three rules make this safe:

1. **One owner.** The maps are unexported fields of `Registry`. No other package can reach them.
2. **Copy in, copy out.** Methods take and return values (`Peer`, `[]Peer`), never pointers into the map. A caller who mutates what they got back changes only their own copy. `TestSnapshotIsACopy` proves it.
3. **Every method locks.** `sync.RWMutex` lets many readers run at once but gives writers exclusive access. Callers need no knowledge of the lock.

This is the Go version of Java's 'encapsulate the `ConcurrentHashMap`'. The difference is that Go makes the copy explicit because structs are values. Returning a `[]Peer` built from map values is a real copy. Returning a `map` would not be.

## Determinism

Go randomises map iteration order on purpose, so code can't depend on it by accident. Anything that leaves the registry is sorted (`Peers()` by ID, `Files()` by name). Deterministic output makes tests stable, diffs readable and, in Week 10, gives every node the same answer when comparing metadata.

`Snapshot()` collects self, peers and files under **one** read lock, so they describe the same instant. Calling `Peers()` and then `Files()` separately could interleave with a write.

## Validation as design

- **File names** are validated against an allow-list pattern (`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`, no `..`). No slashes means no path traversal *by construction*. That beats trying to clean `../../etc/passwd` after the fact, and it pays off in Week 7 when names become real paths on disk.
- **Peer addresses** need a host and port 1–65535. Port 0 is fine for our own listen address (the OS picks a port) but meaningless for a remote one.
- **Duplicates are 409, not silent overwrites.** If the API quietly replaced a peer, a typo could reroute traffic without anyone noticing.
- **Server-owned fields can't be set by clients.** `PeerRequest` has no `source` or `addedAt`, and `DisallowUnknownFields` turns an attempt into a 400.
- **Tables are bounded** (`MaxPeers`, `MaxFiles`). The concurrency test hit the limit on its first run, which proved the bound works under contention.

## Peer expiry (groundwork for Week 10)

`TouchPeer(id, ttl)` extends `ExpiresAt`, and `ExpirePeers()` removes anything past it. Static peers (zero `ExpiresAt`) never expire. The test injects a fake clock and advances it, so there's no `time.Sleep` and no flakiness.

## The concurrency test, and what it really proves

`TestConcurrentAccessKeepsStateConsistent` runs 15 goroutines adding peers, taking snapshots and fighting over one shared duplicate ID. Checking the final count proves the logic is right. **Running it under `go test -race` proves the memory access is safe.** Without the race detector, an unsynchronised map can pass a test by luck and then crash in production with `fatal error: concurrent map writes`.

## Learning to keep

1. Decide who owns each piece of shared state, write it down, and enforce it with package boundaries.
2. Return copies across the boundary. Sort anything that leaves it.
3. Allow-list validation beats sanitising.
4. Concurrent tests only mean something under `-race`.
5. Inject the clock, and expiry logic becomes testable in microseconds.
