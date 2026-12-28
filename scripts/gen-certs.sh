#!/usr/bin/env bash
# Generates DEVELOPMENT security material into ./certs (git-ignored):
#   ca.pem / ca-key.pem             private CA that signs every node cert
#   node1..3.pem / -key.pem         node certs: CN + DNS SAN = node ID, plus localhost/127.0.0.1;
#                                   EKU serverAuth+clientAuth (used for TLS *and* mutual TLS)
#   operator.pem / -key.pem         client cert for p2pctl
#   jwt-signing-key.pem             ES256 private key: mints tokens; stays on the operator's machine
#   jwt-public.pem                  ES256 public key: the only JWT material nodes receive
#   rogue-ca.pem, rogue-node2.pem   a second, untrusted CA + cert for negative tests
#
# Usage: scripts/gen-certs.sh [node ids...]     (default: node1 node2 node3)
# Never use these in production; never commit them.
set -euo pipefail
cd "$(dirname "$0")/.."
OUT=certs
if [ $# -gt 0 ]; then NODES=("$@"); else NODES=(node1 node2 node3); fi
DAYS=30

umask 077                      # everything created below is private by default
mkdir -p "$OUT" && chmod 700 "$OUT"
cd "$OUT"

ec_key() { openssl ecparam -name prime256v1 -genkey -noout | openssl pkcs8 -topk8 -nocrypt -out "$1"; }

issue() {  # issue <ca-prefix> <id>
  local ca=$1 id=$2
  ec_key "$id-key.pem"
  openssl req -new -key "$id-key.pem" -subj "/CN=$id" -out "$id.csr" 2>/dev/null
  cat > "$id.ext" <<EXT
basicConstraints=critical,CA:FALSE
keyUsage=critical,digitalSignature
extendedKeyUsage=serverAuth,clientAuth
subjectAltName=DNS:$id,DNS:localhost,IP:127.0.0.1
EXT
  openssl x509 -req -in "$id.csr" -CA "$ca.pem" -CAkey "$ca-key.pem" -CAcreateserial \
    -days $DAYS -sha256 -extfile "$id.ext" -out "$id.pem" 2>/dev/null
  rm -f "$id.csr" "$id.ext"
}

newca() {  # newca <prefix> <CN>
  ec_key "$1-key.pem"
  openssl req -x509 -new -key "$1-key.pem" -subj "/CN=$2" -days $DAYS -sha256 \
    -addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign,cRLSign" -out "$1.pem" 2>/dev/null
}

newca ca "p2pfs development CA"
for n in "${NODES[@]}"; do issue ca "$n"; done
issue ca operator

ec_key jwt-signing-key.pem
openssl ec -in jwt-signing-key.pem -pubout -out jwt-public.pem 2>/dev/null

# Negative-test material: a CA nobody trusts, issuing a cert that *claims* node2.
newca rogue-ca "rogue CA"
ec_key rogue-node2-key.pem
openssl req -new -key rogue-node2-key.pem -subj "/CN=node2" -out r.csr 2>/dev/null
printf 'extendedKeyUsage=serverAuth,clientAuth\nsubjectAltName=DNS:node2,DNS:localhost,IP:127.0.0.1\n' > r.ext
openssl x509 -req -in r.csr -CA rogue-ca.pem -CAkey rogue-ca-key.pem -CAcreateserial -days $DAYS -sha256 -extfile r.ext -out rogue-node2.pem 2>/dev/null
rm -f r.csr r.ext *.srl

# Containers run as uid 65532 and read node keys through bind mounts, so node
# keys are made group/other-readable. The 0700 directory is what protects them
# on this machine. The CA key and JWT signing key stay 0600: they never leave.
chmod 644 *.pem
chmod 600 ca-key.pem rogue-ca-key.pem jwt-signing-key.pem operator-key.pem
echo "Generated in $(pwd):"; ls -l
