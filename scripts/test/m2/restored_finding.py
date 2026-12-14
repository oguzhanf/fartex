"""Synthetic EVTX only. Explicit fixture grants, no production grant policy."""
import hashlib
import json
from pathlib import Path
import sys
import time
import uuid

from driver import request, require, run, service_id


def sql(case, evidence, actor, statement):
    return run("docker", "exec", "-i", service_id("ledger"), "psql", "-XqtA",
               "-v", "ON_ERROR_STOP=1", "-U", "fartex", "-d", "fartex",
               "-v", "c=" + str(uuid.UUID(case)), "-v", "e=" + str(uuid.UUID(evidence)),
               "-v", "a=" + str(uuid.UUID(actor)), input=statement.encode()).strip()


def analyze(owner, data):
    case = request("/api/v1/cases", 201, {"title": "M2 synthetic EVTX"}, owner)["id"]
    actor = request("/api/v1/session", cookie=owner)["operator"]["id"]
    body = (b'--fxevtx\r\nContent-Disposition: form-data; name="file"; filename="Synthetic.evtx"\r\n'
            b'Content-Type: application/octet-stream\r\n\r\n' + data + b'\r\n--fxevtx--\r\n')
    row = request("/api/v1/cases/" + case + "/evidence", 201, body, owner,
                  "multipart/form-data; boundary=fxevtx")
    digest = hashlib.sha256(data).hexdigest()
    require(row["case_id"] == case and row["event_log"] and row["sha256"] == digest
            and row["size_bytes"] == len(data))
    evidence = row["id"]
    sql(case, evidence, actor, """
        BEGIN;
        INSERT INTO analysis_sources(case_id,evidence_id)
        SELECT e.case_id,e.id FROM evidence e JOIN cases c ON c.id=e.case_id
        WHERE e.case_id=:'c' AND e.id=:'e' AND c.created_by=:'a'
        AND e.event_log AND e.source->>'type'='upload';
        INSERT INTO analysis_readers(case_id,evidence_id,actor_id) VALUES (:'c',:'e',:'a');
        COMMIT;
    """)
    deadline = time.monotonic() + 300
    while True:
        state = sql(case, evidence, actor, """
            SELECT CASE WHEN bool_or(j.status='failed') THEN 'failed'
              WHEN count(DISTINCT i.kind) FILTER (WHERE j.status='done')=2 THEN 'done'
              ELSE 'waiting' END
            FROM analysis_intents i LEFT JOIN jobs j ON j.id=i.job_id
            WHERE i.case_id=:'c' AND i.evidence_id=:'e' AND i.kind IN ('analysis.normalize','analysis.scan');
        """)
        if state == b"done":
            break
        require(state == b"waiting" and time.monotonic() < deadline)
        time.sleep(1)
    event, = request("/api/v1/cases/" + case + "/event-records?include_unknown=true"
                     "&equal_field=evidence_id&equal_value=" + evidence, cookie=owner)["items"]
    ref = event["ref"]
    require(ref["case_id"] == case and ref["evidence_id"] == evidence and ref["sha256"] == digest
            and ref["size"] == len(data) and ref["format"] == "evtx"
            and "".join(p["text"] for p in event["fields"]["channel"]["parts"]) == "fartex_m3_fixture_marker")
    receipt, = json.loads(sql(case, evidence, actor, """
        SET ROLE fartex_api;
        SELECT jsonb_agg(link || receipt)
        FROM jsonb_array_elements(lake_find_occurrences(:'c',:'e',:'a',0,10)) link
        CROSS JOIN LATERAL jsonb_array_elements(
          lake_read_match_receipts(:'c',:'e',:'a',(link->>'OccurrenceID')::bigint)) receipt
        WHERE receipt->>'Engine'='sigma';
    """))
    require(receipt["FindingID"] and receipt["OccurrenceID"] and receipt["EventID"] == event["id"]
            and receipt["Ref"]["Locator"] == ref["locator"] and receipt["Ref"]["SHA256"] == digest
            and receipt["RuleID"] == "fartex_m3_sigma_marker" and receipt["RuleVersion"] == "2"
            and receipt["RuleDigest"])
    return evidence, receipt["FindingID"], (digest, ref["locator"], receipt["RuleDigest"])


def seed(owner, work):
    run(sys.executable, Path(__file__).resolve().parents[1] / "m3/evtx.py", work, "positive")
    return analyze(owner, (work / "input-1").read_bytes())


def reproduce(owner, before):
    evidence, finding, expected = before
    path = "/api/v1/evidence/" + evidence
    data = request(path + "/content", cookie=owner, raw=True)
    require(hashlib.sha256(data).hexdigest() == expected[0])
    require(request(path + "/custody", cookie=owner)["chain_valid"] is True)
    # A fresh case prevents an old segment or a deduplicated job satisfying the check.
    new_evidence, new_finding, actual = analyze(owner, data)
    require(new_evidence != evidence and new_finding != finding and actual == expected)
