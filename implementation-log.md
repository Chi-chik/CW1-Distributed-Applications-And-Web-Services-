# CW2 implementation log (100872005)

Focus: Weeks 6 to 10, building on the submitted CW1 foundation. CW1 history and the CW1 AI-use statement remain in the CW1 submission.

## Continuity from CW1

CW2 continues `https://github.com/Chi-chik/CW1-Distributed-Applications-And-Web-Services-` from tag `final-cw1` (`9d362ea8d63eb34e6b533ac48f40deb0aba45931`) on the `cw2` branch. The submitted `go.sum` already had the correct `google.golang.org/genproto/googleapis/rpc` checksum (`h1:e7S5W7MGGLaSu8j3YjdezkZ+m1/Nm0uRVRMEMGk26Xs=`), so a clean `go mod download` succeeds.

## 26 Dec 2026: Week 6 (`week06`)

Added `internal/events.Bus` (channel-based publish/subscribe), REST `GET /v1/events` (Server-Sent Events) and `GET /v1/diagnostics`. Delivery is at-most-once with drop-on-full back-pressure; the registry publishes after releasing its lock. Reasoning in `learning/week06.md`; evidence in `evidence/week06/`.

Problems recorded this week:

- **Middleware hid `Flush`:** the logging middleware wraps `ResponseWriter`, so `http.ResponseController` could not reach `Flush` and SSE produced no events. Fixed with `Unwrap()` on the wrapper.
- **Shutdown waited on open streams:** `http.Server.Shutdown` does not cancel handler contexts, so an open SSE stream held shutdown. Fixed with `RegisterOnShutdown` closing a `Stopping` channel the stream handler watches.
- **Intermittent `-race` failure (open):** `TestEventStreamToTwoClients` and the CW1 `TestIntegratedTwoNodeFlowOverREST` fail in roughly a quarter to a third of `-race` runs with `stop http: context deadline exceeded`; without `-race` both passed 20 of 20. Likely cause: `Shutdown` waiting on connections the test client still holds open, within the 2 s test shutdown window. To fix next.

## Feedback acted upon

None received for CW2.

## AI use

26 December 2026: Cursor (Grok 4.7) was used to apply the Week 6 changes onto `final-cw1` and run `go test`. The Week 6 Go code and tests are the existing CW2 implementation, checked against the captured command output. Claude (Anthropic) was used to re-create the Week 6 commit under my CW1 author identity, run the Week 6 tests on a clean copy (`evidence/week06/go-test.txt`, unedited output), measure the intermittent `-race` failure, and draft this log and `evidence/week06/NOTES.md`. I remain responsible for explaining all of this code in the viva.
