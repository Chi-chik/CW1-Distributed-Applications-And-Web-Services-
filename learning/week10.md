# Week 10: peer-to-peer membership, secure transfer and synchronisation

## What was built

- `internal/gossip`: decentralised membership. Every second each node bumps its heartbeat and does a push-pull exchange with up to 2 random live peers (plus any seed that isn't currently a member). Peers whose heartbeat stops advancing expire after 5 s.
- `FetchFile`: a server-streaming gRPC call over mutual TLS. The first message carries metadata, the rest carry 32 KiB data chunks.
- `internal/syncer`: compares each live peer's file list with ours, applies the conflict rule, fetches what's missing or newer (two at a time), and commits only after storage verifies size and SHA-256.
- A fourth event subscriber, `sync-trigger`, turns `peer.joined` into an immediate sync instead of waiting for the next tick.

```
scripts/gen-certs.sh && scripts/demo-cw2.sh
```

Evidence: `docs/evidence/week10-p2p-compose.txt` (Docker, three nodes, the whole acceptance flow). The automated equivalent is `TestThreeNodeDiscoveryTransferConflictAndRecovery`, where node2 and node3 are seeded *only* with node1 and must find each other through gossip.

## How gossip membership works

```
round:  heartbeat++ ; pick ≤2 random live peers (+ seeds not yet known)
        send {self, my view} ──►  peer merges, replies {self, its view}  ──► I merge
merge:  for each record: unknown → add (expires in TTL)
                         (incarnation, heartbeat) higher → refresh addrs, digest, expiry
                         otherwise → ignore
expire: no fresh heartbeat for TTL → remove (and remember its last version)
```

**Why (incarnation, heartbeat) and not just heartbeat?** A restarted node starts counting from 0 again, and everyone would ignore it as 'older'. Incarnation is the process start time, so a restart always outranks the previous life. The test restarts node3 and checks it rejoins.

**Why remember dead peers?** Classic gossip bug: node1 expires node3, then node2, a tick behind, sends node3's last record, and node1 re-adds a dead node. Expiry and resurrection then flap for ever. The registry keeps each expired peer's last version and readmits it only for a strictly newer one. Caught in `TestMergePeerVersionRules`.

**Why seeds are retried.** Seeds are just bootstrap contacts. Once a seed is a live member it's treated like anyone else, and while it isn't, it's included each round. That's how a restarted node re-announces itself, and how a healed partition reconnects. No node is special after startup: stop node1 and node2 and node3 keep gossiping with each other.

**Why it scales.** Each node talks to at most `fanout + seeds` peers per round, however big the cluster. A change reaches everyone in about log₂(n) rounds. The cost is *eventual* consistency: membership is a few rounds stale, and TTL must be several gossip intervals (config enforces ≥ 3×) or slow-but-healthy peers flap.

**Security of gossip.** Under mutual TLS, `self.node_id` must equal the caller's certificate (`TestGossipCannotSpeakForAnotherNode`), so nobody can announce themselves as someone else. Records about *third parties* are accepted transitively. A compromised node could advertise junk, but it can't impersonate anyone: connecting to a fake 'node3' fails hostname verification. That's listed as a residual risk.

## Secure transfer, and why streaming

Files go out in 32 KiB chunks over one HTTP/2 stream. Memory stays at one chunk per transfer, whatever the file size, which a single 8 MiB unary message wouldn't give you. The receiver pipes chunks straight into `storage.Put` with `ExpectedSize` and `ExpectedSHA256` taken from the *listing*, so storage refuses to commit anything else. `TestFetchRejectsTamperedContent` plays a lying peer five ways (same size but different bytes, truncated, padded, swapped metadata, no metadata). Nothing becomes visible, and a `file.rejected` event fires each time. The `expected_sha256_hex` guard in the request catches a file that changed between listing and fetching.

## The conflict rule

> A version is `(updatedAt in ms, SHA-256)`. Greater wins: newest time, then the greater hash on an exact tie.

It's a **strict total order** (`TestVersionOrderIsDeterministic` checks that exactly one of any two distinct versions wins). Every node only ever moves *up* that order, and copies keep the original timestamp. So whatever order changes arrive in, every node ends on the same maximum version. The Compose demo writes different content to node2 and node3 at the same moment, and all three converge on one SHA-256.

Trade-offs, stated honestly:

- **Last writer wins loses the other write.** Fine for this brief. A real product might keep conflict copies (Dropbox) or use version vectors or CRDTs to detect concurrent edits rather than silently pick one.
- **Wall clocks.** A node with a fast clock wins conflicts it shouldn't. Hybrid logical clocks would fix that.
- **No deletes.** Without tombstones, a file deleted on one node returns from a peer. The fix is the same 'remember the dead' idea used for membership, applied to files.

## Efficiency: the files digest

Each gossip record carries a SHA-256 over the node's sorted file versions. The syncer remembers the digest it last synced against per peer, and skips peers whose digest hasn't changed. A full sweep still runs every 10 intervals as a safety net. In a quiet cluster, sync costs nothing but the gossip that's already flowing. Node3's diagnostics show it: `upToDate: 4, fetched: 1`.

## Learning to keep

1. Version everything that's gossiped, and make restarts outrank old state.
2. Remember what you declared dead, or stale gossip will bring it back.
3. Seeds bootstrap, they don't coordinate. Nothing should depend on one node after startup.
4. Verify content against what you *expected*, before committing, not after.
5. A conflict rule must be a total order that every node applies identically. Then write down what it loses.
6. Cheap change detection (a digest) beats polling everything.
