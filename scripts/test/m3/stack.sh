#!/bin/sh
# Helpers for the Debian Docker pressure controller. As a command, verify the
# installed fleet can be reached through the disposable engine before a drill.

fail() { printf 'm3 stack: %s\n' "$*" >&2; exit 1; }

require_private_engine() {
    case "${FXM3_PRIVATE_ENGINE:-}" in fxm3f|fxm3g|fxm3i|fxbr) ;; *) fail 'select a disposable M3 Debian Docker lane';; esac
    [ -f /.dockerenv ] && [ -f /usr/local/share/fartex-m1e-test-lane ] || fail 'run inside the Debian lane container'
    [ -z "${DOCKER_HOST:-}" ] && [ -z "${DOCKER_CONTEXT:-}" ] || fail 'use the lane-local Docker socket'
    [ "$(docker context show)" = default ] || fail 'use the default context inside the lane'
    [ -S /var/run/docker.sock ] &&
        [ "$(docker context inspect default --format '{{.Endpoints.docker.Host}}')" = unix:///var/run/docker.sock ] ||
        fail 'use the private lane socket'
    [ "$(docker info --format '{{.Name}}')" = "$(hostname)" ] || fail 'Docker is outside the disposable lane'
}

stack_container() {
    require_private_engine
    project=${FXM3_PROJECT:-fartex}
    case "$project" in fartex|"$FXM3_PRIVATE_ENGINE"*) ;; *) fail 'invalid disposable project';; esac
    id=$(docker ps -q --filter "label=com.docker.compose.project=$project" \
        --filter "label=com.docker.compose.service=$1")
    case "$id" in ''|*[!0-9a-f]*) fail "expected one running $1 container in the disposable project";; esac
    printf '%s\n' "$id"
}

require_cgroup_limit() (
    limits=$(docker inspect --format '{{.HostConfig.Memory}} {{.HostConfig.NanoCpus}}' "$1")
    read -r memory cpus <<EOF
$limits
EOF
    [ "$memory" -gt 0 ] && [ "$memory" -le 2147483648 ] &&
        [ "$cpus" -gt 0 ] && [ "$cpus" -le 2000000000 ] || fail 'expected a worker memory and CPU limit'
)

bounded_scratch() (
    pid=$(docker inspect --format '{{.State.Pid}}' "$1")
    case "$pid" in ''|*[!0-9]*) fail 'invalid worker PID';; esac
    [ "$pid" -gt 1 ] || fail 'worker is stopped'
    awk '$5 == "/scratch" && / - tmpfs / {found++} END {exit found != 1}' "/proc/$pid/mountinfo" ||
        fail 'worker scratch is not an independent tmpfs'
    path="/proc/$pid/root/scratch"
    size=$(stat -f -c '%b %S' "$path" | awk '{printf "%.0f\n", $1*$2}')
    [ "$size" -gt 8388608 ] && [ "$size" -le 268435456 ] || fail 'worker scratch has an unsafe size'
    printf '%s\n' "$path"
)

valid_id() { printf '%s\n' "$1" | grep -Eq '^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$'; }

stack_login() {
    api_id=$(stack_container api)
    port=$(docker port "$api_id" 7780/tcp | sed -n 's/^127\.0\.0\.1:\([0-9][0-9]*\)$/\1/p')
    case "$port" in ''|*[!0-9]*) fail 'expected one private IPv4 portal port';; esac
    portal="http://127.0.0.1:$port"
    launcher=${FXM3_LAUNCHER:-/rel/fartex-linux-amd64}
    token=$(FARTEX_HOME="${FXM3_HOME:-/fxhome}" "$launcher" login-link 2>/dev/null |
        sed -n 's/^Sign in: .*\/login#token=//p')
    printf '%s\n' "$token" | grep -Eq '^[A-Za-z0-9_-]{43}$' || fail 'could not get a test sign-in link'
    cookie=$(printf '{"token":"%s"}' "$token" | curl --fail --silent --max-time 15 -D - -o /dev/null \
        -H 'Content-Type: application/json' -H 'X-Fartex-Request: 1' -H "Origin: $portal" \
        --data-binary @- "$portal/api/v1/session/login" |
        sed -nE 's/^[Ss]et-[Cc]ookie: *(fartex_session=[A-Za-z0-9_-]+);.*/\1/p')
    unset token
    [ -n "$cookie" ] || fail 'test sign-in did not return a session'
}

api() {
    suffix=$1
    shift
    case "$suffix" in /api/v1/*) ;; *) fail 'invalid test API path';; esac
    printf 'header = "Cookie: %s"\n' "$cookie" | curl --fail --silent --show-error --max-time 30 -K - \
        -H 'X-Fartex-Request: 1' -H "Origin: $portal" "$@" "$portal$suffix"
}

approve_fixture_uploads() (
    policy=$(jq -nc --arg actor "$2" '{sources:["upload"],readers:[$actor]}')
    api "$1/analysis-policy" -X PUT -H 'Content-Type: application/json' --data "$policy" |
        jq -e --argjson expected "$policy" '. == $expected' >/dev/null || fail 'fixture policy was not applied'
    printf '%s\n' 'policy=owner_api M2 milestone exit=false M3 milestone exit=false'
)

if [ "${0##*/}" = stack.sh ]; then
    for service in ledger api analysis lake-query yara; do
        stack_container "$service" >/dev/null
    done
    printf '%s\n' 'Disposable analysis fleet is running.'
fi
