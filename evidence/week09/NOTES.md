# Week 9 checkpoint: secure development using web services

- Tag: `week09`
- Requirement: TLS on client-facing services, JWT bearer authentication on protected endpoints, certificate validation (preferably mutual TLS) between nodes, no `InsecureSkipVerify`, no committed private keys.

## Controls

- REST: TLS 1.3 only, server certificate signed by the development CA.
- gRPC and TCP between nodes: mutual TLS (`RequireAndVerifyClientCert`); the peer's certificate identity must equal its node ID.
- JWT: ES256 only; issuer, audience, expiry and role are checked explicitly. Two roles, `reader` and `writer` (writer includes reader).
- Abuse limit: per-client rate limit on the REST API.
- Secrets: certificates and keys are generated locally by `scripts/gen-certs.sh` into `certs/`, which is git-ignored; `.env.example` holds placeholders only.
- Threat analysis: `docs/threat-model.md`.

## Evidence

- `go-test.txt`: full test run, the security and authentication tests by name (missing, garbage, expired, wrong-issuer, wrong-audience, tampered, `alg: none` and HS256-confusion tokens; a reader trying to write; a client certificate from an untrusted CA, no client certificate, and a wrong server name), `-race` on the security package, and a search showing no `InsecureSkipVerify: true` in the source.
- `compose-config.txt`: `docker compose config` for this tag with placeholder `.env` (certificate mounts, TLS and JWT settings per node).

A live security run (CA-verified HTTPS, missing CA, rogue CA, 401/403/201) was captured on 26 December 2026 from the finished CW2 tree; it is in `evidence/final-acceptance/week09-security.txt` (added with `final-cw2`).
