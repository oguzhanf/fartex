"""An actual offline M1 installation with synthetic enrolled and detection rows."""
import os
from pathlib import Path
import uuid

from driver import FX, login, pinned, request, require, run, service_id, upload, verify


def upgrade_m1(bundle, digest):
    root = Path("/m1")
    old = root / "fartex-linux-amd64"
    baseline, = root.glob("fartex-bundle-*-amd64.tar")
    pinned(old, root)
    checksum = pinned(baseline, root)
    require(checksum != digest)
    run(old, "install", "--engine", "docker", "--yes", "--no-open", "--bundle", baseline,
        "--sha256", checksum, env=dict(os.environ, FARTEX_ANALYSIS="0"))
    owner = login("login-link", launcher=old)
    case = request("/api/v1/cases", 201, {"title": "Synthetic M1 upgrade"}, owner)["id"]
    evidence = upload(owner, "/api/v1/cases/" + case)
    first = verify(owner, evidence)
    ids = dict(c=case, e=evidence.split("/")[-1])
    for key in ("endpoint", "collection", "run", "finding"):
        ids[key] = str(uuid.uuid4())
    variables = [arg for key, value in ids.items() for arg in ("-v", key + "=" + str(uuid.UUID(value)))]

    def sql(statement):
        return run("docker", "exec", "-i", service_id("ledger"), "psql", "-XqtA",
                   "-U", "fartex", "-d", "fartex", "-v", "ON_ERROR_STOP=1",
                   *variables, input=statement.encode()).strip()

    require(sql("SELECT max(version) FROM schema_migrations") == b"14")
    # Model an enrolled collection that deduplicated against the real upload.
    # This tests existing M1 records, without contacting a client.
    sql("""
        BEGIN;
        INSERT INTO endpoints(id,collector_client_id,hostname,os,first_seen_at,last_seen_at)
        VALUES (:'endpoint','C.0123456789abcdef','fixture','windows',now(),now());
        INSERT INTO collections(id,case_id,endpoint_id,profile,status,limits,requested_by,requested_at,finished_at)
        VALUES (:'collection',:'c',:'endpoint','triage-windows','done','{}','fixture',now(),now());
        INSERT INTO collection_files(collection_id,key,original_path,status,evidence_id,size_bytes,at)
        SELECT :'collection','fixture','sample.txt','stored',id,size_bytes,now()
        FROM evidence WHERE case_id=:'c' AND id=:'e';
        INSERT INTO detection_runs(id,case_id,evidence_id,engine,engine_version,ruleset_version,status)
        VALUES (:'run',:'c',:'e','fixture','1','1','done');
        INSERT INTO findings(id,case_id,ref,kind,title,summary,source,created_by,rule_id,run_id,evidence_id,occurrence_count)
        VALUES (:'finding',:'c','F-0001','rule_match','Synthetic','Fixture','{}','detect','fixture',:'run',:'e',1);
        INSERT INTO finding_occurrences(finding_id,case_id,evidence_id,channel,event_id,record_id)
        VALUES (:'finding',:'c',:'e','Security',4625,42);
        UPDATE cases SET finding_seq=1 WHERE id=:'c';
        COMMIT;
    """)
    path = """
        SELECT count(*) FROM endpoints p JOIN collections c ON c.endpoint_id=p.id
        JOIN collection_files cf ON cf.collection_id=c.id
        JOIN evidence e ON e.id=cf.evidence_id AND e.case_id=c.case_id
        JOIN detection_runs r ON r.case_id=c.case_id AND r.evidence_id=e.id
        JOIN findings f ON f.case_id=c.case_id AND f.run_id=r.id AND f.evidence_id=e.id
        JOIN finding_occurrences o ON o.finding_id=f.id AND o.case_id=c.case_id AND o.evidence_id=e.id
        WHERE p.id=:'endpoint' AND p.collector_client_id='C.0123456789abcdef'
          AND c.id=:'collection' AND c.case_id=:'c' AND c.status='done'
          AND cf.status='stored' AND e.id=:'e' AND cf.size_bytes=e.size_bytes
          AND r.id=:'run' AND r.status='done' AND f.id=:'finding' AND f.rule_id='fixture'
          AND o.channel='Security' AND o.record_id=42 AND o.event_id=4625
    """
    require(sql(path) == b"1")
    run(FX, "update", "--yes", "--no-open", "--bundle", bundle, "--sha256", digest)
    version = int(sql("SELECT max(version) FROM schema_migrations"))
    require(version >= 24 and sql(path) == b"1")
    require(verify(login("login-link"), evidence) == first)
    return dict(baseline_sha256=checksum, schema_before=14, schema_after=version,
                source="synthetic enrolled collection and finding linked to uploaded original")
