#!/usr/bin/env bash
# Makes a test release whose api image never becomes healthy, from a good one.
# Used to test the automatic rollback of fartex update. Not part of any release.
#   make-bad-release.sh GOOD_RELEASE_DIR BAD_RELEASE_DIR BAD_TEST_LAUNCHER_DIR VERSION
set -euo pipefail
export MSYS_NO_PATHCONV=1 MSYS2_ARG_CONV_EXCL='*'
good=$1
bad=$2
testdir=$3
version=$4
here=$(cd "$(dirname "$0")" && pwd)
if pwd -W >/dev/null 2>&1; then work_root=$(pwd -W); else work_root=$PWD; fi
rm -rf "$bad"
mkdir -p "$bad/images"
cp "$good/release.json" "$good/SHA256SUMS" "$bad/"
cp "$good"/images/*.tar "$bad/images/"
if pwd -W >/dev/null 2>&1; then bad_d=$(cd "$bad" && pwd -W); else bad_d=$(cd "$bad" && pwd); fi
build=$(mktemp -d)
cat > "$build/main.go" <<'GO'
package main

import (
	"os"
	"time"
)

// migrate succeeds (so the ledger step ends), healthcheck fails, and the service
// itself just waits: a version that starts but never becomes healthy.
func main() {
	if len(os.Args) > 1 {
		if os.Args[1] == "migrate" {
			return
		}
		os.Exit(1)
	}
	time.Sleep(time.Hour)
}
GO
cat > "$build/Dockerfile" <<'DOCKER'
FROM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS build
WORKDIR /src
COPY main.go .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/fartex-api main.go
FROM scratch
COPY --from=build /out/fartex-api /app/fartex-api
USER 65532:65532
ENTRYPOINT ["/app/fartex-api"]
DOCKER
if pwd -W >/dev/null 2>&1; then build_d=$(cd "$build" && pwd -W); else build_d=$build; fi
docker buildx build --quiet --platform linux/amd64 --provenance=false --sbom=false --build-arg SOURCE_DATE_EPOCH=0 \
    --output "type=oci,dest=$bad_d/images/fartex-api.tar,name=fartex-api:$version,rewrite-timestamp=true" "$build_d" >/dev/null
rm -rf "$build"
launcher="$good/fartex-linux-amd64"
pair=$(docker run --rm -v "$bad_d:/w:ro" -v "$(cd "$good" && (pwd -W 2>/dev/null || pwd)):/g:ro" debian:bookworm-slim /g/fartex-linux-amd64 bundle oci-digests /w/images/fartex-api.tar)
[[ $pair =~ ^sha256:[0-9a-f]{64}/sha256:[0-9a-f]{64}$ ]] || { echo "bad digests: $pair" >&2; exit 1; }
manifest=${pair%/*}
config=${pair#*/}
sed -i -E "s/^  \"version\": \"[^\"]*\"/  \"version\": \"$version\"/; s#(\"api\": \{\"manifest\": \")[^\"]*(\", \"config\": \")[^\"]*(\"\})#\1$manifest\2$config\3#" "$bad/release.json"
sed -i -E "/bundles/,/\}/{/\"amd64\"/d}" "$bad/release.json" 2>/dev/null || true
bash "$here/rebuild-launchers.sh" "$bad" "$testdir" >/dev/null
echo "bad release $version written to $bad (api digest $manifest)"
