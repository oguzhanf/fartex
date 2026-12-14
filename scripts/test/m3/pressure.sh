#!/bin/sh
# Run within a disposable Debian Docker lane with an independent install.
set -eu
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
# shellcheck source=scripts/test/m3/stack.sh
. "$here/stack.sh"

umask 077
require_private_engine
work=$(mktemp -d "${TMPDIR:-/tmp}/$FXM3_PRIVATE_ENGINE-pressure.XXXXXX")
fill=''
pressure_hook=''
cleanup() {
    if [ -n "$pressure_hook" ]; then
        sql <<'SQL'
DROP TRIGGER fxbr_pressure_only ON analysis_sources;
DROP FUNCTION fxbr_pressure_only();
SQL
    fi
    [ -z "$fill" ] || rm -f -- "$fill"
    rm -rf -- "$work"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

ledger=$(stack_container ledger)
normalizer=$(stack_container analysis)
query=$(stack_container lake-query)
require_cgroup_limit "$normalizer"
require_cgroup_limit "$query"
scratch=$(bounded_scratch "$normalizer")
stack_login

sql() {
    docker exec -i "$ledger" psql -XqtA -v ON_ERROR_STOP=1 -U fartex -d fartex
}

case_id=$(api /api/v1/cases -H 'Content-Type: application/json' --data '{"title":"Synthetic pressure recovery"}' | jq -er .id)
actor_id=$(api /api/v1/session | jq -er .operator.id)
valid_id "$case_id" && valid_id "$actor_id" || fail 'invalid pressure fixture identity'
case_path="/api/v1/cases/$case_id"
approve_fixture_uploads "$case_path" "$actor_id"
pilot=4
burst=48
total=$((pilot + burst))

# Small per-fixture limits preserve independent DB and original evidence capacity.
sql <<SQL >/dev/null
BEGIN;
UPDATE analysis_queue_limits SET case_jobs=8, min_free_bytes=8*1024*1024;
-- Isolate normalization throughput for this case only. Policy still creates
-- both permissions. Suppress the automatic two-lane dispatch before it races
-- the batch admission below, and remove this fixture hook on exit.
CREATE FUNCTION fxbr_pressure_only() RETURNS trigger LANGUAGE plpgsql AS '
BEGIN
    NEW.fleet_reconciled_generation := NEW.generation;
    RETURN NEW;
END';
CREATE TRIGGER fxbr_pressure_only BEFORE INSERT ON analysis_sources
FOR EACH ROW WHEN (NEW.case_id='$case_id') EXECUTE FUNCTION fxbr_pressure_only();
COMMIT;
SQL
pressure_hook=1

python3 "$here/evtx.py" "$work" "$total"

upload() (
    n=$1
    path="$work/input-$n"
    hash=$(sha256sum < "$path" | cut -d ' ' -f 1)
    bytes=$(wc -c < "$path" | tr -d ' ')
    id=$(api "$case_path/evidence" -F "file=@$path;filename=Security.evtx" | jq -er '.id | strings')
    valid_id "$id" || fail 'upload did not acknowledge committed evidence'
    printf '%s %s %s\n' "$id" "$hash" "$bytes" > "$work/result-$n"
)

admit_inputs() {
    # Use one psql session for the batch. The concurrent producers use HTTP only.
    first=$1 last=$2
    metrics=$({
        for n in $(seq "$first" "$last"); do
            read -r id hash bytes < "$work/result-$n"
            cat <<SQL
SELECT analysis_admit(e.case_id,e.id,'analysis.normalize','m3-fleet-v1',e.size_bytes)->>'state'
FROM evidence e JOIN analysis_readers r ON r.case_id=e.case_id AND r.evidence_id=e.id
WHERE e.case_id='$case_id' AND e.id='$id' AND e.event_log AND e.sha256='$hash'
  AND e.size_bytes=$bytes AND r.actor_id='$actor_id';
SQL
        done
    } | sql)
    printf '%s\n' "$metrics" | awk -v count="$((last - first + 1))" '
        $0 != "admitted" && $0 != "deferred" { invalid=1 }
        END { exit invalid || NR != count }
    ' || fail 'synthetic custody evidence was not admitted or deferred'
}

milliseconds() { date +%s%3N; }
counts() {
    sql <<SQL
SELECT count(*) FILTER (WHERE i.job_id IS NOT NULL AND i.finished_at IS NULL),
       count(*) FILTER (WHERE i.job_id IS NULL AND i.finished_at IS NULL),
       count(*) FILTER (WHERE j.status='done'), count(*) FILTER (WHERE j.status='failed'),
       COALESCE(sum(j.attempts) FILTER (WHERE i.finished_at IS NULL), 0)
FROM analysis_intents i LEFT JOIN jobs j ON j.id=i.job_id
WHERE i.case_id='$case_id' AND i.kind='analysis.normalize';
SQL
}

wait_processed() {
    want=$1
    end=$(( $(date +%s) + 300 ))
    until [ "$(counts | cut -d '|' -f 3)" -eq "$want" ]; do
        [ "$(date +%s)" -lt "$end" ] || fail 'processing failed to resume before the deadline'
        sleep 1
    done
}

for n in $(seq "$pilot"); do upload "$n"; done
admit_inputs 1 "$pilot"
wait_processed "$pilot"
# Measure normalization service time from the persisted jobs, separate from
# upload and one-second controller polling latency.
pilot_ms=$(sql <<SQL
SELECT greatest(1, round(1000*extract(epoch FROM max(j.finished_at)-min(j.created_at)))::bigint)
FROM jobs j JOIN analysis_intents i ON i.job_id=j.id
WHERE i.case_id='$case_id' AND i.kind='analysis.normalize';
SQL
)
old_event=$(api "$case_path/event-records?limit=1&include_unknown=true" | jq -er '.items[0].id')
printf 'baseline_processed=%s baseline_ms=%s\n' "$pilot" "$pilot_ms"

# The fill path is an exclusive file on a validated, cgroup-charged tmpfs
# attached only to the normalizer. Exhaustion of that mount is expected.
fill=$(mktemp "$scratch/.$FXM3_PRIVATE_ENGINE-pressure.XXXXXX")
dd if=/dev/zero of="$fill" bs=1M count=257 2>/dev/null && fail 'private scratch unexpectedly exceeds its 256 MiB bound'
[ "$(stat -f -c '%a' "$scratch")" -eq 0 ] || fail 'private scratch was not exhausted'

start=$(milliseconds)
producers=''
for lane in 1 2 3 4; do
    (
        n=$((pilot + lane))
        while [ "$n" -le $((pilot + burst)) ]; do
            upload "$n"
            n=$((n + 4))
        done
    ) &
    producers="$producers $!"
done
producer_failed=0
for pid in $producers; do
    wait "$pid" || producer_failed=1
done
[ "$producer_failed" -eq 0 ] || fail 'synthetic ingress did not complete'
admit_inputs "$((pilot + 1))" "$total"
burst_ms=$(( $(milliseconds) - start ))
printf 'ingress_accepted=%s ingress_ms=%s\n' "$burst" "$burst_ms"
[ "$burst_ms" -gt 0 ] && [ $((burst * pilot_ms)) -gt $((pilot * burst_ms)) ] || fail 'ingress did not exceed measured processing throughput'

parked=$(counts)
printf 'paused_queued_deferred_processed_failed_attempts=%s\n' "$parked"
[ "$parked" = "8|$((burst - 8))|$pilot|0|0" ] || fail 'queue limit, deferred count or pressure attempts do not reconcile'
deadline=$(( $(date +%s) + 10 ))
until api "$case_path/analysis-progress" | jq -e --argjson deferred "$((burst - 8))" \
    '.state == "partial" and .pending == 8 and .deferred == $deferred and .active == 0 and .failed == 0 and .reason == "storage_pressure"' >/dev/null; do
    [ "$(date +%s)" -lt "$deadline" ] || fail 'API progress did not record scratch pressure'
    sleep 1
done
api "$case_path/event-records/$old_event" | jq -e --arg id "$old_event" '.id == $id' >/dev/null
sleep 2
[ "$(counts)" = "$parked" ] || fail 'a retry attempt or checkpoint advanced while scratch was full'

rm -f -- "$fill"
fill=''
wait_processed "$total"
[ "$(counts)" = "0|0|$total|0|0" ] || fail 'pending, deferred and terminal totals do not reconcile'
api "$case_path/analysis-progress" | jq -e --argjson total "$total" \
    '.covered >= $total and .pending == 0 and .deferred == 0 and .active == 0 and .failed == 0' >/dev/null
visible=$(sql <<SQL
SELECT count(*) FROM lake_generations
WHERE case_id='$case_id' AND active AND status IN ('complete','partial');
SQL
)
[ "$visible" -eq "$total" ] || fail 'complete or partial visible generations do not reconcile'
bad_checkpoints=$(sql <<SQL
SELECT count(*) FROM analysis_intents i JOIN jobs j ON j.id=i.job_id
WHERE i.case_id='$case_id' AND i.kind='analysis.normalize' AND (j.attempts<>1 OR j.analysis_generation<>1);
SQL
)
[ "$bad_checkpoints" -eq 0 ] || fail 'resumed work did not preserve its attempt checkpoint'
for n in $(seq "$total"); do
    read -r id want _ < "$work/result-$n"
    got=$(api "/api/v1/evidence/$id/content" | sha256sum | cut -d ' ' -f 1)
    [ "$got" = "$want" ] || fail 'custody hash changed under pressure'
    api "/api/v1/evidence/$id/custody" | jq -e '.chain_valid == true' >/dev/null
done
printf 'pilot=%s pilot_ms=%s burst=%s burst_ms=%s peak_queued=8 deferred=%s accepted=%s processed=%s failed=0 rejected=0 visible=%s\n' \
    "$pilot" "$pilot_ms" "$burst" "$burst_ms" "$((burst - 8))" "$total" "$total" "$visible"
