#!/bin/sh
# Internal to m1-kit.sh. Never run against an operator's Docker engine.
set +x
set -eu
[ "${FARTEX_HOME:-}" = /fxm1-state ] && [ "$(hostname)" = fxm1-kit ] && [ -x /out/launcher ] || exit 2
stage=preflight
trap 'rc=$?; if [ -n "${listener:-}" ]; then kill "$listener" 2>/dev/null || :; fi; if [ "$rc" != 0 ]; then echo "FAIL $stage" >&2; fi' EXIT
url=http://127.0.0.1:18761
fx() { /out/launcher "$@" 2>/dev/null; }
# The probe consumes the fixture link on stdin and keeps its cookie in memory.
probe() { fx login-link | /out/probe "$@"; }
ids() { docker ps -aq --filter label=com.docker.compose.project=fxm1 | sort; }
sql() {
    docker exec fxm1-ledger-1 sh -eu -c '
        PGPASSWORD=$(cat /run/secrets/db_owner)
        export PGPASSWORD
        exec psql -XqAtw -v ON_ERROR_STOP=1 -U fartex -d fartex -c "$1"
    ' sql "$1"
}
check_status() {
    status=$(fx status)
    for name in ledger api connectors agents gateway collector detect velociraptor; do
        echo "$status" | grep -Fxq "$name is $1."
    done
}
check_db() {
    schema=$(sql 'SELECT max(version) FROM schema_migrations')
    [ "$schema" -gt 0 ]
    doc=$(wget -qO- "$url/api/v1/status")
    for field in '"profile":"kit"' '"database":"ok"' '"ready":true' "\"schema_version\":$schema,"; do
        echo "$doc" | grep -Fq "$field"
    done
    wget -qO- "$url/readyz" | grep -Fq '"status":"ready"'
    wget -qO- "$url/" | grep -Fq '<title>fartex</title>'
}
marker() { [ "$(sql 'SELECT n FROM fxm1_probe')" = 817 ]; }
stop() {
    fx down >/dev/null
    [ -z "$(ids)" ]
    docker volume inspect fxm1-ledger >/dev/null
    check_status stopped
}

# Bind only inside the private engine's network namespace.
nc -l -s 127.0.0.1 -p 18761 2>/dev/null &
listener=$!
sleep 1
kill -0 "$listener"
for verb in preflight up; do
    rc=0
    result=$(fx "$verb" --port 18761 --no-open) || rc=$?
    [ "$rc" = 1 ]
    case "$result" in
        *'Port 18761 is already in use. Free that port or choose another one with fartex up --port N.'*) ;;
        *) exit 1 ;;
    esac
    [ ! -e "$FARTEX_HOME" ] && [ -z "$(ids)" ] || exit 1
    [ -z "$(docker volume ls -q)" ]
done
kill "$listener"
wait "$listener" 2>/dev/null || :
listener=
echo 'PASS occupied port rejected before setup'

stage='warm up'
start=$(date +%s)
# up issues a sign-in link. Only fixed pass/fail markers may leave the fixture.
result=$(fx up --port 18761 --no-open)
case "$result" in *"Open $url."*) ;; *) exit 1 ;; esac
unset result
stage='warm status'
check_status healthy
check_db
elapsed=$(( $(date +%s) - start ))
[ "$elapsed" -le 120 ]
echo "PASS warm kit fixture ${elapsed}s through portal HTML, readiness and schema $schema"
stage='ledger storage'
[ "$(sql 'SHOW server_version_num')" -ge 170000 ]
[ "$(sql 'SHOW server_version_num')" -lt 180000 ]
[ "$(sql 'SHOW password_encryption')" = scram-sha-256 ]
[ "$(sql "SELECT bool_and(auth_method='scram-sha-256') FROM pg_hba_file_rules")" = t ]
docker inspect -f '{{range .Mounts}}{{println .Type .Name .Destination}}{{end}}' fxm1-ledger-1 |
    grep -Fxq 'volume fxm1-ledger /var/lib/postgresql/data'
sql 'CREATE TABLE fxm1_probe(n integer); INSERT INTO fxm1_probe VALUES (817)'
stage='repeat up'
before=$(ids)
result=$(fx up --no-open)
case "$result" in *"already running at $url."*) ;; *) exit 1 ;; esac
unset result
[ "$before" = "$(ids)" ]
check_status healthy
check_db
marker
echo 'PASS repeated up preserved containers and ledger'
stage='case and evidence upload'
refs=$(probe create)
case_id=${refs%:*}
item_id=${refs#*:}
echo 'PASS one-time sign-in, case creation and multipart upload'
stage='down'
stop
stage='restart'
fx up --no-open >/dev/null
check_status healthy
check_db
marker
echo 'PASS down and restart preserved ledger and port'
stage='case and evidence after restart'
blob=$(probe read "$case_id" "$item_id")
echo 'PASS persisted case, evidence metadata and download digest'
stage='damaged evidence'
# Only alter the known fixture object, as its owner, through the idle
# collector's existing volume mount. Keep its length and restore its mode.
docker exec fxm1-collector-1 /bin/busybox sh -eu -c '
    /bin/busybox chmod 0600 "$1"
    printf X | /bin/busybox dd of="$1" bs=1 count=1 conv=notrunc 2>/dev/null
    /bin/busybox chmod 0444 "$1"
' damage "/data/evidence/$blob"
probe reject "$case_id" "$item_id"
echo 'PASS damaged download refused and custody failure recorded'
stage='negative controls'
sql 'DELETE FROM fxm1_probe'
if marker; then exit 1; fi
docker stop fxm1-ledger-1 >/dev/null
if wget -qO- "$url/readyz" >/dev/null; then exit 1; fi
wget -qO- "$url/api/v1/status" | grep -Fq '"database":"down"'
echo 'PASS missing marker and unavailable database detected'
stage='final down'
stop
