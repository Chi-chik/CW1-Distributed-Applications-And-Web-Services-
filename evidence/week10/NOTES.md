# Week 10 checkpoint: peer-to-peer systems and final integration

- Tags: `week10` and `final-cw2` (same commit)
- Requirement: three-node discovery, secure verified transfer, deterministic conflict handling, one peer failure and recovery, with no central coordinator after bootstrap.

## Evidence

- `go-test.txt`: gossip and sync tests, tamper rejection on fetch, and `TestThreeNodeDiscoveryTransferConflictAndRecovery` (three in-process nodes: discovery, transfer, conflict, expiry, recovery).
- `week10-p2p-compose.txt`: the three-node Compose demo (`scripts/demo-cw2.sh`) captured on 26 December 2026 on the Mac from this tree.

| Step | Result in the Compose demo |
|---|---|
| Membership | each node sees the other two |
| Transfer | `report.txt` SHA-256 identical on node2 and node3 |
| Conflict | all three converge on one `shared.txt` hash |
| Failure | node3 expires from node1 and node2 |
| Recovery | node3 rejoins and receives `while-down.txt` |
| Rejects | 401 / 403 / 422 / 422 |

Known issue: intermittent shutdown-timeout failures in two `internal/node` tests, mostly under `-race`; see `docs/test-results.txt`.
