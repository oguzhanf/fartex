#!/usr/bin/env bash
# Runs the M1e cases in one lane: a Linux distribution with a container engine
# inside a privileged container. Lane names start with fxix-lane- (or $M1E_PREFIX-lane-).
#
#   run-lane.sh DISTRO RUNTIME [CASE ...]
#     DISTRO   debian | ubuntu | fedora | alpine
#     RUNTIME  docker | podman
#
# Environment (folders made by scripts/release/build.sh and make-bad-release.sh):
#   M1E_REL    release 0.1.0 (required)         M1E_REL_TEST  folder with the test-hook launcher of 0.1.0
#   M1E_REL2   release 0.2.0 (for update)       M1E_REL3      bad release 0.3.0 (for update rollback)
#   M1E_KEEP=1 keeps the lane container, image, volume and network after the run
set -u
export MSYS_NO_PATHCONV=1 MSYS2_ARG_CONV_EXCL='*'
here=$(cd "$(dirname "$0")" && pwd)
distro=${1:?distro}
runtime=${2:?runtime}
shift 2
prefix=${M1E_PREFIX:-fxix}
[[ "$prefix" =~ ^fxi[exy][a-z0-9-]*$ ]] || { echo 'M1E_PREFIX must start with fxie, fxix or fxiy' >&2; exit 2; }
case "$runtime" in docker|podman) ;; *) echo "unknown runtime $runtime" >&2; exit 2 ;; esac
name="$prefix-lane-$distro-$runtime"
declare -A BASE=([debian]=debian:stable-slim [ubuntu]=ubuntu:24.04 [fedora]=fedora:latest [alpine]=alpine:latest)
[ -n "${BASE[$distro]:-}" ] || { echo "unknown distro $distro" >&2; exit 2; }
win() { if pwd -W >/dev/null 2>&1; then (cd "$1" && pwd -W); else (cd "$1" && pwd); fi; }
rel=$(win "${M1E_REL:?M1E_REL is required}")
here_d=$(win "$here")

cleanup() {
    docker rm -f "$name" >/dev/null 2>&1 || true
    docker volume rm "$name-docker" >/dev/null 2>&1 || true
    docker network rm "$name-net" >/dev/null 2>&1 || true
}
cleanup
if [ -z "${M1E_KEEP:-}" ]; then
    trap 'cleanup; docker image rm "$name" >/dev/null 2>&1 || true' EXIT
fi
# The classic builder: BuildKit stalled on the Fedora image (the dnf step never ended), the classic builder built it in 2 minutes.
DOCKER_BUILDKIT=0 docker build -q -f "$here_d/lane.Dockerfile" --build-arg "BASE=${BASE[$distro]}" --build-arg "FAMILY=$distro" --build-arg "RUNTIME=$runtime" \
    -t "$name" "$here_d" >/dev/null || { echo "the lane image could not be built" >&2; exit 2; }
docker network create "$name-net" >/dev/null || exit 2
docker run -d --privileged --name "$name" --network "$name-net" -v "$name-docker:/var/lib/docker" -e "LANE_NAME=$distro-$runtime" -e "RUNTIME_CLI=$runtime" "$name" sleep infinity >/dev/null || exit 2
i=0
until docker logs "$name" 2>&1 | grep -q 'lane ready'; do
    i=$((i + 1))
    [ "$i" -lt 90 ] || { echo "the engine in $name did not start"; docker logs "$name" 2>&1 | tail -10; exit 2; }
    sleep 1
done
docker cp "$rel/." "$name:/rel/" >/dev/null
[ -n "${M1E_REL_TEST:-}" ] && docker cp "$(win "$M1E_REL_TEST")/fartex-linux-amd64-fartextest" "$name:/rel/" >/dev/null
[ -n "${M1E_REL2:-}" ] && docker cp "$(win "$M1E_REL2")/." "$name:/rel2/" >/dev/null
[ -n "${M1E_REL3:-}" ] && docker cp "$(win "$M1E_REL3")/." "$name:/rel3/" >/dev/null
docker cp "$here_d/lane-lib.sh" "$name:/usr/local/sbin/lane-lib.sh" >/dev/null
docker cp "$here_d/lane-cases.sh" "$name:/usr/local/sbin/lane-cases.sh" >/dev/null
docker cp "$here_d/../../install.sh" "$name:/usr/local/sbin/install.sh" >/dev/null
docker exec "$name" sh -c 'chmod +x /rel/fartex-linux-amd64* /rel2/fartex-linux-amd64 /rel3/fartex-linux-amd64 /usr/local/sbin/lane-*.sh 2>/dev/null; true'
docker exec -e "LANE_NAME=$distro-$runtime" "$name" bash /usr/local/sbin/lane-cases.sh "$@"
