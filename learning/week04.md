# Week 4: talking over raw sockets (TCP and UDP)

## What was built

`internal/ipc` carries one **versioned JSON envelope** over two transports:

```
TCP:  [ uint32 big-endian length ][ {"v":1,"type":"ping","id":"…","from":"node1",…} ]
UDP:  one envelope per datagram, max 1200 bytes
```

Both node transports feed one dispatcher (`node.handleMessage`), which answers `ping` with `pong`, `heartbeat` with `ack` and `echo` with `echo_reply`. A message from a registered peer refreshes its `lastSeen` in the registry, which is the first time two parts of the system feed each other. `cmd/p2pctl` is a small client for poking at it.

```
make run1   # terminal 1
make run2   # terminal 2
go run ./cmd/p2pctl tcp-ping -addr 127.0.0.1:7082 -from node1
go run ./cmd/p2pctl udp-ping -addr 127.0.0.1:7081 -attempts 3
```

TCP and UDP share port 7081. That works because they're separate protocol namespaces in the kernel. People are often surprised by it.

## TCP versus UDP: the comparison that matters

| | TCP | UDP |
|---|---|---|
| **Reliability** | Kernel retransmits lost segments; you get the bytes or an error | Datagrams can vanish silently. Our client retries (3 attempts, split deadline) |
| **Ordering** | Byte stream arrives in order | Each datagram is independent; they can arrive out of order or duplicated |
| **Message boundaries** | None. `Write("ab"); Write("cd")` can arrive as `"abcd"` or `"a"`,`"bcd"`. **You must frame** | Built in. One `WriteTo` = one datagram = one `ReadFrom` |
| **Overhead** | 3-way handshake before the first byte, plus connection state on both ends | No setup; one packet out, one back |
| **Size** | Unbounded stream (we cap frames at 64 KiB) | Must fit a packet. We cap at 1200 bytes to avoid IP fragmentation |
| **Failure signal** | Dial error or read error | Often just silence, so timeouts are the main signal |
| **Good for** | Requests that must arrive, file transfer, RPC (gRPC runs on it) | Heartbeats, discovery, anything where a late answer is worthless |

## Decisions worth understanding

**Length-prefix framing, checked before allocating.** `readFrame` reads the 4-byte header, checks it against the 64 KiB limit, and only *then* allocates. A hostile header claiming 4 GiB costs 4 bytes, not 4 GiB of memory. The test sends a 1 GiB header to prove it.

**Two kinds of bad input, two responses.** If a frame is well delimited but its JSON is bad, the stream is still in sync: reply with an error and keep the connection. If the *framing* is broken (oversize or truncated), the server can't find the next boundary, so it replies once and closes. Telling these apart is the key to robust stream protocols.

**Deadlines on every socket operation.** The server sets an idle read deadline per message, so a silent client gets reclaimed. The client takes its deadline from the `context`. For cancellation (not just timeouts), `context.AfterFunc` sets the deadline to the past, which forces a blocked `Read` to return straight away. In Java you'd use `Socket.setSoTimeout` plus closing the socket from another thread. Same idea, different wiring.

**A flaky test that taught something.** The first run of `TestTCPClientTimesOutAgainstSilentServer` failed: the error was `i/o timeout`, not `context.DeadlineExceeded`. The socket deadline and the context timer are two clocks, and the socket fired microseconds first. `ctxErr` now normalises that. If you see a timing test fail once in ten runs, don't add a sleep. Find the second clock.

**UDP retries assume idempotency.** If the reply is lost, the server has already processed the request once, and the retry processes it again. That's harmless for `ping` and `heartbeat`, but dangerous for 'transfer £10'. Retrying non-idempotent operations over UDP needs request IDs and server-side deduplication.

**Connected UDP sockets report refused ports.** `p2pctl udp-ping` against a closed port failed in 0 s with `connection refused`. That's the kernel delivering an ICMP 'port unreachable' to a `Dial`ed UDP socket. An unconnected socket (`ListenPacket` + `WriteTo`) would just have waited for the timeout.

**No reply to oversize or unauthenticated garbage over UDP.** A small spoofed request that triggers a big reply is a UDP amplification attack. Oversize datagrams are dropped silently, and error replies are always smaller than the request.

**Failed starts leak nothing.** `node.New` now binds three sockets. If the third fails, a deferred cleanup closes the first two. The test proves it by rebinding the HTTP port after a failed start. **Shutdown** stops components in reverse order and waits on a `WaitGroup` for every serve goroutine, so `Run` returning really does mean nothing is still running.

**Fault injection.** `UDPServer.Drop` lets a test discard the first datagram. That turns 'our retry policy works' from a claim into evidence.

## Learning to keep

1. TCP is a byte stream, not a message stream. Framing is your job.
2. Check sizes before you allocate. Every length field from the network is an attack surface.
3. Every network call needs a deadline. Cancellation needs a way to interrupt blocked I/O.
4. With UDP, silence is the normal failure mode, so design around timeouts and idempotent retries.
5. When a timing test is flaky, look for two clocks disagreeing.
