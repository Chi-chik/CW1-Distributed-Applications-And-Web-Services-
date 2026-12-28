# Architecture

## Final (CW2): secure peer-to-peer file sharing

```mermaid
flowchart TB
  op(["operator: curl / p2pctl<br/>JWT reader|writer"])
  subgraph net["Compose network p2p (private bridge)"]
    direction LR
    subgraph n1["node1 container (uid 65532, read-only rootfs)"]
      direction TB
      R1["REST :8080<br/>TLS 1.3 + JWT + rate limit"]
      S1[("Registry<br/>self · peers · file metadata")]
      ST1[("Storage /data<br/>temp → verify → fsync → rename")]
      B1{{"Event bus<br/>audit · counters · SSE · sync-trigger"}}
      G1["gRPC :9090 (mTLS)<br/>GetNodeInfo · ListFiles<br/>Gossip · FetchFile"]
      T1["TCP :7070 (mTLS) / UDP :7070"]
      GO1(["gossip loop"])
      SY1(["sync loop"])
      R1 --> S1
      R1 --> ST1
      ST1 -- "OnChange (in commit lock)" --> S1
      S1 -- publish --> B1
      B1 -- peer.joined --> SY1
      GO1 --> S1
      SY1 --> ST1
      G1 --> S1
      G1 --> ST1
    end
    n2["node2 (same image, own identity, cert, volume)"]
    n3["node3"]
  end
  op -- "HTTPS :8081 (loopback only)" --> R1
  GO1 <-- "Gossip push-pull (mTLS)" --> n2
  GO1 <-- "Gossip" --> n3
  SY1 -- "ListFiles + FetchFile stream (mTLS)" --> n2
  n2 <-- "Gossip" --> n3
```

### Component boundaries

| Package | Owns | Depends on |
|---|---|---|
| `state` | Peers, file metadata, node status (the single owner of shared state) | `events` (publishes after unlocking) |
| `storage` | File bytes on disk | `state` (validation, errors) |
| `events` | Subscriptions, delivery counters | — |
| `httpapi`, `rpc`, `ipc` | Nothing (transports only) | `state`, interfaces |
| `security` | TLS configs, token verification | — |
| `gossip`, `syncer` | Their loop state | `state`, `rpc`, `storage` |
| `node` | Lifecycle: wires everything, starts and stops components in order | all |

### Lifecycle

`node.New` loads security material (and rejects a certificate whose identity isn't the node ID), opens storage (cleaning crash leftovers), binds every listener (releasing them all if one fails), then wires the bus. `Run` starts components. Shutdown runs in reverse: the sync and gossip loops stop first, then gRPC (graceful, forced at the deadline), UDP, TCP and HTTP (SSE streams signalled via `RegisterOnShutdown`), then the event subscribers, and finally the bus and client pool close. `Run` returns only when every goroutine has finished.

### No permanent coordinator

Seeds are bootstrap contacts only. After startup, membership, metadata exchange and transfer are all peer-to-peer. Any node can stop without the others needing it (demonstrated with node3, and the same holds for the seed node1).

## CW1: two-node foundation

```mermaid
flowchart LR
  subgraph node1["node1 process"]
    R1["REST :8081"] --> S1[("Registry")]
    T1["TCP/UDP :7081"] --> S1
    G1["gRPC :9081"] --> S1
    R1 -- probe / remote files --> P1["rpc.Pool"]
  end
  subgraph node2["node2 process"]
    R2["REST :8082"] --> S2[("Registry")]
    T2["TCP/UDP :7082"] --> S2
    G2["gRPC :9082"] --> S2
  end
  P1 -- "ListFiles / GetNodeInfo" --> G2
  R1 -. "ping (framed TCP, UDP datagram)" .-> T2
```
