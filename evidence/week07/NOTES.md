# Week 7 checkpoint: operating-system support and concurrency

- Tag: `week07`
- Requirement: concurrent file reads and writes confined to one directory, bounded size, SHA-256, no partial visibility (temporary file plus atomic replace).

## Storage invariants and tests

| Invariant | Test |
|---|---|
| Names cannot escape the storage directory | `TestUnsafeNamesRejected` |
| Oversize input is aborted and leaves nothing behind | `TestOversizeAbortsAndLeavesNothing` |
| Readers never see a partial write | `TestConcurrentReadersNeverSeePartialWrites` |
| Registry metadata matches what is on disk | `TestConcurrentUploadsKeepRegistryAndDiskConsistent` |
| Leftover temporary files are removed on reopen | `TestReopenRebuildsMetadataAndRemovesTemps` |

Write path: create a temporary file in the same directory, copy through a size limit while hashing, fsync, then rename over the final name. The SHA-256 is of the bytes actually written, not a client claim. If the client sends `X-Content-SHA256` and it does not match, the upload is refused (422 `integrity_mismatch`) and the previous version stays intact.

## Evidence

`go-test-race.txt`: storage and file tests under `-race` with no data race reported. A green run without `-race` is not enough for the concurrency claim.

Known issue carried from Week 6: two `internal/node` shutdown tests fail intermittently (`stop http: context deadline exceeded`), mostly under `-race` and once in a full non-race run in this capture. This is a shutdown timeout, not a data race. Not yet fixed.
