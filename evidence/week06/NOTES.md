# Week 6 checkpoint: indirect communication

- Tag: `week06`
- Requirement: publish/subscribe with at least two subscribers; a slow or cancelled subscriber must not deadlock the publisher; closing must be safe.

## Event schema

```json
{ "seq": 7, "type": "file.added", "at": "2026-12-26T12:19:05Z",
  "source": "node1", "subject": "report.txt", "attrs": { "sha256": "…" } }
```

## Delivery guarantees and limitations

At-most-once, per-subscriber FIFO, no replay. The publisher never blocks: each subscriber has a bounded buffer and a full buffer drops the newest event (drop-on-full). Loss is detectable as a gap in `seq` and is counted per subscriber. `GET /v1/diagnostics` reports published, delivered and dropped counts. `GET /v1/events` serves the bus as Server-Sent Events, capped at 16 concurrent streams with a 32-event buffer each.

Limitations: no durability or replay, so a subscriber that is offline or too slow misses events. Nothing correctness-critical may depend on an event arriving.

## Evidence

`go-test.txt`: two subscribers receive `file.added` (`TestTwoSubscribersBothReceiveFileAdded`), slow-consumer isolation (`TestSlowSubscriberNeverBlocksPublisher`), cancelled subscriber (`TestCancelledSubscriberStopsAndPublisherContinues`), concurrent publish/subscribe/close (`TestConcurrentPublishSubscribeAndClose`), and two SSE clients over HTTP (`TestEventStreamToTwoClients`).

Known issue: under `-race`, two `internal/node` shutdown tests fail intermittently (`stop http: context deadline exceeded`). Recorded in `go-test.txt` and `implementation-log.md`; not yet fixed.
