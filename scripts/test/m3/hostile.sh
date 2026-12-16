#!/bin/sh
# Run the M3 rendering-safety browser gate in a sealed container (no network, 2 GiB, 2 CPUs).
# usage: sh scripts/test/m3/hostile.sh [real|mutations|all]
# Needs web/portal/dist (or FXM3H_DIST) and Docker. FXM3H_OFFLINE=1 requires
# a preloaded browser base. The base stays cached, the test image and run are removed.
# Screenshots and focus-1.json go to FXM3H_OUT or .private/status-page/m3h/ (git-ignored).
set -eu
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
root=$(CDPATH='' cd -- "$here/../../.." && pwd)
prefix=${FXM3H_PREFIX:-fxm3h}
mode=${1:-all}
case "$mode" in real|mutations|all) ;; *) echo 'usage: hostile.sh [real|mutations|all]' >&2; exit 2 ;; esac
dist=${FXM3H_DIST:-$root/web/portal/dist}
out=${FXM3H_OUT:-$root/.private/status-page/m3h}
[ -f "$dist/index.html" ] || { echo 'hostile: build the portal first' >&2; exit 1; }
ctx=$(mktemp -d)
name=$prefix-hostile-run
cleanup() {
    docker rm -f "$name" >/dev/null 2>&1 || true
    docker rmi -f "$prefix-hostile:dev" >/dev/null 2>&1 || true
    rm -rf "$ctx"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
mkdir "$ctx/dist" "$ctx/base"
cp -R "$dist"/. "$ctx/dist/"
cp "$here/hostile.Dockerfile" "$here/hostile.browser.mjs" "$here/hostile.fixture.mjs" "$here/hostile.mutations.mjs" "$ctx/"
if ! docker image inspect "$prefix-browser-base:dev" >/dev/null 2>&1; then
    if [ "${FXM3H_OFFLINE:-}" = 1 ]; then
        echo 'hostile: preload the reviewed browser base in the private engine' >&2
        exit 1
    fi
    # One time, with network: the reviewed browser image from build/browser.Dockerfile.
    mkdir -p "$ctx/base/scripts/test/browser" "$ctx/base/scripts/test/m2" "$ctx/base/build"
    cp "$root"/scripts/test/browser/package*.json "$root"/scripts/test/browser/*.mjs "$root/scripts/test/browser/run.sh" "$ctx/base/scripts/test/browser/"
    cp "$root/scripts/test/m2/browser.mjs" "$ctx/base/scripts/test/m2/"
    cp "$root/build/browser.Dockerfile" "$ctx/base/build/"
    docker build -q -f "$ctx/base/build/browser.Dockerfile" -t "$prefix-browser-base:dev" "$ctx/base" >/dev/null
fi
docker build -q --pull=false --network none -f "$ctx/hostile.Dockerfile" --build-arg "BASE=$prefix-browser-base:dev" -t "$prefix-hostile:dev" "$ctx" >/dev/null
mkdir -p "$out"
status=0
docker run --pull never --name "$name" --network none --memory 2g --cpus 2 --cap-drop ALL --security-opt no-new-privileges \
    --tmpfs /tmp:mode=1777 -e "FXM3H_MODE=$mode" ${FXM3H_DUMP:+-e FXM3H_DUMP=1} "$prefix-hostile:dev" >"$out/last-run.json" || status=$?
docker cp "$name:/results/." "$out/" >/dev/null 2>&1 || true
echo "hostile: mode=$mode status=$status results=$out"
exit "$status"
