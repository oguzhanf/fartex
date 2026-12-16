#!/usr/bin/env bash
# Warm M0/M1a lifecycle fixture. Requires Linux Docker, privileged DinD support,
# cached docker:dind and the pinned postgres:17.12, and a built web/portal/dist.
# No host socket, published host port, source mount or existing project.
# Collector/bootstrap, Velociraptor and detect are idle health fixtures. This
# measures neither their real startup time nor a cold/release installation.
set -euo pipefail
export MSYS_NO_PATHCONV=1 MSYS2_ARG_CONV_EXCL='*'
cd "$(dirname "$0")/../.."
test -s web/portal/dist/index.html
pg=$(awk '/image: postgres:17.12@sha256:/ {print $2}' deploy/compose/kit.yaml)
pgid=$(docker image inspect "$pg" --format '{{.Id}}')
test "$pgid" = "$(docker image inspect postgres:17.12 --format '{{.Id}}')"
prefix=fxm1-kit-$$-$RANDOM
builder=$prefix-build
engine=$prefix-engine
for volume in "$prefix-bin" "$prefix-data"; do
    if docker volume inspect "$volume" >/dev/null 2>&1; then exit 2; fi
done
cleanup() {
    if [ -n "${engine_id:-}" ]; then docker rm -f "$engine_id" >/dev/null; fi
    if [ -n "${builder_id:-}" ]; then docker rm -f "$builder_id" >/dev/null; fi
    docker volume rm "$prefix-bin" "$prefix-data" >/dev/null
}
trap cleanup EXIT
docker volume create "$prefix-bin" >/dev/null
docker volume create "$prefix-data" >/dev/null
builder_id=$(docker run -d --name "$builder" --memory 2g --cpus 2 \
    -e GOMAXPROCS=2 -e GOGC=50 -e GOTOOLCHAIN=local -e CGO_ENABLED=0 -v "$prefix-bin:/out" \
    -w /src golang:1.26.12-bookworm sleep 1500)
tar cf - go.mod go.sum internal cmd deploy scripts/test/testdata/m1-kit.go | docker exec -i "$builder" tar xf -
docker exec -i "$builder" sh -eu <<'BUILD'
# Relocate Docker object names and the private API target in disposable
# copies only. Keep the actual preflight, ownership and readiness checks.
sed -i 's/const projectName = "fartex"/const projectName = "fxm1"/' internal/launcher/compose.go
sed -i '/defaultPort .* = 7780/s/7780/18760/' internal/launcher/preflight.go
sed -i '/func .*checkResources(/,/^}/s/"fartex\([-_]\)/"fxm1\1/g' internal/launcher/up.go
sed -i '/^var fartexVolumes /s/"fartex-/"fxm1-/g' internal/launcher/install_rollback.go
sed -i '/Image .* = "fartex-/s/"fartex-/"fxm1-/' internal/launcher/state.go
sed -i '
    s/^    name: fartex/    name: fxm1/
    s/^  fartex-/  fxm1-/
    s/^      - fartex-/      - fxm1-/
    s/^    image: fartex-/    image: fxm1-/
    s/^    image: postgres:.*/    image: fxm1-postgres:17/
    s|^    image: ghcr.io/velocidex/.*|    image: fxm1-collector:dev|
    s/:7780"/:18760"/
    /FARTEX_DB_URL: postgresql:\/\/fartex_api@/a\      FARTEX_LISTEN: 0.0.0.0:18760
    /POSTGRES_DB: fartex/a\      POSTGRES_INITDB_ARGS: --auth-host=scram-sha-256 --auth-local=scram-sha-256
    /netstat -ltn/c\      test: ["CMD", "/bin/busybox", "true"]
    s/mem_limit: 3584m/mem_limit: 256m/
    s/memswap_limit: 3584m/memswap_limit: 256m/
    /cpus: .*FARTEX_DETECT_CPUS/c\    cpus: 1
    /^  \(ledger\|ledger-init\|api\|collector\|collector-init\|velociraptor\):$/a\    cpus: 2\n    mem_limit: 2g
' deploy/compose/kit.yaml
go build -p 1 -trimpath -buildvcs=false -o /out/launcher ./cmd/fartex
go build -p 1 -trimpath -buildvcs=false -o /out/probe ./scripts/test/testdata/m1-kit.go
go build -p 1 -trimpath -buildvcs=false -o /out/ ./cmd/fartex-api ./cmd/fartex-agents ./cmd/fartex-gateway ./cmd/fartex-connectors
BUILD
docker rm -f "$builder_id" >/dev/null
builder_id=
engine_id=$(docker run -d --privileged --name "$engine" --hostname fxm1-kit \
    --network none --memory 6g --cpus 4 -e DOCKER_TLS_CERTDIR= -e FARTEX_HOME=/fxm1-state \
    -v "$prefix-data:/var/lib/docker" -v "$prefix-bin:/out:ro" \
    docker:dind dockerd --host=unix:///var/run/docker.sock)
inside() { docker exec -i "$engine" "$@"; }
mounts=$(docker inspect "$engine_id" --format '{{range .Mounts}}{{println .Type .Name .Destination}}{{end}}' | sed '/^$/d' | sort)
test "$mounts" = "$(printf 'volume %s-bin /out\nvolume %s-data /var/lib/docker' "$prefix" "$prefix")"
for _ in {1..60}; do
    if inside docker info >/dev/null 2>&1; then break; fi
    sleep 1
done
inside docker info >/dev/null
docker save postgres:17.12 | inside docker load >/dev/null
test "$pgid" = "$(inside docker image inspect postgres:17.12 --format '{{.Id}}')"
inside docker tag postgres:17.12 fxm1-postgres:17
docker cp web/portal/dist "$engine:/portal"
inside sh -eu <<'IMAGES'
for service in api gateway agents connectors; do
    root=/image-$service
    mkdir -p "$root/app"
    cp "/out/fartex-$service" "$root/app/"
    case "$service" in
        api) cp -r /portal "$root/app/portal"
             mkdir -p "$root/data/evidence" "$root/data/import" "$root/data/collected" ;;
        connectors) mkdir -p "$root/data/broker" "$root/data/collected/sha256" "$root/data/restricted" ;;
    esac
    if [ -d "$root/data" ]; then
        chmod -R 700 "$root/data"
        chown -R 65532:65532 "$root/data"
    fi
    tar -C "$root" -cf - . | docker import --change 'USER 65532:65532' \
        --change "ENTRYPOINT [\"/app/fartex-$service\"]" - "fxm1-$service:dev" >/dev/null
done
mkdir -p /fixture/app /fixture/bin /fixture/lib
cp /bin/busybox /fixture/bin/
cp /lib/ld-musl-*.so.1 /fixture/lib/
cat >/fixture/bin/velociraptor <<'IDLE'
#!/bin/busybox sh
case "$1" in bootstrap|healthcheck) exit 0 ;; esac
exec /bin/busybox sleep 1800
IDLE
chmod +x /fixture/bin/velociraptor
for service in collector detect; do
    cp /fixture/bin/velociraptor "/fixture/app/fartex-$service"
    tar -C /fixture -cf - . | docker import --change 'USER 65532:65532' \
        --change "ENTRYPOINT [\"/app/fartex-$service\"]" - "fxm1-$service:dev" >/dev/null
done
IMAGES
inside sh -eu <scripts/test/m1-kit-check.sh
