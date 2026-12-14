#!/bin/sh
# Run with sh inside an independent install in the disposable Debian lane.
# Qualification pack v2 changes only Sigma. The YARA source and pin stay v1.
set -eu
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
# shellcheck source=scripts/test/m3/stack.sh
. "$here/stack.sh"
require_private_engine
umask 077
work=$(mktemp -d "${TMPDIR:-/tmp}/$FXM3_PRIVATE_ENGINE-positive.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
trap 'exit 1' HUP INT TERM
ledger=$(stack_container ledger)
for service in analysis lake-query yara; do
    require_cgroup_limit "$(stack_container "$service")"
done
stack_login

python3 "$here/evtx.py" "$work" positive
file="$work/input-1"
hash=$(sha256sum < "$file" | cut -d ' ' -f 1)
bytes=$(wc -c < "$file" | tr -d ' ')
actor=$(api /api/v1/session | jq -er '.operator.id')
case_id=$(api /api/v1/cases -H 'Content-Type: application/json' --data '{"title":"Synthetic detection verification"}' | jq -er '.id')
valid_id "$case_id" && valid_id "$actor" || fail 'invalid synthetic case identity'
path="/api/v1/cases/$case_id"
id=$(api "$path/evidence" -F "file=@$file;filename=Synthetic.evtx" |
    jq -er --arg hash "$hash" --argjson bytes "$bytes" --arg c "$case_id" '
        select(.case_id == $c and .sha256 == $hash and .size_bytes == $bytes and .event_log) | .id')
valid_id "$id" || fail 'unexpected upload identity'

sql() {
    docker exec -i "$ledger" psql -XqtA -v ON_ERROR_STOP=1 -U fartex -d fartex \
        -v c="$case_id" -v e="$id" -v a="$actor" -v sha="$hash" -v bytes="$bytes"
}

# The owner grants just this committed upload to its creator. Let the fleet
# reconcile both lanes. No job, finding or evidence metadata is seeded here.
sql <<'SQL'
BEGIN;
INSERT INTO analysis_sources (case_id,evidence_id)
SELECT e.case_id,e.id FROM evidence e JOIN cases c ON c.id=e.case_id
WHERE e.case_id=:'c' AND e.id=:'e' AND c.created_by=:'a' AND e.event_log
    AND e.sha256=:'sha' AND e.size_bytes=:'bytes' AND e.source->>'type'='upload';
INSERT INTO analysis_readers (case_id,evidence_id,actor_id) VALUES (:'c',:'e',:'a');
COMMIT;
SQL

deadline=$(( $(date +%s) + 300 ))
while :; do
    state=$(sql <<'SQL'
SELECT CASE WHEN bool_or(j.status='failed') THEN 'failed'
    WHEN count(DISTINCT i.kind) FILTER (WHERE j.status='done')=2 THEN 'done' ELSE 'waiting' END
FROM analysis_intents i LEFT JOIN jobs j ON j.id=i.job_id
WHERE i.case_id=:'c' AND i.evidence_id=:'e' AND i.kind IN ('analysis.normalize','analysis.scan');
SQL
)
    [ "$state" != done ] || break
    [ "$state" = waiting ] && [ "$(date +%s)" -lt "$deadline" ] || fail 'both analysis lanes must finish'
    sleep 1
done

api "$path/event-records?include_unknown=true&equal_field=evidence_id&equal_value=$id" > "$work/events"
jq -e --arg c "$case_id" --arg e "$id" --arg sha "$hash" --argjson size "$bytes" '
    (.items | length) == 1 and (.items[0] |
        (.id | test("^[a-f0-9]{64}$")) and .ref.case_id == $c and .ref.evidence_id == $e and
        .ref.sha256 == $sha and .ref.size == $size and .ref.format == "evtx" and
        ([.fields.channel.parts[].text] | join("")) == "fartex_m3_fixture_marker")
' "$work/events" >/dev/null || fail 'expected the synthetic EVTX channel in event search'

# Legacy HTTP findings exclude lake rows. Read only the actor-scoped links
# and receipts as fartex_api, then cross-check their IDs as the fixture owner.
sql > "$work/receipts" <<'SQL'
SET ROLE fartex_api;
SELECT jsonb_agg(link || receipt)
FROM jsonb_array_elements(lake_find_occurrences(:'c',:'e',:'a',0,10)) link
CROSS JOIN LATERAL jsonb_array_elements(
    lake_read_match_receipts(:'c',:'e',:'a',(link->>'OccurrenceID')::bigint)) receipt;
SQL
sql > "$work/findings" <<'SQL'
SELECT jsonb_agg(jsonb_build_array(f.id,o.id,f.rule_id,f.source->>'engine',f.run_id,f.source->>'rule_digest'))
FROM findings f JOIN finding_occurrences o ON o.finding_id=f.id AND o.case_id=f.case_id AND o.evidence_id=f.evidence_id
WHERE f.case_id=:'c' AND f.evidence_id=:'e' AND f.lake_derived AND f.kind='rule_match';
SQL
jq -es --slurpfile events "$work/events" --arg marker 'fartex-m3-yara-fixture' '
    $events[0].items[0] as $event | .[0] as $receipts | .[1] as $findings |
    ($receipts | length) == 2 and ($findings | length) == 2 and
    ([$receipts[] | [.FindingID,.OccurrenceID,.RuleID,.Engine,.RunID,.RuleDigest]] | sort) == ($findings | sort) and
    all($receipts[]; .Ref.CaseID == $event.ref.case_id and .Ref.EvidenceID == $event.ref.evidence_id and
        .Ref.SHA256 == $event.ref.sha256 and .Ref.Size == $event.ref.size and .Ref.Format == "evtx") and
    any($receipts[]; .Engine == "sigma" and .RuleID == "fartex_m3_sigma_marker" and .RuleVersion == "2" and
        .Ref.Locator == $event.ref.locator and .EventID == $event.id and (.GenerationID | length) > 0 and
        (.SegmentID | length) > 0) and
    any($receipts[]; .Engine == "yara-x" and .RuleID == "fartex_m3_fixture" and .RuleVersion == "1" and
        .Ref.Locator == "offset:0" and .FileOffsets == [{Offset: ($event.ref.size - ($marker|length)), Length: ($marker|length)}])
' "$work/receipts" "$work/findings" >/dev/null || fail 'expected matching Sigma and YARA findings and scoped receipts'
api "/api/v1/evidence/$id/custody" | jq -e '.chain_valid == true' >/dev/null
api "/api/v1/evidence/$id/content" > "$work/original"
cmp "$file" "$work/original" || fail 'custody bytes changed'
printf 'events=1 findings=2 sigma_receipts=1 yara_receipts=1 custody=verified\n'
