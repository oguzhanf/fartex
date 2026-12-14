#!/bin/sh
# Run within a disposable Debian Docker lane with an independent install.
set -eu
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
# shellcheck source=scripts/test/m3/stack.sh
. "$here/stack.sh"

umask 077
work=$(mktemp -d "${TMPDIR:-/tmp}/fxm3f-pressure.XXXXXX")
fill=''
cleanup() {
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
pilot=4
burst=48
total=$((pilot + burst))

# Small per-fixture limits preserve independent DB and original evidence capacity.
sql <<'SQL' >/dev/null
UPDATE analysis_queue_limits SET case_jobs=8, min_free_bytes=8*1024*1024;
SQL

# Generate native synthetic EVTX as in chainsaw/syntheticDumpEVTX. Distinct
# record identifiers make each original unique even within the same case.
python3 - "$work" "$total" <<'PY'
import struct
import sys
from pathlib import Path
from zlib import crc32

directory = Path(sys.argv[1])
total = int(sys.argv[2])

def utf16(text):
    return struct.pack('<H', len(text)) + text.encode('utf-16-le')

def element(xml, base, name, content):
    start = len(xml)
    xml += b'\x01\0\0\0\0' + struct.pack('<I', base + start + 9)
    xml += b'\0' * 6 + utf16(name) + b'\0\0\x02'
    content(xml)
    xml += b'\x04'
    struct.pack_into('<I', xml, start + 1, len(xml) - start - 5)

for number in range(1, total + 1):
    records = 128
    first = records * (number - 1) + 1
    last = first + records - 1
    header = bytearray(4096)
    header[:8] = b'ElfFile\0'
    struct.pack_into('<QIHHHH', header, 24, last + 1, 128, 1, 3, 4096, 1)
    chunk = bytearray(65536)
    chunk[:8] = b'ElfChnk\0'
    struct.pack_into('<QQQQI', chunk, 8, first, last, first, last, 128)
    offset = 512
    for record in range(first, last + 1):
        base = offset + 24
        xml = bytearray(b'\x0f\x01\x01\0')

        def system_fields(data):
            element(data, base, 'EventRecordID', lambda x: x.extend(b'\x05\x0a' + struct.pack('<Q', record)))
            element(data, base, 'EventID', lambda x: x.extend(b'\x05\x06' + struct.pack('<H', 4625)))
            element(data, base, 'Channel', lambda x: x.extend(b'\x05\x01' + utf16('Security')))

        element(xml, base, 'Event', lambda x: element(x, base, 'System', system_fields))
        xml += b'\0'
        size = (24 + len(xml) + 4 + 7) & ~7
        struct.pack_into('<IIQQ', chunk, offset, 0x2A2A, size, record, 134117424000000000)
        chunk[base:base + len(xml)] = xml
        struct.pack_into('<I', chunk, offset + size - 4, size)
        struct.pack_into('<I', chunk, 44, offset)
        offset += size
    struct.pack_into('<II', chunk, 48, offset, crc32(chunk[512:offset]))
    struct.pack_into('<I', chunk, 124, crc32(chunk[128:512], crc32(chunk[:120])))
    struct.pack_into('<I', header, 124, crc32(header[:120]))
    (directory / f'input-{number}').write_bytes(header + chunk)
PY

upload() (
    n=$1
    path="$work/input-$n"
    hash=$(sha256sum < "$path" | cut -d ' ' -f 1)
    bytes=$(wc -c < "$path" | tr -d ' ')
    id=$(api "$case_path/evidence" -F "file=@$path;filename=Security.evtx" | jq -er '.id | strings')
    valid_id "$id" || fail 'upload did not acknowledge committed evidence'
    printf '%s %s %s\n' "$id" "$hash" "$bytes" > "$work/result-$n"
)

grant_inputs() {
    # Grant the synthetic ordinary log to its case operator. Mark the grant
    # reconciled so the test measures normalization separately from rule scans.
    # Use one psql session for the batch. The concurrent producers use HTTP only.
    first=$1 last=$2
    metrics=$({
        for n in $(seq "$first" "$last"); do
            read -r id hash bytes < "$work/result-$n"
            cat <<SQL
BEGIN;
INSERT INTO analysis_sources (case_id,evidence_id,fleet_reconciled_generation)
  SELECT case_id,id,1 FROM evidence WHERE case_id='$case_id' AND id='$id' AND event_log
  AND sha256='$hash' AND size_bytes=$bytes;
INSERT INTO analysis_readers (case_id,evidence_id,actor_id) VALUES ('$case_id','$id','$actor_id') ON CONFLICT DO NOTHING;
SELECT analysis_admit('$case_id','$id','analysis.normalize','m3-fleet-v1',$bytes)->>'state';
COMMIT;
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
grant_inputs 1 "$pilot"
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
fill=$(mktemp "$scratch/.fxm3f-pressure.XXXXXX")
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
grant_inputs "$((pilot + 1))" "$total"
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
