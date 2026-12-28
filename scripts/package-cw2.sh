#!/usr/bin/env bash
# Package the CW2 submission as 100872005_6CC545_CW2.zip.
#
# Usage: scripts/package-cw2.sh [ref]     (default ref: final-cw2)
#
# The archive is exported from the tag with `git archive`, so it matches the
# tag exactly and never contains .git, .env, certificates, keys or build
# output from the working tree. repository.txt in the zip records the
# resolved commit hash. The zip is written next to the repository folder.
set -euo pipefail

STUDENT=100872005
NAME="${STUDENT}_6CC545_CW2"
REF="${1:-final-cw2}"

cd "$(dirname "$0")/.."
OUT="$(cd .. && pwd)/${NAME}.zip"

fail() { echo "package-cw2: $*" >&2; exit 1; }
warn() { echo "WARNING: $*" >&2; WARNINGS=$((WARNINGS + 1)); }
WARNINGS=0

command -v zip >/dev/null || fail "zip is not installed"
COMMIT="$(git rev-parse --verify --quiet "${REF}^{commit}")" || fail "no such tag or commit: $REF"
URL="$(git remote get-url origin 2>/dev/null | sed -e 's/\.git$//' -e 's#^git@github.com:#https://github.com/#')"
[ -n "$URL" ] || fail "no 'origin' remote"

# The tag must be on GitHub and point at the same commit, or the marker
# cannot check it.
if git ls-remote --exit-code --tags origin "refs/tags/${REF}" >/dev/null 2>&1; then
  REMOTE="$(git ls-remote --tags origin "refs/tags/${REF}^{}" "refs/tags/${REF}" | awk 'NR==1{print $1}')"
  [ "$REMOTE" = "$COMMIT" ] || [ "$(git rev-parse "${REMOTE}^{commit}" 2>/dev/null)" = "$COMMIT" ] ||
    warn "origin's ${REF} points at ${REMOTE}, not ${COMMIT}: push the tag before submitting"
else
  warn "${REF} is not a tag on origin (or origin is unreachable): push it before submitting"
fi

# The brief requires a private repository.
if command -v gh >/dev/null && VIS="$(gh repo view "$URL" --json visibility -q .visibility 2>/dev/null)"; then
  [ "$VIS" = "PRIVATE" ] || warn "repository visibility is ${VIS}; the brief requires PRIVATE with teaching-team access"
else
  warn "could not check repository visibility; make sure it is PRIVATE and the teaching team has access"
fi

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
DEST="$WORK/$NAME"
mkdir -p "$DEST"

# Export the tag, leaving out CW1-only submission files.
git archive --format=tar "$COMMIT" | tar -x -C "$DEST"
rm -f "$DEST/cw1-commentary.pdf" "$DEST/READ ME FIRST BEFORE REVIEWING CW1.txt" "$DEST/scripts/package-cw1.sh"

# repository.txt with the resolved hash.
cat > "$DEST/repository.txt" <<EOF
Repository:  ${URL}
Visibility:  private; read access granted to the 6CC545 teaching team
Branch:      cw2
Tag:         ${REF}
Commit:      ${COMMIT}
Packaged:    $(date -u +%Y-%m-%dT%H:%MZ) from ${REF} with scripts/package-cw2.sh

CW1 continuity: CW2 continues this repository from final-cw1
(9d362ea8d63eb34e6b533ac48f40deb0aba45931). Weekly tags:
$(for t in week06 week07 week08 week09 week10; do printf '  %-7s %s\n' "$t" "$(git rev-parse --verify --quiet "${t}^{commit}" || echo MISSING)"; done)
EOF

# Required contents (brief section 6.1).
for f in README.md repository.txt source/go.mod source/go.sum Dockerfile compose.yaml .env.example \
         scripts/gen-certs.sh cw2-report.pdf implementation-log.md \
         evidence/week06 evidence/week07 evidence/week08 evidence/week09 evidence/week10 evidence/final-acceptance \
         docs/api-and-protocols.md docs/threat-model.md docs/test-results.txt; do
  [ -e "$DEST/$f" ] || fail "required item missing from ${REF}: $f"
done
[ -e "$DEST/docs/architecture.pdf" ] || [ -e "$DEST/docs/architecture.png" ] || fail "docs/architecture.pdf|png missing"
for t in week06 week07 week08 week09 week10; do
  git rev-parse --verify --quiet "${t}^{commit}" >/dev/null || warn "tag ${t} does not exist"
done

# No secrets, keys, binaries or large files (test fixtures under testdata/ are allowed).
BAD="$(cd "$DEST" && find . \( -name '.env' -o -name '*.key' -o -name '*.pem' -o -name '*.p12' -o -path './certs/*' \) \
        -not -path '*/testdata/*' -print)"
[ -z "$BAD" ] || fail "secret-looking files in ${REF}:\n$BAD"
KEYS="$(grep -rIlE --exclude-dir=testdata --exclude-dir=testpki -e '-----BEGIN ([A-Z]+ )?PRIVATE KEY-----' "$DEST" || true)"
[ -z "$KEYS" ] || fail "a private key is embedded in: ${KEYS//$DEST\//}"
BIG="$(cd "$DEST" && find . -type f -size +5M -print)"
[ -z "$BIG" ] || warn "files over 5 MB: $BIG"
BIN=""
if command -v file >/dev/null; then
  while IFS= read -r f; do
    file -b "$f" | grep -qiE 'ELF|Mach-O|PE32' && BIN="$BIN ${f#$DEST/}"
  done < <(find "$DEST" -type f ! -name '*.sh' ! -name '*.go' ! -name '*.md' ! -name '*.txt' ! -name '*.pdf' ! -name '*.png')
fi
[ -z "$BIN" ] || fail "binaries in ${REF}: $BIN"

# Anonymous marking: student number, not name or personal paths. The name
# and email to look for come from the commit author, so they are not written
# into this script.
AUTHOR="$(git log -1 --format=%an "$COMMIT")"
EMAIL_USER="$(git log -1 --format=%ae "$COMMIT" | cut -d@ -f1)"
PAT="/Users/[A-Za-z]|/home/[a-z]+/"
[ -n "$AUTHOR" ] && PAT="$PAT|$AUTHOR"
[ -n "$EMAIL_USER" ] && PAT="$PAT|$EMAIL_USER"
HITS="$(grep -rIilE -e "$PAT" "$DEST" | sed "s#$DEST/##" | tr '\n' ' ' || true)"
[ -z "$HITS" ] || warn "possible name or personal path in: $HITS"

rm -f "$OUT"
(cd "$WORK" && zip -rqX "$OUT" "$NAME")

echo "wrote $OUT"
echo "  ref     ${REF} -> ${COMMIT}"
echo "  files   $(unzip -Z1 "$OUT" | grep -vc '/$')"
echo "  sha256  $( (command -v sha256sum >/dev/null && sha256sum "$OUT" || shasum -a 256 "$OUT") | cut -d' ' -f1)"
[ "$WARNINGS" -eq 0 ] || echo "${WARNINGS} warning(s) above: resolve them before submitting." >&2
