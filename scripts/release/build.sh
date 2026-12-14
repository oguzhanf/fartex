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
#   RELEASE_ANALYSIS     include the optional amd64 worker images (default 1 on amd64)
#   RELEASE_NATIVE_OCI_DIR  reuse untagged lake-query and yara OCI archives
#   RELEASE_OCI_DIR      reuse all selected, untagged linux/amd64 OCI archives; no image or launcher Buildx calls
#   RELEASE_THIRD_PARTY_DIR  reuse third-party Docker archives by service name
#   RELEASE_CONTAINER_PREFIX  name temporary build/check containers (default fartex-release)
#   RELEASE_HELPER_IMAGE  pre-staged Debian bookworm-slim helper for archive checks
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
services='api collector detect gateway agents connectors'
analysis=${RELEASE_ANALYSIS:-}
if [ -z "$analysis" ]; then
    if [ "$platforms" = linux/amd64 ]; then analysis=1; else analysis=0; fi
fi
case "$analysis" in
    0) ;;
    1)
        [ "$platforms" = linux/amd64 ] || fail 'analysis images are available only for linux/amd64; set RELEASE_ANALYSIS=0 for a core-only build'
        services="$services analysis lake-query yara"
        ;;
    *) fail 'RELEASE_ANALYSIS must be 0 or 1' ;;
esac
prefix=${RELEASE_CONTAINER_PREFIX:-fartex-release}
[[ $prefix =~ ^[a-z0-9][a-z0-9-]*$ ]] || fail 'invalid release container prefix'
if [ -n "${RELEASE_OCI_DIR:-}" ]; then
    [ "$platforms" = linux/amd64 ] || fail 'RELEASE_OCI_DIR accepts single-platform linux/amd64 images'
    RELEASE_OCI_DIR=$(cd "$RELEASE_OCI_DIR" && pwd)
fi
if [ -n "${RELEASE_NATIVE_OCI_DIR:-}" ]; then RELEASE_NATIVE_OCI_DIR=$(cd "$RELEASE_NATIVE_OCI_DIR" && pwd); fi
if [ -n "${RELEASE_THIRD_PARTY_DIR:-}" ]; then RELEASE_THIRD_PARTY_DIR=$(cd "$RELEASE_THIRD_PARTY_DIR" && pwd); fi
launchers='fartex-windows-amd64.exe fartex-linux-amd64 fartex-linux-arm64 fartex-darwin-amd64 fartex-darwin-arm64'
golang='golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff'
debian=${RELEASE_HELPER_IMAGE:-debian:bookworm-slim}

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

release_run() { docker run --rm --name "$prefix-$$" --memory 2g --cpus 2 "$@"; }

# The staged-image path still compiles the launcher from the checked-out
# sources. It needs only an ordinary resource-limited Go container.
build_launchers() {
    local dest=$1 platform_list=$2 tags=$3 launcher_version=$4 launcher_registry=$5 launcher_digests=$6 launcher_bundles=$7
    local repo_d
    if pwd -W >/dev/null 2>&1; then repo_d=$(pwd -W); else repo_d=$repo; fi
    release_run -v "$repo_d:/src:ro" -v "$dest:/out" -w /src \
        -e CGO_ENABLED=0 -e GOMAXPROCS=2 -e GOGC=50 -e GOTOOLCHAIN=local \
        "$golang" sh -eu -c '
        platforms=$1 tags=$2 version=$3 registry=$4 digests=$5 bundles=$6
        ldflags="-s -w -buildid= -X github.com/oguzhanf/fartex/internal/version.Version=$version -X github.com/oguzhanf/fartex/internal/version.Registry=$registry -X github.com/oguzhanf/fartex/internal/version.ImageDigests=$digests -X github.com/oguzhanf/fartex/internal/version.BundleSums=$bundles"
        for platform in $platforms; do
            export GOOS=${platform%/*} GOARCH=${platform#*/}
            file=/out/fartex-$GOOS-$GOARCH
            if [ "$GOOS" = windows ]; then file=$file.exe; fi
            if [ -n "$tags" ]; then file=$file-$tags; fi
            go build -p 1 -mod=readonly -trimpath -buildvcs=false -tags "$tags" -ldflags "$ldflags" -o "$file" ./cmd/fartex
            chmod 0755 "$file"
        done' sh "$platform_list" "$tags" "$launcher_version" "$launcher_registry" "$launcher_digests" "$launcher_bundles"
}

cleanup() {
    status=$?
    rm -rf "$work"
    if [ "$status" -ne 0 ]; then
        printf 'build.sh: the release build failed. The folder %s holds a partial result. Remove it before you run again.\n' "$out" >&2
    fi
}
trap cleanup EXIT

step "Launcher for the checks (a development build, without digests)"
if [ -n "${RELEASE_OCI_DIR:-}" ]; then
    build_launchers "$work_d/dev" linux/amd64 '' dev '' '' ''
else
    docker build -q -f build/launcher.Dockerfile --target export --output "type=local,dest=$work_d/dev" . >/dev/null
fi
[ -f "$work/dev/fartex-linux-amd64" ] || fail 'the development launcher was not built'

step "Images ($platforms)"
digests=''
for svc in $services; do
    archive_dir=${RELEASE_OCI_DIR:-}
    case "$svc" in lake-query|yara) archive_dir=${archive_dir:-${RELEASE_NATIVE_OCI_DIR:-}};; esac
    if [ -n "$archive_dir" ]; then
        printf '  reusing fartex-%s OCI archive\n' "$svc"
        cp "$archive_dir/fartex-$svc.tar" "$work/images/fartex-$svc.tar"
    else
        printf '  building fartex-%s\n' "$svc"
        target=runtime
        if [ "$svc" = yara ]; then target=fleet; fi
        docker buildx build --quiet -f "build/$svc.Dockerfile" --target "$target" --platform "$platforms" \
            --provenance=false --sbom=false \
            --build-arg "VERSION=$version" --build-arg "SOURCE_DATE_EPOCH=$epoch" \
            --output "type=oci,dest=$work_d/images/fartex-$svc.tar,name=fartex-$svc:$version,rewrite-timestamp=true" . >/dev/null
    fi
    pair=$(release_run -v "$work_d:/w:ro" "$debian" "/w/dev/fartex-linux-amd64" bundle oci-digests "/w/images/fartex-$svc.tar") ||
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
    if [ -n "${RELEASE_THIRD_PARTY_DIR:-}" ]; then
        cp "$RELEASE_THIRD_PARTY_DIR/$name.tar" "$work/third/$name.tar"
    else
        docker image inspect "$ref" >/dev/null 2>&1 || docker pull -q "$ref" >/dev/null
        docker save -o "$work_d/third/$name.tar" "$ref"
    fi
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
    release_run -v "$work_d:/w" "$debian" "/w/dev/fartex-linux-amd64" bundle pack \
        --from-dir "/w/pack-$arch" --version "$version" --arch "$arch" --out "/w/fartex-bundle-$version-$arch.tar"
    mv "$work/fartex-bundle-$version-$arch.tar" "$out/"
    sum=$(sha256sum "$out/fartex-bundle-$version-$arch.tar" | cut -d' ' -f1)
    bundle_sums="${bundle_sums:+$bundle_sums,}$arch=$sum"
    printf '  fartex-bundle-%s-%s.tar %s\n' "$version" "$arch" "$sum"
done

step "Launchers (five targets, digests compiled in)"
if [ -n "${RELEASE_OCI_DIR:-}" ]; then
    build_launchers "$out_d" 'windows/amd64 linux/amd64 linux/arm64 darwin/arm64 darwin/amd64' '' "$version" "$registry" "$digests" "$bundle_sums"
else
    docker build -q -f build/launcher.Dockerfile --target export \
        --build-arg "FARTEX_VERSION=$version" --build-arg "FARTEX_REGISTRY=$registry" \
        --build-arg "FARTEX_IMAGE_DIGESTS=$digests" --build-arg "FARTEX_BUNDLE_SUMS=$bundle_sums" \
        --output "type=local,dest=$out_d" . >/dev/null
fi
for file in $launchers; do
    [ -f "$out/$file" ] || fail "the launcher $file was not built"
done

if [ -n "${RELEASE_TEST_BINARY:-}" ]; then
    step "Launcher with the test hooks (failure tests only; not part of the release)"
    if [ -n "${RELEASE_OCI_DIR:-}" ]; then
        mkdir -p "$out-test"
        build_launchers "$out_d-test" linux/amd64 fartextest "$version" "$registry" "$digests" "$bundle_sums"
    else
        docker build -q -f build/launcher.Dockerfile --target exporttest \
            --build-arg "FARTEX_VERSION=$version" --build-arg "FARTEX_REGISTRY=$registry" \
            --build-arg "FARTEX_IMAGE_DIGESTS=$digests" --build-arg "FARTEX_BUNDLE_SUMS=$bundle_sums" \
            --output "type=local,dest=$out_d-test" . >/dev/null
    fi
fi

step "SBOM"
release_run -v "$out_d:/o:ro" -v "$work_d:/w" "$golang" sh -c '
    set -eu
    mkdir -p /w/sbom
    for bin in /o/fartex-linux-* /o/fartex-darwin-* /o/fartex-windows-*; do
        go version -m "$bin" > "/w/sbom/$(basename "$bin").txt"
    done
    # The binaries inside the image archives that ship.
    for archive in /w/images/fartex-*.tar; do
        name=$(basename "$archive" .tar)
        mkdir -p "/w/bin/$name" "/w/layers/$name"
        tar -xf "$archive" -C "/w/layers/$name" --wildcards --no-anchored "blobs/sha256/*"
        for blob in /w/layers/"$name"/blobs/sha256/*; do
            tar -xf "$blob" -C "/w/bin/$name" --no-anchored "app/$name" 2>/dev/null || true
            case "$name" in
                fartex-lake-query|fartex-yara)
                    tar -xf "$blob" -C "/w/bin/$name" --wildcards --no-anchored \
                        "licenses/*" "usr/share/common-licenses/*" 2>/dev/null || true
                    ;;
            esac
            if [ "$name" = fartex-yara ]; then
                tar -xf "$blob" -C "/w/bin/$name" --no-anchored app/fartex-analysis 2>/dev/null || true
            fi
        done
        [ -f "/w/bin/$name/app/$name" ] || { echo "no binary in $archive" >&2; exit 1; }
        go version -m "/w/bin/$name/app/$name" > "/w/sbom/image-$name.txt"
        if [ "$name" = fartex-yara ]; then
            go version -m "/w/bin/$name/app/fartex-analysis" > /w/sbom/image-fartex-yara-supervisor.txt
        fi
    done' || fail 'the SBOM files could not be made'
cp "$work"/sbom/*.txt "$out/sbom/"
printf '%s\n' "Each file lists the Go version and every module that went into one binary (go version -m)." \
    "The detect image also contains Chainsaw and Sigma rules. Analysis runtime dependency inventories are under licenses/." > "$out/sbom/README.txt"

step "Licence bundle"
cp NOTICE "$out/licenses/NOTICE"
cp -R third_party/go-licenses "$out/licenses/go-licenses"
[ -f deploy/detect/SOURCE-OFFER.txt ] && cp deploy/detect/SOURCE-OFFER.txt "$out/licenses/SOURCE-OFFER-detect.txt"
[ -f LICENSE ] && cp LICENSE "$out/licenses/LICENSE"
if [ "$analysis" = 1 ]; then
    for svc in lake-query yara; do
        root="$work/bin/fartex-$svc"
        dest="$out/licenses/fartex-$svc"
        versions="$root/licenses/debian/versions.tsv"
        [ -s "$versions" ] || fail "fartex-$svc is missing its Debian runtime package inventory"
        mkdir -p "$dest"
        cp -R "$root/licenses/." "$dest/"
        cp -RL "$root/usr/share/common-licenses" "$dest/debian/common-licenses"
        awk -F '\t' '
            NF != 4 || $3 !~ /^[a-z0-9][a-z0-9.+-]*$/ || $4 !~ /^[0-9][0-9A-Za-z.+:~_-]*$/ { invalid=1; next }
            { printf "%s\t%s\thttps://snapshot.debian.org/package/%s/%s/\n", $1, $2, $3, $4 }
            END { exit invalid || NR == 0 }
        ' "$versions" > "$dest/debian/SOURCES.tsv" || fail "fartex-$svc has an invalid Debian runtime inventory"
        while IFS=$'\t' read -r package _; do
            [ -s "$dest/debian/${package%%:*}.copyright" ] || fail "fartex-$svc is missing the copyright for $package"
        done < "$versions"
    done
    [ -s "$out/licenses/fartex-lake-query/go-licenses/duckdb.LICENSE.txt" ] || fail 'the DuckDB licence is missing'
    [ -s "$out/licenses/fartex-yara/yara/CARGO-LICENSES.txt" ] || fail 'the YARA-X Cargo licence bundle is missing'
    [ -s "$out/licenses/fartex-yara/yara/YARA-X-LICENSE.txt" ] || fail 'the YARA-X licence is missing'
    cp "$out/licenses/fartex-yara/yara/cargo-linux-amd64.tsv" "$out/sbom/image-fartex-yara-cargo.tsv"
    mkdir -p "$out/licenses/m3-qualification"
    cp -R deploy/analysis/rule-packs.json deploy/analysis/qualification-rules "$out/licenses/m3-qualification/"
    cat > "$out/REBUILD-ANALYSIS.txt" <<'INSTRUCTIONS'
Rebuild from this release's Fartex source tree on a native Linux amd64 builder.
Use two native jobs at most, with at most 6 GiB available to each build. Build
the two images serially. Set SOURCE_DATE_EPOCH to release.json's value and read
the version from the same file. In the source root, run:

    export SOURCE_DATE_EPOCH=<sourceDateEpoch>
    version=<version>
    mkdir -p /tmp/fartex-native-oci
    for service in lake-query yara; do
      target=runtime
      if [ "$service" = yara ]; then target=fleet; fi
      docker buildx build --platform linux/amd64 --target "$target" \
        --provenance=false --sbom=false -f "build/$service.Dockerfile" \
        --build-arg "SOURCE_DATE_EPOCH=$SOURCE_DATE_EPOCH" \
        --output "type=oci,dest=/tmp/fartex-native-oci/fartex-$service.tar,rewrite-timestamp=true" .
    done
    RELEASE_ANALYSIS=1 RELEASE_NATIVE_OCI_DIR=/tmp/fartex-native-oci \
      scripts/release/build.sh "$version" /tmp/fartex-release

The recipes verify the exact DuckDB source commit/tree archive, YARA-X release
source archive and Cargo.lock, and the locked YARA-X dependency inventory.
They link and retain only the configured native capabilities. See
build/lake-query.Dockerfile and build/yara.Dockerfile for versions and hashes.
The only M3 rule content is the reviewed first-party synthetic qualification pack.

Verify SHA256SUMS and compare the rebuilt image manifest and configuration
digests with the exact digests in release.json. The per-image Debian SOURCES.tsv
records the matching source-package versions and snapshot pointers. When
redistributing the Debian runtime libraries, make the complete matching
corresponding source available under the applicable licences, including Debian
patches and build scripts, and preserve the copyright and common licence texts.
Keep the DuckDB, YARA-X, Cargo, Rust, Go and synthetic-rule attributions with
the images. See docs/decisions/M3-event-lake.md and M3-detection.md.
Arm64 analysis is not built and not verified.
INSTRUCTIONS
fi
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
    printf '\n  },\n  "analysis": {"included": %s, "arm64": "not built, not verified"},\n' "$(if [ "$analysis" = 1 ]; then printf true; else printf false; fi)"
    printf '  "signed": false,\n  "signing": "run scripts/release/sign.sh with the offline minisign key"\n}\n'
} > "$out/release.json"
(
    cd "$out"
    # release.json is part of the checksummed set.
    { cat "$work/SHA256SUMS.tmp"; printf '%s  release.json\n' "$(sha256sum release.json | cut -d' ' -f1)"; } | LC_ALL=C sort -k2 > SHA256SUMS
)

step "Not built"
printf '  arm64 images and the arm64 bundle: detect needs an arm64 Chainsaw, which build/detect.Dockerfile does not fetch (RELEASE_PLATFORMS=linux/amd64 only).\n'
printf '  arm64 analysis: not built, not verified.\n'
printf '  signature: none (SHA256SUMS.minisig is made by scripts/release/sign.sh with the offline key).\n'
printf '\nRelease %s written to %s\n' "$version" "$out"
