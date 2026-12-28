# Week 6: indirect communication with publish/subscribe

## What was built

`internal/events.Bus` is a channel-based pub/sub bus. The registry publishes an event after every state change (`peer.joined`, `peer.left`, `file.added`, `node.status`, …). Three kinds of subscriber consume them, and none of them knows the others exist:

| Subscriber | Buffer | What it does |
|---|---|---|
| `audit-log` | 256 | One structured log line per event |
| `diagnostics` | 256 | Counts events by type for `GET /v1/diagnostics` |
| `sse-<requestId>` | 32 | One per `GET /v1/events` client: a live Server-Sent Events stream |

```
curl -N localhost:8081/v1/events          # terminal A: watch events live
curl -N localhost:8081/v1/events          # terminal B: a second, independent subscriber
curl -s -X POST localhost:8081/v1/node/status -H 'Content-Type: application/json' -d '{"status":"maintenance"}'
curl -s localhost:8081/v1/diagnostics     # published / delivered / dropped per subscriber
```

## Event schema

```json
{ "seq": 7, "type": "file.added", "at": "2026-10-21T12:19:05Z", "source": "node1",
  "subject": "report.txt", "attrs": { "sha256": "…" } }
```

## Delivery guarantees, stated precisely

- **At-most-once.** If a subscriber's buffer is full, *that subscriber* misses the event, and the miss is counted. The publisher never blocks, never waits and never retries.
- **Per-subscriber FIFO.** Each subscriber sees events in publication order.
- **Detectable loss.** `seq` is global and increasing, so a jump from 7 to 9 tells a subscriber it missed one.
- **No durability, no replay.** Late subscribers don't see history, and a restart loses everything in flight.

## Why the publisher must never block

The registry publishes while serving an API request. If one SSE client on a slow phone connection could block `Publish`, it would block the registry, and through it every REST, gRPC and TCP request on the node. One slow consumer would take down the producer. The test proves the isolation: with one subscriber that never reads, 1000 publishes finish in microseconds, the slow subscriber drops 999, and a healthy subscriber alongside it drops none.

The alternatives, and why they weren't chosen:

| Policy | Effect | Fits when |
|---|---|---|
| **Drop newest** (ours) | Producer is never slowed; slow consumer loses events | Notifications, live views, metrics |
| Block the producer | No loss, but one slow consumer stalls everyone | Small, trusted, in-process pipelines |
| Drop oldest | Slow consumer sees recent state | Dashboards where 'latest' matters most |
| Unbounded buffer | No loss and no blocking, until memory runs out | Never, in a server |
| Durable log (Kafka, NATS JetStream) | Replay and at-least-once | Business events that must not be lost |

Because delivery is at-most-once, **nothing correctness-critical depends on events**. The sync loop planned for Week 10 should compare real metadata on a timer, so events would only make it react faster.

## Decisions worth understanding

**Publish after unlocking.** The registry releases its mutex *before* calling `Publish`. Otherwise a subscriber that reacts by reading the registry could deadlock, or at least hold the lock while doing I/O. `TestRegistryPublishesAfterUnlocking` has a subscriber call back into the registry for each event.

**Why `RLock` around the send is safe.** Sends use `select { case ch <- e: default: }`, so they never wait. `Close` takes the *write* lock before closing a channel, so no send can ever hit a closed channel (which would panic). The concurrency test publishes from four goroutines while subscriptions churn and the bus closes. Under `-race` it passes with no panic and no race.

**Attributes are copied on publish**, so a publisher that later mutates its map can't change an event already delivered.

**Two production bugs the tests caught:**

1. *Middleware hid `Flush`.* The SSE handler uses `http.NewResponseController(w).Flush()`, but our logging middleware wraps `w` in a `statusRecorder`. Without an `Unwrap()` method on every wrapper, the controller can't reach the real `Flush`, and the stream silently closes. Any Go middleware that wraps `ResponseWriter` should implement `Unwrap`.
2. *Shutdown hung on open streams.* `http.Server.Shutdown` waits for active handlers to return but **never cancels their request contexts**. An open SSE stream held shutdown until the 2 s timeout. The fix is `RegisterOnShutdown` closing a `Stopping` channel that the stream handler watches. The same applies to WebSockets and long polls.

**Bounded resources.** At most 16 concurrent SSE streams (503 after that), each with a 32-event buffer and per-write deadlines instead of the server's global `WriteTimeout`.

## Learning to keep

1. Decouple producers from consumers, and *say* what the delivery guarantee is.
2. A bounded buffer plus a drop policy plus a counter is how you survive slow consumers.
3. Never hold a lock while calling out to code you don't control.
4. Middleware that wraps `ResponseWriter` must implement `Unwrap`.
5. Long-lived handlers need their own shutdown signal.
