# Week 1: a node that starts, reports health and stops cleanly

## What was built

`cmd/node` is the entry point. `internal/config` turns flags and environment variables into a validated `Config`. `internal/node` binds the HTTP listener, serves `GET /healthz`, and shuts down when it receives SIGINT or SIGTERM.

```
cd source
make check            # go vet + go test
make run1             # node1 on 127.0.0.1:8081
curl -s localhost:8081/healthz
```

## Decisions worth understanding

**Bind in `New`, serve in `Run`.** `net.Listen` happens before the node counts as started. An occupied port becomes a normal startup error with exit code 1, so you never get a half-started process that logs 'started' and then dies. In Spring Boot the container does this for you. In Go you choose where it happens, and binding early is the choice that makes failures predictable.

**Exit codes carry meaning.** 2 means bad configuration (fix your command), 1 means runtime failure (check the environment). Scripts and Docker restart policies can act on that difference.

**`signal.NotifyContext` turns OS signals into a `context.Context`.** This is the Go idiom you'll see everywhere. Cancellation flows down through contexts, rather than through flags or interrupts like Java's `Thread.interrupt()`. Ctrl+C sends SIGINT and `docker stop` sends SIGTERM, and both cancel the same context.

**Shutdown gets its own context.** By the time we shut down, the parent context is already cancelled. So `Shutdown` gets a fresh `context.WithTimeout` that bounds how long in-flight requests have to drain. If you reuse the cancelled context, shutdown aborts immediately.

**Server timeouts are not optional.** A bare `http.Server{}` has no read timeout, so one slow client can hold a connection open for ever (slowloris). `ReadHeaderTimeout` is the one people forget.

**Go 1.22 method patterns.** `mux.Handle("GET /healthz", ...)` makes the standard library answer 405 Method Not Allowed for anything else, with an `Allow` header. You don't need a third-party router any more.

**Validation collects every error.** `errors.Join` reports all config problems in one go instead of making you fix them one at a time.

## Java-to-Go translation

| Java habit | Go equivalent here |
|---|---|
| `@Value` / Spring config binding | `flag.FlagSet` + env fallback, explicit |
| Checked exceptions | `error` return values, wrapped with `%w` |
| `Logger` (SLF4J) | `log/slog`, structured JSON to stderr |
| JUnit + MockMvc | `testing` + `httptest.NewRecorder` |

## Learning to keep

1. Fail at the boundary. Validate config and bind ports before declaring yourself started.
2. Every network server needs explicit timeouts and a bounded shutdown.
3. A context is the cancellation tree for the whole process. Pass it down and respect it.
4. Inject time (`now func() time.Time`) so tests can be deterministic.

## Try this

Start node1, then start a second node on the same port and read the error. Send a POST to `/healthz` with `curl -i -X POST` and look at the `Allow` header.
