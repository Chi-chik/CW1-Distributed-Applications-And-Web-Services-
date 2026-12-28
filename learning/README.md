# Learning guide: start here

This repo was built one week at a time, and every week is a git tag. The best way to learn from it isn't to read the final code top to bottom. Walk the history:

```bash
git log --oneline --decorate          # ten commits, one per week
git checkout week01                   # read learning/week01.md, run it, break it
git diff week01 week02 -- source/     # see exactly what each concept added
git checkout main                     # back to the finished system
```

## The ten weeks at a glance

| Tag | Topic | The one idea to remember |
|---|---|---|
| `week01` | Node lifecycle | Validate config and bind ports *before* you say you've started; every server needs timeouts and a bounded shutdown |
| `week02` | REST | Design the error contract first; strict decoding (`DisallowUnknownFields`, one JSON value, size cap) |
| `week03` | Shared state | One owner, copy in and out, sort what leaves; concurrency claims mean nothing without `-race` |
| `week04` | TCP & UDP | TCP is a stream, so frame it; check lengths before allocating; UDP fails silently, so retry idempotent requests |
| `week05` | gRPC | The `.proto` is the contract; deadlines propagate; map errors at both edges; reuse connections |
| `week06` | Pub/sub | Publishers never block; bounded buffers + drop counters; never hold a lock while calling out |
| `week07` | Storage & OS | temp → fsync → rename; hash what you actually wrote; two stores, one lock order |
| `week08` | Containers | Multi-stage, non-root, read-only, no capabilities; loopback-only ports |
| `week09` | Security | mTLS *and* hostname checks; ES256 so verifiers can't mint tokens; pin algorithms; write down residual risk |
| `week10` | P2P | Version gossiped state; remember the dead; seeds bootstrap but don't coordinate; total-order conflict rule |

## Five lessons that run through every week

1. **Bound everything.** Body sizes, frame lengths, datagram sizes, queues, connections, streams, file sizes, page counts, token lifetimes, rate. Every unbounded thing is a denial-of-service waiting to happen. Look for the constant in each package.
2. **Every network call has a deadline, and cancellation can interrupt blocked I/O.** Contexts flow from `main` through every layer.
3. **Ownership is a design decision, not an accident.** Registry for state, Store for bytes, Bus for subscriptions, Node for lifecycle. Lock order is fixed (storage → registry → bus), and the bus is only ever called after unlocking.
4. **Negative tests are the real tests.** Over half the tests check that something is *rejected*: malformed JSON, oversize frames, forged tokens, rogue certificates, tampered transfers, spoofed senders.
5. **Flaky tests are bug reports.** Four real bugs in this build first appeared as tests that failed sometimes:
   - Two clocks (socket deadline vs context timer) disagreeing (Week 4).
   - Middleware hiding `Flush`, so streaming silently broke (Week 6).
   - `http.Server.Shutdown` waiting on SSE streams and on 'new' idle connections (Weeks 6 and 9).
   - Gossip resurrection, designed out up front, with a test proving it (Week 10).

## Java to Go: the translation table

| Java / Spring | Go, as used here |
|---|---|
| Exceptions | `error` values, wrapped with `%w`, inspected with `errors.Is`/`As` |
| `@ControllerAdvice` | one `writeError` mapping sentinels to HTTP codes |
| `ExecutorService`, `CompletableFuture` | goroutines + `sync.WaitGroup` + channels, semaphore via buffered channel |
| `synchronized` / `ReentrantReadWriteLock` | `sync.Mutex` / `sync.RWMutex` |
| `Thread.interrupt()` | `context.Context` cancellation |
| `ConcurrentHashMap` | a plain map behind a mutex, owned by one type |
| Spring config binding | explicit `flag` + env, validated with `errors.Join` |
| JUnit + Mockito | `testing`, table-driven tests, small hand-written fakes |
| `FileChannel.force` + `ATOMIC_MOVE` | `f.Sync()` + `os.Rename` |
| SLF4J + MDC | `log/slog` with `.With("requestId", …)` |

## Questions to test yourself

1. Why does `node.New` bind listeners instead of `Run`? What would go wrong otherwise?
2. A client sends `{"status":"draining"}{"status":"active"}`. What happens, and which line stops it?
3. Why does `readFrame` check the length before calling `make`?
4. A UDP ping's reply is lost and the client retries. Is that safe? When wouldn't it be?
5. Why does the page token for `ListFiles` only work because of Week 3?
6. What would happen if `Bus.Publish` used a blocking send?
7. Why must the temp file be in the same directory as the target?
8. Two uploads race on one name. How do the registry and the disk stay in agreement?
9. Why ES256 instead of HS256 for tokens in this design?
10. A node restarts and its heartbeat goes back to 0. Why do its peers still accept it?
11. node1 expires node3, then node2 gossips node3's old record. Why isn't node3 re-added?
12. Two nodes write different content to `shared.txt` in the same millisecond. Which wins, and is it the same answer on every node?

(Answers: Weeks 1, 2, 4, 4, 5, 6, 7, 7, 9, 10, 10, 10.)

## Where to go next

- Replace last-writer-wins with version vectors and keep conflict copies.
- Add tombstones so deletes propagate (the same 'remember the dead' idea as membership).
- Swap long-lived dev certs for short-lived ones issued automatically.
- Run `go test -bench` on storage and gossip, then try 10 nodes in Compose and watch the convergence time.
- Read: *Designing Data-Intensive Applications* (Kleppmann), chapters 5, 8 and 9; the SWIM paper (Das et al., 2002) for gossip failure detection; RFC 8725 (JWT best practices).
