# Sourced only after the lane guard. Pin expectations from the generated
# original and the upload receipt before granting either processing lane.
stack_login
ledger=$(stack_container ledger)
actor=$(api /api/v1/session | jq -er '.operator.id')
FXM3_CASE=$(api /api/v1/cases -H 'Content-Type: application/json' --data '{"title":"Synthetic exit qualification"}' | jq -er '.id')
valid_id "$actor" && valid_id "$FXM3_CASE" || fail 'invalid fixture identities'
export FXM3_CASE
FXM3_SESSION_FILE="$work/session"
FXM3_INPUT="$work/input"
mkdir "$FXM3_INPUT"
printf '%s' "$cookie" > "$FXM3_SESSION_FILE"
python3 "$here/evtx.py" "$work" mixed
file="$work/input-1"
sha=$(sha256sum < "$file" | cut -d ' ' -f 1)
id=$(api "/api/v1/cases/$FXM3_CASE/evidence" -F "file=@$file;filename=Synthetic.evtx" |
    jq -er --arg hash "$sha" --arg c "$FXM3_CASE" 'select(.case_id==$c and .sha256==$hash and .size_bytes==69632 and .event_log) | .id')
valid_id "$id" || fail 'invalid upload'
python3 - "$file" "$FXM3_INPUT" "$FXM3_CASE" "$id" "$FXM3_PORTAL_URL" <<'PY'
import datetime, hashlib, json, struct, sys
from pathlib import Path

_, file, directory, case, evidence, origin = sys.argv
data = Path(file).read_bytes()
sha = hashlib.sha256(data).hexdigest()
def event_id(locator):
    payload = b"fartex/analysis/event-id/v1\0"
    for field in (case, evidence, sha, locator):
        assert len(field) < 128
        payload += bytes([len(field)]) + field.encode("ascii")
    return hashlib.sha256(payload).hexdigest()

offset = 4096 + 512
rows = []
for ordinal in (1, 2):
    magic, size, number = struct.unpack_from("<IIQ", data, offset)
    assert magic == 0x2a2a and number == ordinal
    locator = f"offset:{offset}"
    ref = dict(CaseID=case, EvidenceID=evidence, SHA256=sha, Size=len(data), Format="evtx", Locator=locator)
    rows.append(dict(ID=event_id(locator), Source=evidence, Ref=ref,
                     Best=None, First=None, Last=None, Unknown=True))
    offset += size
source = dict(Source=evidence, Evidence=evidence, Hash=sha, Format="evtx", Size=len(data),
              Parsed=0, Fallback=2, Skipped=0, Rows=rows)
common = dict(Evidence=evidence, Authors=["fartex contributors"])
marker = b"fartex-m3-yara-fixture"
assert data.endswith(marker)
detections = [
    dict(**common, Engine="sigma", Version="duckdb/v2.0.1", Rule="fartex_m3_sigma_marker",
         Revision="2", Digest="cd330371cd5a8aeacf606df21ce6a52f74f8d4745d69734aace915cea7112de3",
         Event=rows[0]["ID"], Locator="offset:4608", Offsets=[]),
    dict(**common, Engine="yara-x", Version="1.25.0", Rule="fartex_m3_fixture",
         Revision="1", Digest="593fd7512a2585350da0c4567ed4ae0b424c75dcd7a6105692de942668e9a76e",
         Event=event_id("offset:0"), Locator="offset:0", Offsets=[dict(offset=len(data)-len(marker), length=len(marker))])]
truth = json.dumps(dict(Mode="synthetic", Case=case, Required=[evidence],
                        Sources=[source], Detections=detections)).encode()
Path(directory, "ground-truth.json").write_bytes(truth)
now = datetime.datetime.now(datetime.timezone.utc)
receipt = dict(Mode="synthetic", Case=case, Origin=origin, TruthSHA256=hashlib.sha256(truth).hexdigest(),
               Approval="fixture", Scope="isolated-defender", Kind="stimulus",
               IsolationAt=now.isoformat(), Expires=(now+datetime.timedelta(minutes=30)).isoformat())
Path(directory, "receipt.json").write_text(json.dumps(receipt))
PY

docker exec -i "$ledger" psql -XqtA -v ON_ERROR_STOP=1 -U fartex -d fartex \
    -v c="$FXM3_CASE" -v e="$id" -v a="$actor" -v sha="$sha" <<'SQL'
BEGIN;
INSERT INTO analysis_sources(case_id,evidence_id)
SELECT e.case_id,e.id FROM evidence e JOIN cases c ON c.id=e.case_id
WHERE e.case_id=:'c' AND e.id=:'e' AND c.created_by=:'a' AND e.event_log
    AND e.sha256=:'sha' AND e.size_bytes=69632 AND e.source->>'type'='upload';
INSERT INTO analysis_readers(case_id,evidence_id,actor_id) VALUES (:'c',:'e',:'a');
COMMIT;
SQL
printf '%s\n' 'mode=synthetic grants=explicit_fixture_processing_and_reader'
deadline=$(( $(date +%s) + 300 ))
until api "/api/v1/cases/$FXM3_CASE/analysis-progress" |
    jq -e '.covered >= 2 and .failed == 0 and .pending == 0 and .deferred == 0 and .active == 0' >/dev/null; do
    [ "$(date +%s)" -lt "$deadline" ] || fail 'fixture analysis timeout'
    sleep 1
done
