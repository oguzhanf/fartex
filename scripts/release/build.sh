#!/usr/bin/env bash
# Builds a whole Fartex release into one folder. Every build step runs in a
# container; the host needs only Docker and bash.
#
#   scripts/release/build.sh VERSION OUT_DIR
#
# Environment:
#   FARTEX_REGISTRY      registry path compiled into the launchers (default ghcr.io/oguzhanf)
#   SOURCE_DATE_EPOCH    timestamp for image layers and archives (default 0)
#   RELEASE_PLATFORMS    image platforms (default linux/amd64; see "Not built" in the output)
#
# It writes in OUT_DIR: the five launchers, SHA256SUMS, release.json, one offline
# bundle per image architecture, SBOM files, the licence bundle, and the image
# archives. It never creates or reads a signing key. To sign, run
# scripts/release/sign.sh afterwards with the key that the owner holds.
set -euo pipefail

export MSYS_NO_PATHCONV=1 MSYS2_ARG_CONV_EXCL='*'
export LC_ALL=C
umask 022

fail() {
    printf 'build.sh: %s\n' "$*" >&2
    exit 1
}

[ "$#" -eq 2 ] || fail 'usage: scripts/release/build.sh VERSION OUT_DIR'
version=$1
out=$2
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$ ]] || fail "the version must look like 1.2.3: $version"
registry=${FARTEX_REGISTRY:-ghcr.io/oguzhanf}
[[ $registry =~ ^[a-z0-9][a-z0-9.-]*(:[0-9]{1,5})?(/[a-z0-9][a-z0-9._-]*)*$ ]] || fail "the registry path is not valid: $registry"
epoch=${SOURCE_DATE_EPOCH:-0}
[[ $epoch =~ ^[0-9]+$ ]] || fail "SOURCE_DATE_EPOCH must be a whole number"
platforms=${RELEASE_PLATFORMS:-linux/amd64}
services='api collector detect gateway agents'
launchers='fartex-windows-amd64.exe fartex-linux-amd64 fartex-linux-arm64 fartex-darwin-amd64 fartex-darwin-arm64'
golang='golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff'

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
mkdir -p "$out"
if pwd -W >/dev/null 2>&1; then # Git Bash on Windows: Docker needs Windows paths
    out_d=$(cd "$out" && pwd -W)
else
    out_d=$(cd "$out" && pwd)
fi
out=$(cd "$out" && pwd)
[ -z "$(ls -A "$out" 2>/dev/null)" ] || fail "the output folder is not empty: $out"
work="$out/.work"
mkdir -p "$work/images" "$work/third" "$work/bin" "$work/dev" "$out/sbom" "$out/images" "$out/licenses"
work_d="$out_d/.work"
cd "$repo"

step() { printf '\n== %s\n' "$*"; }

cleanup() {
    status=$?
    rm -rf "$work"
    if [ "$status" -ne 0 ]; then
        printf 'build.sh: the release build failed. The folder %s holds a partial result. Remove it before you run again.\n' "$out" >&2
    fi
}
trap cleanup EXIT

step "Launcher for the checks (a development build, without digests)"
docker build -q -f build/launcher.Dockerfile --target export --output "type=local,dest=$work_d/dev" . >/dev/null
[ -f "$work/dev/fartex-linux-amd64" ] || fail 'the development launcher was not built'

step "Images ($platforms)"
digests=''
for svc in $services; do
    printf '  building fartex-%s\n' "$svc"
    docker buildx build --quiet -f "build/$svc.Dockerfile" --target runtime --platform "$platforms" \
        --provenance=false --sbom=false \
        --build-arg "VERSION=$version" --build-arg "SOURCE_DATE_EPOCH=$epoch" \
        --output "type=oci,dest=$work_d/images/fartex-$svc.tar,name=fartex-$svc:$version,rewrite-timestamp=true" . >/dev/null
    pair=$(docker run --rm -v "$work_d:/w:ro" debian:bookworm-slim "/w/dev/fartex-linux-amd64" bundle oci-digests "/w/images/fartex-$svc.tar") ||
        fail "the digests of fartex-$svc could not be read"
    [[ $pair =~ ^sha256:[0-9a-f]{64}/sha256:[0-9a-f]{64}$ ]] || fail "bad digests for fartex-$svc: $pair"
    digests="${digests:+$digests,}$svc=$pair"
done

step "Third-party images in the bundle"
members_extra=''
third=$(sed -nE 's/^[[:space:]]*image:[[:space:]]*([a-z0-9][^[:space:]$]*@sha256:[0-9a-f]{64})[[:space:]]*$/\1/p' deploy/compose/kit.yaml | sort -u)
[ -n "$third" ] || fail 'no third-party image in deploy/compose/kit.yaml'
for ref in $third; do
    name=$(printf '%s' "$ref" | sed -E 's#^(.*/)?([a-z0-9._-]+)(:[^@]*)?@.*#\2#')
    docker image inspect "$ref" >/dev/null 2>&1 || docker pull -q "$ref" >/dev/null
    docker save -o "$work_d/third/$name.tar" "$ref"
    members_extra="$members_extra $name|$ref"
done

step "Bundles"
bundle_sums=''
for platform in $platforms; do
    arch=${platform#linux/}
    dir="$work/pack-$arch"
    mkdir -p "$dir"
    json='['
    for svc in $services; do
        cp "$work/images/fartex-$svc.tar" "$dir/fartex-$svc.tar"
        pair=$(printf '%s' "$digests" | tr ',' '\n' | sed -n "s/^$svc=//p")
        json="$json{\"name\":\"fartex-$svc\",\"ref\":\"fartex-$svc:$version\",\"manifest\":\"${pair%/*}\",\"config\":\"${pair#*/}\"},"
    done
    for item in $members_extra; do
        cp "$work/third/${item%%|*}.tar" "$dir/${item%%|*}.tar"
        json="$json{\"name\":\"${item%%|*}\",\"ref\":\"${item#*|}\"},"
    done
    printf '%s]\n' "${json%,}" > "$dir/members.json"
    docker run --rm -v "$work_d:/w" debian:bookworm-slim "/w/dev/fartex-linux-amd64" bundle pack \
        --from-dir "/w/pack-$arch" --version "$version" --arch "$arch" --out "/w/fartex-bundle-$version-$arch.tar"
    mv "$work/fartex-bundle-$version-$arch.tar" "$out/"
    sum=$(sha256sum "$out/fartex-bundle-$version-$arch.tar" | cut -d' ' -f1)
    bundle_sums="${bundle_sums:+$bundle_sums,}$arch=$sum"
    printf '  fartex-bundle-%s-%s.tar %s\n' "$version" "$arch" "$sum"
done

step "Launchers (five targets, digests compiled in)"
docker build -q -f build/launcher.Dockerfile --target export \
    --build-arg "FARTEX_VERSION=$version" --build-arg "FARTEX_REGISTRY=$registry" \
    --build-arg "FARTEX_IMAGE_DIGESTS=$digests" --build-arg "FARTEX_BUNDLE_SUMS=$bundle_sums" \
    --output "type=local,dest=$out_d" . >/dev/null
for file in $launchers; do
    [ -f "$out/$file" ] || fail "the launcher $file was not built"
done

if [ -n "${RELEASE_TEST_BINARY:-}" ]; then
    step "Launcher with the test hooks (failure tests only; not part of the release)"
    docker build -q -f build/launcher.Dockerfile --target exporttest \
        --build-arg "FARTEX_VERSION=$version" --build-arg "FARTEX_REGISTRY=$registry" \
        --build-arg "FARTEX_IMAGE_DIGESTS=$digests" --build-arg "FARTEX_BUNDLE_SUMS=$bundle_sums" \
        --output "type=local,dest=$out_d-test" . >/dev/null
fi

step "SBOM"
docker run --rm -v "$out_d:/o:ro" -v "$work_d:/w" "$golang" sh -c '
    set -eu
    mkdir -p /w/sbom
    for bin in /o/fartex-linux-* /o/fartex-darwin-* /o/fartex-windows-*; do
        go version -m "$bin" > "/w/sbom/$(basename "$bin").txt"
    done
    # The binaries inside the image archives that ship.
    for archive in /w/images/fartex-*.tar; do
        name=$(basename "$archive" .tar)
        mkdir -p "/w/bin/$name" "/w/layers/$name"
        tar -xf "$archive" -C "/w/layers/$name" blobs
        for blob in /w/layers/"$name"/blobs/sha256/*; do
            tar -xf "$blob" -C "/w/bin/$name" "app/$name" 2>/dev/null || true
        done
        [ -f "/w/bin/$name/app/$name" ] || { echo "no binary in $archive" >&2; exit 1; }
        go version -m "/w/bin/$name/app/$name" > "/w/sbom/image-$name.txt"
    done' || fail 'the SBOM files could not be made'
cp "$work"/sbom/*.txt "$out/sbom/"
printf '%s\n' "Each file lists the Go version and every module that went into one binary (go version -m)." \
    "The images hold only those binaries (and, for detect, Chainsaw and the Sigma rules, named in licenses/)." > "$out/sbom/README.txt"

step "Licence bundle"
cp NOTICE "$out/licenses/NOTICE"
cp -R third_party/go-licenses "$out/licenses/go-licenses"
[ -f deploy/detect/SOURCE-OFFER.txt ] && cp deploy/detect/SOURCE-OFFER.txt "$out/licenses/SOURCE-OFFER-detect.txt"
[ -f LICENSE ] && cp LICENSE "$out/licenses/LICENSE"
find "$out/licenses" -type d -exec chmod 0755 {} +
find "$out/licenses" -type f -exec chmod 0644 {} +

step "Archives, checksums, manifest"
mv "$work/images"/*.tar "$out/images/"
(
    cd "$out"
    find . -path ./.work -prune -o -type f ! -name "SHA256SUMS*" ! -name release.json -print | LC_ALL=C sort | sed 's#^\./##' | while read -r f; do
        printf '%s  %s\n' "$(sha256sum "$f" | cut -d' ' -f1)" "$f"
    done > "$work/SHA256SUMS.tmp"
)
{
    printf '{\n  "version": "%s",\n  "registry": "%s",\n  "sourceDateEpoch": %s,\n' "$version" "$registry" "$epoch"
    printf '  "platforms": ["%s"],\n  "images": {\n' "$(printf '%s' "$platforms" | sed 's/ /","/g')"
    first=1
    for svc in $services; do
        pair=$(printf '%s' "$digests" | tr ',' '\n' | sed -n "s/^$svc=//p")
        [ "$first" = 1 ] || printf ',\n'
        first=0
        printf '    "%s": {"manifest": "%s", "config": "%s"}' "$svc" "${pair%/*}" "${pair#*/}"
    done
    printf '\n  },\n  "thirdParty": [\n'
    first=1
    for item in $members_extra; do
        [ "$first" = 1 ] || printf ',\n'
        first=0
        printf '    "%s"' "${item#*|}"
    done
    printf '\n  ],\n  "bundles": {\n'
    first=1
    for pair in $(printf '%s' "$bundle_sums" | tr ',' ' '); do
        [ "$first" = 1 ] || printf ',\n'
        first=0
        printf '    "%s": "%s"' "${pair%%=*}" "${pair#*=}"
    done
    printf '\n  },\n  "signed": false,\n  "signing": "run scripts/release/sign.sh with the offline minisign key"\n}\n'
} > "$out/release.json"
(
    cd "$out"
    # release.json is part of the checksummed set.
    { cat "$work/SHA256SUMS.tmp"; printf '%s  release.json\n' "$(sha256sum release.json | cut -d' ' -f1)"; } | LC_ALL=C sort -k2 > SHA256SUMS
)

step "Not built"
printf '  arm64 images and the arm64 bundle: detect needs an arm64 Chainsaw, which build/detect.Dockerfile does not fetch (RELEASE_PLATFORMS=linux/amd64 only).\n'
printf '  signature: none (SHA256SUMS.minisig is made by scripts/release/sign.sh with the offline key).\n'
printf '\nRelease %s written to %s\n' "$version" "$out"
