# Threat model

Scope: a closed development network of three or more nodes, synthetic data only, never exposed to the internet. Method: list the assets, the attackers and the trust boundaries, then walk STRIDE across each boundary.

## Assets

| Asset | Why it matters |
|---|---|
| File content and its integrity | The service's purpose; corruption must be detected, not propagated |
| Node identity (certificate + key) | Whoever holds node2's key *is* node2 to every peer |
| JWT signing key | Whoever holds it can mint writer tokens |
| Membership view | Poisoning it redirects traffic or hides live peers |
| Availability | Nodes must keep serving when one peer or client misbehaves |

## Trust boundaries

```
 operator/curl ──(1) HTTPS + JWT──► node REST
 node ◄──(2) mutual TLS: gRPC + TCP──► node
 anyone on LAN ──(3) UDP (plaintext)──► node
 host filesystem ──(4) read-only mounts──► container (/certs, /data volume)
```

## STRIDE

| Threat | Boundary | Control | Evidence |
|---|---|---|---|
| **S**poofing a client | 1 | ES256 JWT: algorithm pinned, signature, `iss`, `aud`, `exp`, `iat` required, max 1 h lifetime | `TestTokenRejections` (15 cases incl. `alg:none`, HS256 key confusion); week09 evidence 401s |
| Spoofing a node | 2 | Mutual TLS against one CA; client verifies server **name = peer ID**; server extracts caller ID from verified cert | `TestMutualTLSRejections`; rogue-CA and wrong-name evidence |
| Spoofing a sender inside a valid TLS session | 2 | Envelope `from` must equal the certificate identity, otherwise rejected | `TestSecureRejectsUntrustedAndSpoofedPeers` |
| Spoofing over UDP | 3 | UDP never changes state in secure mode (it answers pings only) | `handleUDP` |
| **T**ampering in transit | 1, 2 | TLS 1.3 only | `MinVersion: tls.VersionTLS13` |
| Tampering with file content | 2, storage | SHA-256 computed from received bytes, compared before atomic commit | Week 7 tests; Week 10 integrity test |
| **R**epudiation | 1 | Structured log line per request with request ID, subject, role; audit event log | `withCommon`, `audit-log` subscriber |
| **I**nformation disclosure | 1 | 500s return a generic message; auth failures don't reveal why (logged server-side) | `TestDomainErrorMapping`, `TestAuthMatrix` |
| Disclosure of keys | 4 | `certs/` git-ignored, dir 0700; nodes get only *their* key and the JWT **public** key; CA and signing keys never mounted | `compose.yaml`, `gen-certs.sh` |
| **D**enial of service | 1 | Per-IP token bucket (50 rps, burst 100), body/header/stream caps, server timeouts | `TestRateLimit`; limits in api doc |
| DoS between nodes | 2, 3 | Frame and datagram caps, connection cap (64), deadlines on every call, bounded gossip/sync fan-out | Week 4 and Week 10 tests |
| **E**levation of privilege | 1 | Two roles, checked per route; reader cannot write | `TestAuthMatrix` |
| Container escape impact | 4 | Non-root, read-only rootfs, all capabilities dropped, no-new-privileges | week08 evidence |

## Residual risks (accepted for this scope, with what would fix them)

1. **Bearer tokens can be replayed until they expire.** Mitigated by a 1-hour maximum lifetime and TLS. Fix: shorter TTLs with refresh, `jti` deny-list, or sender-constrained tokens (mTLS-bound, RFC 8705).
2. **No revocation.** A stolen node key works until the certificate expires (30 days). Fix: short-lived certificates (hours) issued automatically, or CRL/OCSP.
3. **A compromised node can lie about third parties in gossip.** mTLS limits the damage: it can't *impersonate* another node to anyone, because connecting to a fake address claiming to be node3 fails hostname verification. But it can advertise stale or bogus entries. Fix: signed membership records.
4. **UDP is unauthenticated.** It carries only pings and changes no state. Fix: DTLS, or drop UDP.
5. **Rate limiting is per IP and in-memory.** Clients behind one NAT share a bucket, and a distributed attacker isn't limited. It's a single-node control only.
6. **Dev key file permissions.** Node keys are 0644 inside a 0700 directory so uid 65532 can read them through bind mounts. Production would use a secret store (Docker/Kubernetes secrets, Vault) with proper ownership.
7. **The CA key lives on the developer's machine.** Production would use an offline root and an online intermediate.
8. **Deletes don't propagate** (Week 10), so a deleted file can be resurrected by sync. That's an integrity-of-intent issue rather than a security one, but it's worth knowing.
