# Week 8 checkpoint: distributed objects and components

- Tag: `week08`
- Requirement: multi-stage Docker image and a Compose topology starting at least three isolated nodes, with identity, ports, storage and peers configured externally.

## What is in this tag

`Dockerfile` builds a static binary in a Go build stage and copies it into a distroless, non-root runtime image. `compose.yaml` defines three services (`node1`, `node2`, `node3`) from one image on a private bridge network. Identity and peers come from environment variables, each node has its own named data volume, host ports bind to 127.0.0.1 only, the root filesystem is read-only, all capabilities are dropped and `no-new-privileges` is set.

## Evidence

- `compose-config.txt`: `docker compose config` resolving this tag's `compose.yaml` (28 December 2026). It shows three distinct identities, separate volumes, the shared network and the hardening options.
- `go-test.txt`: `go vet` and `go test ./...` on this tag's source.

A live three-container run was captured on 26 December 2026 from the finished CW2 tree, not from this tag; it is in `evidence/final-acceptance/week08-compose.txt` (added with `final-cw2`).

Limitation: Docker Compose 2.17 rejects this tag's long-form `env_file` entry; that is fixed in `final-cw2`.
