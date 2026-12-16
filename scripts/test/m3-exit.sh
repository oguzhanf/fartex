#!/bin/sh
# Run in an independent Debian controller. Never mount the host engine socket.
# Stage m3/ beside this script, including hostile.sh, hostile.Dockerfile and
# hostile.*.mjs. Before disconnecting, load build/browser.Dockerfile's final
# image as fxm3h-browser-base:dev in the private engine (or use FXM3H_PREFIX).
# Set FXM3H_DIST to the absolute path of the reviewed portal build inside
# the controller if web/portal/dist is not staged in the normal repo layout.
set -eu
umask 077
mode=${1:-}
case "$mode" in synthetic|replay|live) ;; *) exit 2 ;; esac
printf 'mode=%s starting qualification\n' "$mode"
if [ "$mode" != live ]; then
    printf 'mode=%s M3 milestone exit=false\n' "$mode"
fi
here=$(CDPATH='' cd -- "$(dirname -- "$0")/m3" && pwd)
. "$here/stack.sh"
require_private_engine
: "${FXM3_NET:?}" "${FXM3_RESULTS:?}" "${FXM3_PORTAL_URL:?}"
export FXM3_PORTAL_URL
case "$FXM3_NET" in ''|host|bridge|none|*[!a-zA-Z0-9_-]*) fail 'private network required';; esac
api_id=$(stack_container api)
docker inspect "$api_id" | jq -e --arg n "$FXM3_NET" '.[0].NetworkSettings.Networks[$n] != null' >/dev/null ||
    fail 'API outside selected network'
# The stock API accepts loopback hostnames. Join only its verified private
# network namespace for reads, leaving the installed host policy unchanged.
case "$FXM3_PORTAL_URL" in http://127.0.0.1:7780) ;; *) fail 'use private kit API loopback origin';; esac
work=$(mktemp -d "/tmp/$FXM3_PRIVATE_ENGINE-exit.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
trap 'exit 1' HUP INT TERM
mkdir -p "$FXM3_RESULTS"
results=$(mktemp -d "$FXM3_RESULTS/$mode.XXXXXX")
printf 'mode=%s result=%s\n' "$mode" "${results##*/}"
printf '{"mode":"%s","status":"failed","milestone":false}\n' "$mode" > "$results/status.json"
if [ "$mode" = synthetic ] && [ -z "${FXM3_INPUT:-}" ]; then
    . "$here/synthetic.sh"
fi
: "${FXM3_INPUT:?}" "${FXM3_SESSION_FILE:?}" "${FXM3_CASE:?}"
valid_id "$FXM3_CASE" || fail 'bad case'
export FXM3_CASE
for file in "$FXM3_INPUT/receipt.json" "$FXM3_INPUT/ground-truth.json" "$FXM3_SESSION_FILE"; do
    [ -s "$file" ] && [ -f "$file" ] && [ ! -L "$file" ] || fail 'missing protected input'
done
exit_check() (
    net=none
    if [ "$1" = /tests/reconcile.mjs ]; then
        net=container:$api_id
        set -- -v "$FXM3_SESSION_FILE:/session:ro" fxm3i-exit:dev node "$@"
    else
        set -- fxm3i-exit:dev node "$@"
    fi
    if [ "$mode" != synthetic ]; then
        [ -f /etc/fxm3/owner.pub ] && [ -f "$FXM3_INPUT/receipt.sig" ] || fail 'owner attestation required'
        set -- -v /etc/fxm3/owner.pub:/owner.pub:ro "$@"
    fi
    docker run --rm --pull never --name fxm3i-check --memory 2g --cpus 2 --network "$net" \
        --read-only --tmpfs /tmp:size=256m --cap-drop ALL --security-opt no-new-privileges \
        -e FXM3_CASE -e FXM3_PORTAL_URL -e GOMAXPROCS=2 -e GOGC=50 \
        -v "$FXM3_INPUT:/input:ro" -v "$results:/results" "$@"
)
exit_check /tests/receipt.mjs "$mode" /input/receipt.json /input/ground-truth.json
# Require both the sealed portal run and its negative controls. Keep this
# invocation's evidence with its receipt, never reuse a previous report.
FXM3H_OFFLINE=1 FXM3H_OUT="$results" sh "$here/hostile.sh" all
[ -s "$results/focus-1.json" ] || fail 'missing rendering-safety report'
exit_check /tests/reconcile.mjs "$mode" /input/ground-truth.json /results
# Pressure always runs against a separate synthetic case in the disposable kit.
sh "$here/pressure.sh" > "$work/pressure"
tail -n 1 "$work/pressure" | jq -Re --arg mode "$mode" '
    split(" ") | map(split("=") | {key:.[0],value:(.[1]|tonumber)}) | from_entries |
    {mode:$mode,fixture:"synthetic",status:"pass",counts:.}' > "$results/pressure.json"
exit_check /tests/receipt.mjs verify-results /results "$mode"
