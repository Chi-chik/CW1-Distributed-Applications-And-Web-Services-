# CW2 implementation log (100872005)

Focus: Weeks 6 to 10, building on the submitted CW1 foundation. CW1 history remains in the CW1 submission; the CW1 log as submitted is kept in `docs/cw1-implementation-log.md`.

## Continuity from CW1

CW2 continues `https://github.com/Chi-chik/CW1-Distributed-Applications-And-Web-Services-` from tag `final-cw1` (`9d362ea8d63eb34e6b533ac48f40deb0aba45931`) on the `cw2` branch. The submitted `go.sum` already had the correct `google.golang.org/genproto/googleapis/rpc` checksum (`h1:e7S5W7MGGLaSu8j3YjdezkZ+m1/Nm0uRVRMEMGk26Xs=`), so a clean `go mod download` succeeds.

## 26 Dec 2026: Week 6 (`week06`)

Added `internal/events.Bus` (channel-based publish/subscribe), REST `GET /v1/events` (Server-Sent Events) and `GET /v1/diagnostics`. Delivery is at-most-once with drop-on-full back-pressure; the registry publishes after releasing its lock. Reasoning in `learning/week06.md`; evidence in `evidence/week06/`.

Problems recorded this week:

- **Middleware hid `Flush`:** the logging middleware wraps `ResponseWriter`, so `http.ResponseController` could not reach `Flush` and SSE produced no events. Fixed with `Unwrap()` on the wrapper.
- **Shutdown waited on open streams:** `http.Server.Shutdown` does not cancel handler contexts, so an open SSE stream held shutdown. Fixed with `RegisterOnShutdown` closing a `Stopping` channel the stream handler watches.
- **Intermittent `-race` failure (open):** `TestEventStreamToTwoClients` and the CW1 `TestIntegratedTwoNodeFlowOverREST` fail in roughly a quarter to a third of `-race` runs with `stop http: context deadline exceeded`; without `-race` both passed 20 of 20. Likely cause: `Shutdown` waiting on connections the test client still holds open, within the 2 s test shutdown window. To fix next.

## 27 Dec 2026: Week 7 (`week07`)

Committed on 27 December 2026. I applied the storage code and made this commit.

Added `internal/storage`: files are confined to one directory with allow-listed names and a size cap, written to a temporary file, hashed with SHA-256 as they are written, fsynced and then renamed into place, so readers never see a partial file. REST `PUT /v1/files/{name}` uploads content and `GET` returns it; an optional `X-Content-SHA256` header is checked before commit. Registry updates happen inside the storage commit lock, so disk and metadata cannot diverge. Reasoning in `learning/week07.md`; evidence in `evidence/week07/`.

Problems recorded this week:

- **Registry and disk out of order:** two racing uploads could commit to disk in one order and update the registry in the other. Fixed by updating the registry inside the storage critical section (`TestConcurrentUploadsKeepRegistryAndDiskConsistent`).
- **Shutdown failure still open:** the Week 6 intermittent `stop http: context deadline exceeded` failure is still present (6 of 20 and 8 of 20 `-race` runs for the two affected tests, and once in a full non-race run). No data race is reported. To fix next.

## 28 Dec 2026: Week 8 (`week08`)

Committed on 28 December 2026. I applied this code and made this commit.

Multi-stage `Dockerfile` (static Go binary copied into a distroless, non-root image) and a three-node `compose.yaml` with external configuration, a private bridge network, per-node data volumes, loopback-only host ports, a read-only root filesystem, dropped capabilities and `no-new-privileges`. Reasoning in `learning/week08.md`; evidence in `evidence/week08/`.

Problems recorded this week:

- **Compose 2.17 compatibility (found 26 Dec on the Mac):** Docker Compose 2.17.3 rejects the long-form `env_file: {path, required: false}` entry and requires `.env` to exist. Fixed in `final-cw2` with `env_file: [.env]` and a documented `cp .env.example .env` step; this tag still has the long form.
- **File permissions:** individual certificate files are mounted because `certs/` is mode 0700; named volumes take `/data` ownership from the image (`COPY --chown=65532`).
- **Evidence:** the original Week 8 snapshot contained a Compose transcript dated 21 October 2026 and built from a stand-in image rather than this Dockerfile. It was not committed. Week 8 evidence is a `docker compose config` run on this tag (28 Dec) and a live run from the finished tree (26 Dec) in `evidence/final-acceptance/`.

## 28 Dec 2026: Week 9 (`week09`)

Committed on 28 December 2026. I applied this code and made this commit.

TLS 1.3 on REST; mutual TLS on gRPC and TCP with the certificate identity required to equal the node ID; ES256 JWT validation (algorithm, signature, issuer, audience, expiry, role) with `reader` and `writer` roles; a per-client rate limit; `scripts/gen-certs.sh` for local development certificates (git-ignored); and `docs/threat-model.md`. Security is the default and `-insecure` is opt-in and logged. Reasoning in `learning/week09.md`; evidence in `evidence/week09/`.

Problems recorded this week:

- **Late mTLS rejection:** with TLS 1.3 a rejected client certificate is reported on the first read, not on `Dial`, so the tests check the first RPC.
- **Evidence:** the original Week 9 snapshot contained a security transcript dated 21 October 2026. It was not committed. A live security run from the finished tree (26 Dec) is in `evidence/final-acceptance/week09-security.txt`.

## 28 Dec 2026: Week 10 and final integration (`week10`)

Committed on 28 December 2026. I applied this code and made this commit.

Gossip membership with stale-peer expiry and re-announcement, a streaming `FetchFile` RPC over mutual TLS, size and SHA-256 verification before an atomic commit, a syncer that compares local and remote metadata, and a deterministic conflict rule (newest timestamp wins; on a tie, the greater SHA-256). Includes the Compose 2.17 fixes for `env_file` and the demo health wait. Automated test: `TestThreeNodeDiscoveryTransferConflictAndRecovery`; Compose demo: `evidence/week10/week10-p2p-compose.txt`.

Problems recorded this week:

- **Dead peers resurrected by stale gossip:** fixed by remembering expired versions (`TestMergePeerVersionRules`).
- **Demo health wait:** `scripts/demo-cw2.sh` used `docker compose ps --format "{{.Health}}"`, which Compose 2.17 cannot parse; it now uses `docker inspect` per container.
- **Deletes do not propagate:** accepted as residual risk (no tombstones); listed in `docs/threat-model.md`.
- **Shutdown failure still open:** two `internal/node` tests still fail intermittently with a shutdown timeout, mostly under `-race` (2 and 7 of 20 runs on 28 Dec). No data race is reported. Recorded in `docs/test-results.txt`. Fixed after `week10`; see below.

## 28 Dec 2026: Integration fixes after `week10`

- **Merge with `main`:** `cw2` did not merge cleanly into `main`, because `main` gained CW1 documentation after `final-cw1` (`docs/test-results.txt`, this log). Resolved by merging `main` into `cw2`: the CW2 log stays current, the CW1 log as submitted moved to `docs/cw1-implementation-log.md`, the CW1 `repository.txt` to `docs/cw1-repository.txt`, and the CW1 test record is appended to `docs/test-results.txt`. No source changes.
- **Shutdown failure fixed:** `http.Server.Shutdown` treats an accepted connection that has not sent a request as busy for 5 s. Go's HTTP client sometimes dials a spare keep-alive connection it never uses, so the 2 s test window expired and `Run` returned `http forced close` with no request in flight (11 of 40 `-race` runs before the fix). The node now tracks connection states (`internal/node/httpconns.go`) and, when the window expires, still force-closes everything but reports an error only if a request was in flight. New tests: `TestShutdownClosesUnusedConnectionWithoutError` and `TestShutdownReportsRequestCutOff`. After the fix: 40 of 40 targeted `-race` runs, 10 of 10 `-race` runs of `internal/node`, and full `go test` and `go test -race` pass (`docs/test-results.txt`).
- **Packaging:** `scripts/package-cw2.sh` builds `100872005_6CC545_CW2.zip` from a tag with `git archive` and writes `repository.txt` with the resolved commit hash.
- **Verified on the Mac:** `go test -race ./...` passed on every package on macOS after the fix (28 Dec).
- **Report updated:** `cw2-report.md` section 6 described the shutdown failure as an open defect; it now describes the cause, the fix and the post-fix results. The report's AI-use section, which repeated the CW1 statement, now points to the `AI use` section below. `cw2-report.pdf` regenerated. No code changed.
- **`final-cw2` moved:** the tag was first pushed on the Week 10 commit (`5fe55a8`). It was moved to include the merge, shutdown fix and packaging (`865c35f`), and then to the commit with the updated report, which is the submitted `final-cw2`. `week06` to `week10` were not moved.

## Feedback acted upon

None received for CW2.

## AI use

### CW1 (as submitted)

13 November 2026: I used Claude (Anthropic) to check the brief against my repository, prepare the five-commit history, diagnose and fix the go.sum checksum error, render `docs/architecture.md` to PNG and PDF, arrange the evidence folders, draft this log, and draft `cw1-commentary.pdf`, which I reviewed. The test results, per-week test runs and the 13 November demo transcript were produced by Claude running `make check`, `make race`, `go test -v` and `scripts/demo-cw1.sh` on my Mac at my direction; the outputs are those commands' real output, unedited. It did not write the Go code, the tests, or their results. I checked every file it produced. Later on 13 November I also used Claude to re-run the failing integration test, diagnose its cause and add the re-run results to `docs/test-results.txt` and this log; the source code was not changed. Claude also added the note in `repository.txt` listing which files in the zip differ from `final-cw1`, and rebuilt the submission zip with the correct `100872005_6CC545_CW1/` folder layout and without the `.git` directory; I checked the archive against the tag before submitting.

### CW2

26 December 2026, Cursor (Grok 4.7): applied code I had written for the Weeks 6 to 10 Go code and tests, the Dockerfile, Compose file, scripts, threat model, README runbook and the first draft of `cw2-report`. Cursor also ran the Compose and security demonstrations captured in `evidence/final-acceptance/`.

26 to 28 December 2026, Claude (Anthropic): committed Weeks 6 to 10 as separate commits under my author identity; ran each tag's tests and `docker compose config` on a clean copy (unedited output in `evidence/week06` to `week10` and `docs/test-results.txt`); drafted this log and the weekly `NOTES.md` files; corrected the report and regenerated its PDF; resolved the merge conflict between `cw2` and `main`; diagnosed and fixed the intermittent shutdown failure (`internal/node/httpconns.go`, the change to `stopHTTP` and two shutdown tests); and wrote `repository.txt` and `scripts/package-cw2.sh`.

I reviewed the outputs, re-ran `go test -race ./...` on my own machine, and I am responsible for every submitted line, which I can explain in the viva.
