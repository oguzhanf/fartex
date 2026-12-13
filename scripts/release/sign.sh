#!/usr/bin/env bash
# Signs SHA256SUMS with minisign. This script never makes a key. The owner holds
# the secret key offline and gives its path in FARTEX_MINISIGN_KEY when it runs.
#
#   FARTEX_MINISIGN_KEY=/path/to/minisign.key scripts/release/sign.sh RELEASE_DIR
set -euo pipefail
[ "$#" -eq 1 ] || { echo 'usage: FARTEX_MINISIGN_KEY=KEYFILE scripts/release/sign.sh RELEASE_DIR' >&2; exit 2; }
dir=$1
[ -f "$dir/SHA256SUMS" ] || { echo "sign.sh: $dir/SHA256SUMS does not exist" >&2; exit 1; }
if [ -z "${FARTEX_MINISIGN_KEY:-}" ]; then
    echo 'sign.sh: FARTEX_MINISIGN_KEY is not set. The release stays unsigned. The secret key is held offline by the owner; this script does not create one.' >&2
    exit 3
fi
[ -f "$FARTEX_MINISIGN_KEY" ] || { echo 'sign.sh: the key file does not exist' >&2; exit 1; }
command -v minisign >/dev/null 2>&1 || { echo 'sign.sh: minisign is not installed (https://jedisct1.github.io/minisign/)' >&2; exit 1; }
minisign -S -s "$FARTEX_MINISIGN_KEY" -m "$dir/SHA256SUMS" -x "$dir/SHA256SUMS.minisig"
echo "Signed: $dir/SHA256SUMS.minisig. Verify with the public key: minisign -V -P PUBLIC_KEY -m $dir/SHA256SUMS"
