#!/usr/bin/env bash
# Sign a checksums.txt with the release's Ed25519 key: writes <file>.sig, the
# base64 of the raw signature, which `kite update --install` checks against
# the public key built into Kite (internal/update.ReleaseKey).
#
# KITE_RELEASE_SIGNING_KEY is the private key in PEM. Make a pair once with
#   openssl genpkey -algorithm ed25519 -out release.pem
#   openssl pkey -in release.pem -pubout -outform DER | tail -c 32 | base64
# the first is the secret KITE_RELEASE_SIGNING_KEY, the second the repository
# variable KITE_RELEASE_PUBLIC_KEY.
set -euo pipefail
file="${1:?usage: sign-checksums.sh <checksums.txt>}"
if [ -z "${KITE_RELEASE_SIGNING_KEY:-}" ]; then
  echo "KITE_RELEASE_SIGNING_KEY is not set: $file is not signed, and kite update --install will refuse this release" >&2
  exit 0
fi
key="$(mktemp)"
trap 'rm -f "$key"' EXIT
printf '%s\n' "$KITE_RELEASE_SIGNING_KEY" > "$key"
openssl pkeyutl -sign -inkey "$key" -rawin -in "$file" | base64 -w0 > "$file.sig"
echo "signed $file"
