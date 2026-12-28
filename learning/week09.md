# Week 9: secure web services (TLS, mutual TLS and JWT)

## What was built

| Path | Protection | Who proves what |
|---|---|---|
| Client → REST | TLS 1.3 + JWT bearer token | Server proves identity with its cert; client proves authority with a token |
| Node ↔ node gRPC | Mutual TLS | Both sides present CA-signed certs; client checks the server is *the node it meant* |
| Node ↔ node TCP | Mutual TLS + `from` = cert identity | Same, plus the message can't claim to be someone else |
| UDP | Plaintext, state-free | Answers pings; never changes state |

Security is **on by default**. A node refuses to start without CA, cert, key and JWT public key, and refuses a certificate whose identity isn't its own node ID. `-insecure` exists for the CW1 demos and logs a warning at startup.

```
scripts/gen-certs.sh
docker compose up -d --build
TOKEN=$(go -C source run ./cmd/p2pctl token -signing-key ../certs/jwt-signing-key.pem -role writer)
curl --cacert certs/ca.pem -H "Authorization: Bearer $TOKEN" https://localhost:8081/v1/node
```

Evidence: `docs/evidence/week09-security.txt`. Threat analysis: `docs/threat-model.md`.

## Decisions worth understanding

**Identity is the certificate.** Each node cert has `CN = node1` and `DNS SAN = node1` (plus `localhost` and `127.0.0.1` for local tooling and health checks). When node1 calls node2, it sets `ServerName: "node2"`, so Go's TLS stack checks that the certificate presented is *for node2*, not just 'signed by our CA'. The evidence shows the failure when it isn't: `certificate is valid for node2, localhost, not node1`. CA trust without a name check would let *any* node impersonate *any other*.

**Mutual TLS gives the server a verified caller identity.** The gRPC interceptor and TCP server read it from the handshake. TCP then rejects envelopes whose `from` disagrees with the certificate (`TestSecureRejectsUntrustedAndSpoofedPeers`). Authentication you don't *use* for authorisation is half a control.

**ES256, not HS256.** With HMAC (HS256), every verifier holds the same secret it would need to *sign*, so a compromised node could mint writer tokens. With ES256, nodes hold only the public key. The private key never leaves the operator's machine, and Compose never mounts it.

**Pin the algorithm.** `jwt.WithValidMethods([]string{"ES256"})` blocks two famous attacks, both tested:
- `"alg":"none"`: an unsigned token that naive libraries accept.
- *Key confusion*: an attacker signs with HS256 using your **public** key as the HMAC secret. A verifier that picks its algorithm from the token header would accept it.

**Every claim checked explicitly:** signature, `iss`, `aud`, `exp` (required), `nbf`, `iat` (required), lifetime ≤ 1 h, a known role and a non-empty `sub`. 30 s leeway allows for clock skew. The operator CLI also refuses to mint tokens longer than 1 h.

**Errors that help users but not attackers.** The response says `invalid bearer token`. The log says *why* (expired, bad signature, wrong audience). 401 carries `WWW-Authenticate: Bearer` as RFC 6750 requires. 403 means 'we know who you are; you can't do this'.

**TLS 1.3 only.** There's no cipher-suite configuration to get wrong, forward secrecy always, and a faster handshake.

**Least-privilege key distribution.** Each container mounts the CA cert, *its own* cert and key, and the JWT public key, read-only. The CA key and JWT signing key stay in `certs/`, which is git-ignored and 0700. A side effect showed up in testing: mounting the whole `certs/` directory into a container failed with `permission denied`, because the 0700 directory protects even public files. Individual file mounts are the intended path.

**Abuse limits.** A per-client-IP token bucket (50 rps, burst 100) returns 429 with `Retry-After`. It slows token guessing and upload floods from one source. Its limits are in the threat model.

## Two subtleties the tests surfaced

1. **TLS 1.3 reports client-cert rejection late.** The client's `Dial` succeeds and the rejection arrives on the first *read*. Tests that only check `Dial` errors would pass when they shouldn't.
2. **Go's TLS client won't send a certificate the server's CA didn't sign.** With the rogue cert, the server logged 'client didn't provide a certificate', not 'bad certificate'. The result is the same (rejected), but the log line can mislead you while debugging.

## Learning to keep

1. Authenticate both ends between services, and verify the *name*, not just the CA.
2. Use asymmetric signatures when verifiers shouldn't be able to issue.
3. Pin algorithms and validate every claim explicitly.
4. Keep secrets out of the repo, the image and environment variables. Mount them read-only, least privilege.
5. Write the residual risks down. A threat model that claims zero risk is wrong.
