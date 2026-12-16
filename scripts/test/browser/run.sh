#!/bin/sh
# In a fresh fxbw-engine Debian lane only. Install the analysis kit with
# track_commit_timestamp=on and cap each service at 2 GiB and two CPUs.
# Load fxbw-browser:test and fxm2b-ssh:dev before disconnecting the lane.
# Copy scripts/test/{browser,m2,m3} to /tests, then run sh /tests/browser/run.sh.
# Append --m2-only to skip analysis setup and the other browser checks.
set -eu
set +x

fail() { echo "browser: $*" >&2; exit 1; }

check_image() {
    # Build checks the entire image first as root, then as the runtime UID.
    # At startup /tmp and /results are new mounts. Scan those separately.
    # A traversal error must fail even if find emitted no matches.
    matches=$(find / /tmp /results -xdev \( -iname '*widevine*' -o -iname ms-playwright \
        -o -name .local-browsers -o -name no-browsers \) -print -quit) ||
        fail 'incomplete filesystem scan'
    [ -z "$matches" ] || fail 'unexpected CDM or downloaded browser'
    [ "$PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD" = 1 ] || fail 'browser downloads must be disabled'
    [ "$(dpkg-query -W -f='${Version}' chromium)" = '156.0.8078.149-1~deb12u1' ] ||
        fail 'unexpected system Chromium'
    echo 'Chromium package and filesystem checks passed'
}

case "${1-}" in
    --check-image) check_image; exit 0 ;;
    --inside)
        check_image
        [ "$(id -u)" = 65532 ] || fail 'expected unprivileged browser'
        awk '$2=="00000000" && $8=="00000000" {exit 1}' /proc/net/route ||
            fail 'browser has a default IPv4 route'
        awk '$1~/^0+$/ && $2=="00" && $NF!="lo" {exit 1}' /proc/net/ipv6_route ||
            fail 'browser has a default IPv6 route'
        shift
        case "$*" in ''|--m2-only) ;; *) fail 'unexpected browser mode' ;; esac
        exec node /tests/browser/run.mjs "$@" ;;
    ''|--m2-only) ;;
    *) fail 'unexpected argument' ;;
esac

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
# shellcheck source=scripts/test/m3/stack.sh
. "$here/../m3/stack.sh"
export FXM3_PRIVATE_ENGINE=fxbr FXM3_PROJECT=fartex
export FXM3_HOME=/fxhome FXM3_LAUNCHER=/work/rel1/fartex-linux-amd64
require_private_engine
[ "$(hostname)" = fxbw-engine ] || fail 'expected the disposable browser lane'
routes4=$(ip -4 route show default)
routes6=$(ip -6 route show default)
[ -z "$routes4$routes6" ] && [ ! -e /sys/class/net/eth0 ] || fail 'disconnect the outer engine first'
api_id=$(stack_container api)
ledger=$(stack_container ledger)
for id in $(docker ps -aq); do require_cgroup_limit "$id"; done
docker inspect -f '{{range .Mounts}}{{println .Type .Name .Destination}}{{end}}' "$ledger" |
    grep -qx 'volume fartex-ledger /var/lib/postgresql/data' || fail 'expected the named ledger volume'
sql() {
    docker exec -i "$ledger" psql -XqtA -v ON_ERROR_STOP=1 -U fartex -d fartex "$@"
}
[ "$(sql -c 'SHOW password_encryption')" = scram-sha-256 ] || fail 'expected SCRAM'
if [ "${1-}" != --m2-only ]; then
    [ "$(sql -c 'SHOW track_commit_timestamp')" = on ] || fail 'commit tracking must be enabled'
fi

# The browser shares only the API network namespace so loopback is the kit's
# own portal. Remove the default route there too. Preserve local kit traffic.
pid=$(docker inspect -f '{{.State.Pid}}' "$api_id")
[ "$pid" -gt 1 ] || fail 'API is stopped'
for family in -4 -6; do
    nsenter -t "$pid" -n ip "$family" route flush default
done
echo 'Private engine disconnected. Browser will verify its own route table.'

umask 077
work=$(mktemp -d /tmp/fxbw.XXXXXXXX)
results=$work/results
mkdir "$results"
chown 65532:65532 "$results"
echo "Results in $results"
stack_login
# The launcher emits its single-use link only into this pipe. Neither the
# cookie nor the link is an argument, environment variable or disk artifact.
reviewer_name="reviewer-$(cut -c1-8 /proc/sys/kernel/random/uuid)"
reviewer=$(FARTEX_HOME="$FXM3_HOME" "$FXM3_LAUNCHER" operator add --approver "$reviewer_name" 2>/dev/null |
    sed -nE 's/^Sign in: .*\/login#token=([A-Za-z0-9_-]{43})$/{"token":"\1"}/p' |
    curl --fail --silent --max-time 15 -D - -o /dev/null -H 'Content-Type: application/json' \
        -H 'X-Fartex-Request: 1' -H "Origin: $portal" --data-binary @- "$portal/api/v1/session/login" |
    sed -nE 's/^[Ss]et-[Cc]ookie: *(fartex_session=[A-Za-z0-9_-]+);.*/\1/p')
[ -n "$reviewer" ] && [ "$reviewer" != "$cookie" ] || fail 'expected an independent reviewer'

if [ "${1-}" = --m2-only ]; then
    printf '{"cookie":"%s","reviewerCookie":"%s"}\n' "$cookie" "$reviewer" |
        python3 -B "$here/m2_browser.py" "$api_id" "$results" --m2-only
    unset cookie reviewer
    jq -e '.ran > 0 and any(.checks[]; .ran and .name!="launch" and .name!="origin")' \
        "$results/report.json" >/dev/null || fail 'zero functional checks ran'
    exit 0
fi

actor=$(api /api/v1/session | jq -er '.operator.id')
case_id=$(api /api/v1/cases -H 'Content-Type: application/json' \
    --data '{"title":"Synthetic analysis review"}' | jq -er '.id')
valid_id "$actor" || fail 'invalid fixture operator'
valid_id "$case_id" || fail 'invalid fixture case'
base="/api/v1/cases/$case_id"
approve_fixture_uploads "$base" "$actor"
python3 "$here/../m3/evtx.py" "$work" mixed
evidence=$(api "$base/evidence" -F "file=@$work/input-1;filename=Synthetic.evtx" |
    jq -er 'select(.size_bytes == 69632 and .event_log) | .id')
valid_id "$evidence" || fail 'invalid evidence'
deadline=$(( $(date +%s) + 300 ))
until api "$base/analysis-progress" |
    jq -e '.covered >= 2 and .failed == 0 and .pending == 0 and .deferred == 0 and .active == 0' >/dev/null; do
    [ "$(date +%s)" -lt "$deadline" ] || fail 'synthetic analysis timeout'
    sleep 1
done
echo 'Synthetic analysis ready'

# Legacy findings are separate from the event lake. Commit one manual
# synthetic finding on each browser signal, following the M9 fixture.
record_findings() {
    # Only these non-secret timestamps are shared with the browser UID.
    umask 022
    set -C
    for index in 1 2 3 4 5; do
        while [ ! -f "$results/ready-$index" ]; do sleep 0.1; done
        stamp=$(sql -v c="$case_id" -v e="$evidence" -v number="$index" <<'SQL'
BEGIN;
INSERT INTO findings(id,case_id,evidence_id,title,summary,certainty,severity,source,created_by)
SELECT gen_random_uuid(),case_id,id,'Synthetic observation ' || :'number','Synthetic analysis review',
       'observed','info',jsonb_build_object('sha256',sha256),'browser-fixture'
FROM evidence WHERE id=:'e' AND case_id=:'c' RETURNING id AS finding \gset
INSERT INTO finding_evidence(finding_id,evidence_id) VALUES (:'finding',:'e');
INSERT INTO case_events(case_id,at,type,payload)
SELECT case_id,now(),'finding.recorded',
    jsonb_build_object('finding_id',id,'title',title,'severity',severity,'evidence_id',evidence_id)
FROM findings WHERE id=:'finding';
COMMIT;
SELECT floor(extract(epoch FROM pg_xact_commit_timestamp(xmin))*1000)::bigint
FROM findings WHERE id=:'finding';
SQL
)
        case "$stamp" in ''|*[!0-9]*) fail 'missing commit timestamp' ;; esac
        printf '%s\n' "$stamp" > "$results/commit-$index"
    done
}
record_findings &
writer=$!
trap 'kill "$writer" 2>/dev/null || true' EXIT
trap 'exit 1' HUP INT TERM
status=0
printf '{"cookie":"%s","reviewerCookie":"%s","caseId":"%s","findingTrigger":true}\n' \
    "$cookie" "$reviewer" "$case_id" |
    python3 -B "$here/m2_browser.py" "$api_id" "$results" || status=$?
unset cookie reviewer
jq -e '.ran > 0 and any(.checks[]; .ran and .name!="launch" and .name!="origin")' \
    "$results/report.json" >/dev/null || fail 'zero functional checks ran'
exit "$status"
