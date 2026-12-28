# Week 7: files on disk, concurrency and the operating system

## What was built

`internal/storage.Store` keeps real file content in one directory per node (`-data`, default `data/<id>`). The REST layer switched from CW1's declared metadata to real content:

```
printf 'hello world' | curl -s -X PUT localhost:8081/v1/files/hello.txt \
  -H 'Content-Type: application/octet-stream' \
  -H 'X-Content-SHA256: b94d27b9934d3e08a52e52d7da7dabfac484efe37a5380ee9088f7ace2efcde9' --data-binary @-
curl -s localhost:8081/v1/files/hello.txt/content          # bytes back, with X-Content-SHA256 and ETag
curl -s -X DELETE localhost:8081/v1/files/hello.txt
```

## The write path, step by step

```
PUT body ──► LimitReader(max+1) ──► MultiWriter ──► .tmp-XXXX  (same directory)
                                         └──────► sha256
   size ok? hash matches X-Content-SHA256? ──no──► delete temp, 413 / 422
   fsync(temp) ──► chmod times ──► [lock] rename(temp, name) + update metadata [unlock] ──► fsync(dir)
```

## The five storage invariants (and the test that proves each)

| Invariant | How | Test |
|---|---|---|
| **Confinement** | Allow-listed names: no `/`, no leading `.`, no `..` | `TestUnsafeNamesRejected` |
| **Bounded size** | Read at most `max+1` bytes; the extra byte means 'too big', so stop | `TestOversizeAbortsAndLeavesNothing` (including an *infinite* stream) |
| **No partial visibility** | Write to temp, then `rename(2)`, which is atomic within one filesystem | `TestConcurrentReadersNeverSeePartialWrites` |
| **Metadata matches content** | Hash computed from bytes actually written; map updated under the same lock as the rename | Same test: every read's hash equals its metadata |
| **Crash cleanup** | Temp files are named `.tmp-*` and removed on startup | `TestReopenRebuildsMetadataAndRemovesTemps` |

## Decisions worth understanding

**Why the temp file must be in the same directory.** `rename` is only atomic within one filesystem. `/tmp` is often a different one (tmpfs), and then 'rename' quietly becomes copy-then-delete, which a reader can catch half done.

**Why `fsync` before `rename`.** Without it, the kernel can make the *rename* durable before the *data*. After a power cut you could have a visible file full of zeros. `fsync` on the directory afterwards makes the rename itself durable. (In Java: `FileChannel.force(true)` then `Files.move(..., ATOMIC_MOVE)`.)

**Why readers never see torn files.** On POSIX, an open file handle refers to an *inode*, not a name. When a writer renames a new file over the name, readers who already opened it keep reading the old inode to the end. That's why `Open` takes the metadata and the file handle under one read lock: the pair is guaranteed to describe the same bytes. *Windows behaves differently* (renaming over an open file fails), which is a real portability limit.

**Read-write locking rationale.** Hashing and writing, the slow part, happen *outside* the lock, so uploads of different files proceed in parallel. Only the rename and the map update (microseconds) take the write lock. Readers use the read lock and don't block each other. A semaphore caps concurrent writers at 8, so a burst of uploads can't exhaust file descriptors or disk bandwidth.

**Two resources, one order.** Storage (disk) and the registry (in-memory metadata for REST and gRPC) both describe files. Updating them as two separate steps races: upload A commits, upload B commits, B updates the registry, A updates the registry, and the registry now says A while the disk holds B. The fix is the `OnChange` hook, called *inside* storage's commit critical section, so the registry changes in exactly commit order. `TestConcurrentUploadsKeepRegistryAndDiskConsistent` fires 20 racing uploads and checks registry hash = disk hash = hash of the bytes. Lock order is always storage → registry, and never the reverse, so there's no deadlock.

**End-to-end integrity is optional but cheap.** If the client sends `X-Content-SHA256`, the server refuses to commit content that doesn't match (422 `integrity_mismatch`), and the previous version stays intact. The peer transfer planned for Week 10 is meant to use this same path.

**HTTP semantics.** `PUT /v1/files/{name}` is idempotent (same request, same result), so 201 on create and 200 on replace. Downloads carry a strong `ETag` (the hash), so `If-None-Match` gives 304 for free. A declared `Content-Length` over the limit is rejected before reading a single byte.

**Restart doesn't spam events.** Existing files are loaded into the registry *before* the event bus is wired, so a restart doesn't announce 100 'new' files.

**Measured:** `go test -bench . ./internal/storage` shows about 290 MB/s for 1 MiB writes including SHA-256 and two fsyncs.

## Learning to keep

1. Write to temp, fsync, rename. Burn this pattern in; it's how databases, package managers and editors avoid corrupt files.
2. Compute integrity data from the bytes you actually wrote, never from what the client claims.
3. Keep slow work outside locks, and the visible state change inside them.
4. When two stores describe one thing, update them in one critical section with a fixed lock order.
5. A concurrency claim needs a test that would fail if the claim were false, run under `-race`.
