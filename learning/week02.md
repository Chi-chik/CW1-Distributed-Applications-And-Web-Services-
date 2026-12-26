# Week 2: a REST resource that refuses bad input without breaking

## What was built

`GET /v1/node` returns this node's state. `POST /v1/node/status` changes it (`active`, `draining`, `maintenance`). The interesting part isn't the two endpoints. It's the plumbing every later endpoint reuses:

- `decodeJSON` enforces the request contract: media type, size cap, no unknown fields, exactly one JSON object.
- `writeError` gives one error shape everywhere: `{"error":{"code","message","requestId"}}`.
- `withCommon` adds a request ID, security headers, panic recovery and one access-log line per request.
- `state.Registry` owns the data. Handlers call its methods and never touch fields directly.

```
curl -s -X POST localhost:8081/v1/node/status \
  -H 'Content-Type: application/json' -d '{"status":"draining","reason":"upgrade"}'
```

## Status code choices (and why)

| Situation | Code | Reason |
|---|---|---|
| Success, representation returned | 200 | Status change returns the new state, so the client needn't GET again |
| Not JSON / no Content-Type | 415 | The body may be fine; the declared format is wrong |
| Malformed JSON, unknown field, wrong type | 400 | The request can't be parsed into the contract |
| Parses fine but value is wrong (`"sleepy"`) | 422 | Syntax OK, semantics not. Separating 400 from 422 tells clients whether to fix serialisation or business input |
| Body over 64 KiB | 413 | `http.MaxBytesReader` stops reading at the cap, so a 1 GB body never reaches memory |
| Unknown path / wrong method | 404 / 405 | 405 includes an `Allow` header |
| Anything unexpected | 500 | Generic message only. Details go to the log, never to the client |

## Decisions worth understanding

**`DisallowUnknownFields` is a security and correctness choice.** Without it, `{"status":"draining","admin":true}` succeeds silently, and a typo like `"staus"` gets ignored instead of reported. Strict decoding makes the contract explicit.

**The second `Decode` call.** `json.Decoder` stops after the first value, so `{...}{...}` would be accepted. Decoding again and expecting `io.EOF` closes that gap. This is one of those details that separates a 3/4 from a 4/4 in assessed work, and production bugs come from it too.

**Validate, then lock, then write.** `SetStatus` checks everything before taking the mutex. A rejected request can't leave state half-changed. The table-driven test proves it by comparing state before and after every rejection.

**The 405 trap.** The obvious way to get JSON 404s is a catch-all `"/"` route. But with the Go 1.22 mux, `"/"` matches every path, so `DELETE /v1/node` gets routed there and comes back 404 instead of 405. The fix wraps the mux and rewrites its own plain-text 404/405 replies into JSON. You only find this kind of thing by writing the negative test first.

**Don't echo untrusted request IDs blindly.** A client-supplied `X-Request-ID` containing a newline could forge log lines (log injection). It's only reused if it matches `^[A-Za-z0-9-]{1,64}$`.

## Java-to-Go translation

| Spring | Here |
|---|---|
| `@RestControllerAdvice` + `@ExceptionHandler` | `writeError` with `errors.Is`/`errors.As` |
| `FAIL_ON_UNKNOWN_PROPERTIES` (Jackson) | `dec.DisallowUnknownFields()` |
| `spring.servlet.multipart.max-request-size` | `http.MaxBytesReader` |
| Servlet `Filter` chain | handler-wrapping middleware (`withCommon`) |

## Learning to keep

1. Design the error contract before the happy path. Clients depend on it more than you think.
2. Sentinel errors in the domain layer (`state.ErrInvalid`), protocol mapping at the edge. The same sentinels will become gRPC status codes in Week 5.
3. Table-driven tests are the Go way to cover many negative cases cheaply.
4. Every input is bounded: body size, field length, request ID format.
