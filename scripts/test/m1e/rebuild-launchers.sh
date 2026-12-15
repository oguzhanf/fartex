#!/usr/bin/env bash
# Rebuilds the five launchers and the test-hook launcher of an existing release
# folder from the current sources, with the digests of that folder's release.json.
# The images and the bundle are not rebuilt. For development of the launcher.
#   scripts/test/m1e/rebuild-launchers.sh RELEASE_DIR TEST_DIR
set -euo pipefail
export MSYS_NO_PATHCONV=1 MSYS2_ARG_CONV_EXCL='*'
rel=$1
testdir=$2
repo=$(cd "$(dirname "$0")/../../.." && pwd)
if pwd -W >/dev/null 2>&1; then rel_d=$(cd "$rel" && pwd -W); test_d=$(mkdir -p "$testdir" && cd "$testdir" && pwd -W); else rel_d=$(cd "$rel" && pwd); test_d=$(mkdir -p "$testdir" && cd "$testdir" && pwd); fi
version=$(sed -nE 's/.*"version": "([^"]*)".*/\1/p' "$rel/release.json" | head -1)
registry=$(sed -nE 's/.*"registry": "([^"]*)".*/\1/p' "$rel/release.json" | head -1)
digests=$(sed -nE '/^  "images": \{/,/^  \}/s/^    "([a-z0-9-]+)": \{"manifest": "([^"]*)", "config": "([^"]*)"\}.*/\1=\2\/\3/p' "$rel/release.json" | paste -sd,)
bundles=$(sed -nE 's/^    "(amd64|arm64)": "([0-9a-f]{64})",?$/\1=\2/p' "$rel/release.json" | paste -sd,)
cd "$repo"
args=(--build-arg "FARTEX_VERSION=$version" --build-arg "FARTEX_REGISTRY=$registry" --build-arg "FARTEX_IMAGE_DIGESTS=$digests" --build-arg "FARTEX_BUNDLE_SUMS=$bundles")
docker build -q -f build/launcher.Dockerfile --target export "${args[@]}" --output "type=local,dest=$rel_d" . >/dev/null
docker build -q -f build/launcher.Dockerfile --target exporttest "${args[@]}" --output "type=local,dest=$test_d" . >/dev/null
(
    cd "$rel"
    for f in fartex-windows-amd64.exe fartex-linux-amd64 fartex-linux-arm64 fartex-darwin-amd64 fartex-darwin-arm64; do
        sed -i "/  $f\$/d" SHA256SUMS
        printf '%s  %s\n' "$(sha256sum "$f" | cut -d' ' -f1)" "$f" >> SHA256SUMS
    done
    LC_ALL=C sort -k2 SHA256SUMS -o SHA256SUMS
)
echo "launchers rebuilt in $rel and the test launcher in $testdir"
