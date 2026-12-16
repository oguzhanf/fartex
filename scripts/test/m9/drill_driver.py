"""Single-use, offline M1e lane. Emit observations only, never recovery receipts."""
import errno
import hashlib
import http.client
import json
import os
import re
import subprocess
from pathlib import Path
import signal
import socket
import stat
import sys
import tempfile
import time

sys.path.insert(0, "/src/scripts/test/m2")
from driver import (FX, REL, ORIGINAL, audit_sql, check_preloaded_engine, login,
                    pinned, request, require, run, service_id, stopped, unreadable,
                    upload, verify)


def engine():
    check_preloaded_engine()
    require(run("docker", "context", "show").strip() == b"default")
    require(run("docker", "context", "inspect", "default", "--format",
                "{{.Endpoints.docker.Host}}").strip() == b"unix:///var/run/docker.sock")
    require(run("docker", "info", "--format", "{{.Name}}").decode().strip() == socket.gethostname())


def isolate():
    require(Path("/.dockerenv").is_file() and Path("/usr/local/share/fartex-m1e-test-lane").is_file())
    require(not any(os.getenv(k) for k in ("DOCKER_HOST", "DOCKER_CONFIG", "DOCKER_CONTEXT")))
    require(os.getenv("FARTEX_HOME") == "/fxhome" and not os.path.lexists("/fxhome"))
    require(set(os.listdir("/sys/class/net")) <= {"lo", "docker0"})
    for family in ("-4", "-6"):
        require(not run("ip", family, "route", "show", "default").strip())
    engine()
    require(not run("docker", "ps", "-aq").strip())
    require(not run("docker", "volume", "ls", "-q").strip())


def wait_until(predicate):
    limit = time.monotonic() + 90
    while not predicate():
        require(time.monotonic() < limit)
        time.sleep(1)


def healthy(cid):
    wait_until(lambda: run("docker", "inspect", "-f", "{{.State.Health.Status}}",
                           cid, timeout=10).strip() == b"healthy")


def require_scram():
    # The historical kit initializes its named volume with SCRAM for service
    # peers but trusts TCP loopback. Include loopback before any sidecar runs.
    ledger = service_id("ledger")
    require(run("docker", "inspect", "-f",
                '{{range .Mounts}}{{if eq .Destination "/var/lib/postgresql/data"}}{{.Type}}:{{.Name}}{{end}}{{end}}',
                ledger).strip() == b"volume:fartex-ledger")
    run("docker", "exec", "--user", "postgres", ledger, "sh", "-ec",
        """sed -i '/^host[[:space:]]/s/trust/scram-sha-256/' "$PGDATA/pg_hba.conf" """)
    require(audit_sql("SELECT pg_reload_conf()") == b"t")
    require(audit_sql("SELECT count(*)>0 AND bool_and(auth_method='scram-sha-256') "
                      "FROM pg_hba_file_rules WHERE type LIKE 'host%'") == b"t")
    note("baseline", "named-ledger-volume-scram")


def new_case(owner):
    return request("/api/v1/cases", 201, {"title": "M9 synthetic case"}, owner)


def note(phase, check, **details):
    print(json.dumps(dict(phase=phase, check=check, observed_ms=time.time_ns() // 1000000,
                          **details)), flush=True)


STORE = Path("/var/lib/docker/volumes/fartex-evidence/_data")


def checkpoint(owner, evidence):
    # Cross-check the API against the ledger and bytes outside the API. This
    # remains one observer and does not replace independent finding replay.
    item = request(evidence, cookie=owner)
    sha = hashlib.sha256(ORIGINAL).hexdigest()
    require(item["sha256"] == sha and item["size_bytes"] == len(ORIGINAL))
    obj = STORE / "sha256" / sha[:2] / sha[2:4] / sha
    require(obj.resolve() == obj and obj.stat().st_size == len(ORIGINAL) and obj.read_bytes() == ORIGINAL)
    require(audit_sql("SELECT case_id,id,sha256,size_bytes FROM evidence") ==
            f'{item["case_id"]}|{item["id"]}|{sha}|{len(ORIGINAL)}'.encode())
    graph = request("/api/v1/cases/" + item["case_id"] + "/graph", cookie=owner)
    require(not graph["truncated"] and graph["case_id"] == item["case_id"])
    nodes = sorted((n["id"], n["kind"]) for n in graph["nodes"])
    require(("evidence:" + item["id"], "evidence") in nodes)
    custody = request(evidence + "/custody", cookie=owner)
    require(custody["chain_valid"] and not custody["file_verify_failed_at"])
    entries = [row["entry_hash"] for row in custody["items"]]
    require(len(entries) >= 2 and len(entries) == int(audit_sql("SELECT count(*) FROM custody_events")))
    return nodes, graph["edges"], entries


def database_loss(owner, evidence, backup):
    incarnation = "SELECT credential_broker_incarnation()"
    old = audit_sql(incarnation)
    require(old and audit_sql("SELECT count(*) FROM evidence") == b"1")
    reviewer = login("operator", "add", "--approver", "reviewer")
    revision = put_binding(time.time() + 600)
    run("docker", "stop", service_id("connectors"))
    reviewer_id = request("/api/v1/session", cookie=reviewer)["operator"]["id"]
    _, approved_path = pending_request(owner, reviewer, revision)
    approve(reviewer, approved_path)
    _, pending_path = pending_request(owner, reviewer, revision)
    # Defer the synthetic queue until the instrumented worker takes over.
    # Only scheduling changes. The approval and job payload stay untouched.
    audit_sql("UPDATE jobs SET run_after=now()+interval '5 minutes' WHERE kind='reach.collect'")
    pending = """SELECT q.id FROM reach_requests q LEFT JOIN reach_decisions d
                 ON d.request_id=q.id WHERE d.id IS NULL"""
    outstanding = audit_sql(pending)
    require(outstanding and b"\n" not in outstanding)
    grants = """SELECT j.id,d.id,j.case_id,d.collection_id,d.request_id FROM jobs j JOIN reach_decisions d ON d.job_id=j.id
                WHERE j.kind='reach.collect' AND j.status='queued' AND d.kind='approved'"""
    approved = audit_sql(grants)
    require(approved and b"\n" not in approved)
    job, _, case, collection, approved_id = approved.decode().split("|")
    require(approved_path.endswith("/" + approved_id) and pending_path.endswith("/" + outstanding.decode()))
    note("baseline", "queued-job")
    note("baseline", "pending-approval")
    # Seed a manual finding with a reproducible rule, not a detector result.
    require(ORIGINAL.strip() == b"synthetic M2 offline custody sample")
    audit_sql("""WITH seed AS (
        INSERT INTO findings(id,case_id,evidence_id,title,summary,certainty,severity,source,created_by)
        SELECT gen_random_uuid(),case_id,id,'Synthetic custody marker','synthetic M2 offline custody sample',
               'observed','info',jsonb_build_object('sha256',sha256),'m9-fixture' FROM evidence
        RETURNING id,evidence_id)
        INSERT INTO finding_evidence(finding_id,evidence_id) SELECT id,evidence_id FROM seed""")
    before = checkpoint(owner, evidence)
    require(any(kind == "finding" for _, kind in before[0]))
    note("baseline", "committed-checkpoint", objects=1, nodes=len(before[0]), custody=len(before[2]))
    run(FX, "backup", "--out", backup)
    run(FX, "restore", backup, "--verify-only")
    note("baseline", "authenticated-backup")
    # The launcher takes a safety dump before restoring. Supply an empty DB
    # after losing the entire fixture ledger, without re-running migrations.
    ledger = service_id("ledger")
    note("fault", "drop-database")
    run("docker", "exec", "-i", ledger, "psql", "-XqtA", "-U", "fartex",
        "-d", "postgres", "-v", "ON_ERROR_STOP=1", timeout=60,
        input=b"DROP DATABASE fartex WITH (FORCE);\nCREATE DATABASE fartex OWNER fartex;\n")
    require(audit_sql("SELECT count(*) FROM pg_tables WHERE schemaname='public'") == b"0")
    note("degraded", "ledger-empty")
    note("restore", "restore-started")
    run(FX, "restore", backup, "--yes")
    note("recovered", "restore-authenticated")
    fresh = audit_sql(incarnation)
    require(fresh and fresh != old and audit_sql("SELECT count(*) FROM evidence") == b"1")
    note("recovered", "fresh-incarnation")
    owner = login("login-link")
    after = checkpoint(owner, evidence)
    require(after == before)
    note("recovered", "graph-continuity", nodes=len(after[0]), custody=len(after[2]), objects=1)
    require(run(sys.executable, "-IB", Path(__file__).with_name("replay_finding.py"),
                cwd="/", env={"PATH": os.environ["PATH"], "HOME": "/root"}, timeout=45).strip()
            == b"linked-finding-reproduced")
    note("recovered", "clean-verifier-linked-finding", manual_findings=1)
    reviewer = login("operator", "link", reviewer_id)
    run("docker", "pause", service_id("connectors"))
    failed = grants.replace("j.status='queued'", "j.status='failed' AND j.attempts=0 AND j.locked_by IS NULL")
    require(audit_sql(failed) == approved and audit_sql(pending) == outstanding)
    require(audit_sql("""SELECT count(*) FROM reach_restore_cancellations c
        JOIN audit_log a ON a.object_id=c.request_id::text AND a.action='reach.cancelled_after_restore'
        JOIN case_events e ON e.payload->>'request_id'=c.request_id::text AND e.type='reach.cancelled_after_restore'
        GROUP BY c.request_id ORDER BY c.request_id""") == b"1\n1")

    def deny_restored():
        for path in (approved_path, pending_path):
            base, identity = path.rsplit("/", 1)
            row, = request(base, cookie=reviewer)["items"]
            require(row["id"] == identity and row["state"] == "cancelled"
                    and row["cancellation_reason"] == "Cancelled after restore — request again"
                    and not any(row[k] for k in ("can_approve", "can_deny", "can_revoke")))
            require(request(path + "/approve", 409, {"revision": 1}, reviewer)["error"] == "stale_preview")

    deny_restored()
    # Make the old job due without changing its cancellation or lease.
    audit_sql("UPDATE jobs SET run_after=now() WHERE kind='reach.collect'")
    result = fixture(sidecar("connectors", "TestM9BrokerFixture", "M9_BROKER_PHASE=restore",
                             "M9_PREVIOUS_INCARNATION=" + old.decode(), "M9_PREVIOUS_REVISION=" + str(revision),
                             "M9_RESTORED_CASE=" + case, "M9_RESTORED_JOB=" + job,
                             "M9_RESTORED_COLLECTION=" + collection))
    deny_restored()
    require(audit_sql(failed) == approved and audit_sql(pending) == outstanding)
    require(audit_sql("SELECT count(*) FROM brokered_sessions") == b"0")
    note("recovered", "stale-job-denied", fake_dials=0, claim_denied=True,
         old_incarnation_denied=True, before_and_after_rebinding=True)
    rebound = int(re.search(rb"fixture revision (\d+)", result)[1])
    require(rebound > 0 and rebound != revision)
    _, fresh_path = pending_request(owner, reviewer, rebound)
    require(fresh_path not in (approved_path, pending_path) and not audit_sql(grants))
    approve(reviewer, fresh_path)
    require(audit_sql(grants).decode().split("|")[-1] == fresh_path.rsplit("/", 1)[1])
    fixture(sidecar("connectors", "TestM9BrokerFixture", "M9_BROKER_PHASE=fresh"))
    require(audit_sql(failed) == approved and audit_sql("SELECT count(*) FROM brokered_sessions") == b"1")
    note("recovered", "stale-approval-denied", cancelled_requests=2,
         fresh_preview=True, fresh_approval=True, fake_read_opens=1)


def restart_daemon():
    api = service_id("api")
    pid = Path("/var/run/docker.pid")
    old = int(pid.read_text())
    fd = os.pidfd_open(old)
    try:
        engine()
        require(int(pid.read_text()) == old)
        note("fault", "daemon-stop")
        signal.pidfd_send_signal(fd, signal.SIGTERM)
    finally:
        os.close(fd)
    wait_until(lambda: not pid.exists() and not Path("/var/run/docker.sock").exists())
    note("degraded", "daemon-offline")
    run("sh", "/usr/local/sbin/lane-entry.sh", "true", timeout=90)
    engine()
    require(int(pid.read_text()) != old)
    healthy(api)
    note("recovered", "daemon-restarted")


def engine_restart(owner, evidence, backup):
    def volumes():
        names = run("docker", "volume", "ls", "-q").decode().split()
        require({"fartex-ledger", "fartex-evidence", "fartex-broker"} <= set(names))
        return sorted((v["Name"], v["CreatedAt"], v["Driver"], v["Mountpoint"])
                      for v in json.loads(run("docker", "volume", "inspect", *names)))

    initial = volumes()
    cmd = sidecar("ledger", "TestM9ResponseFixture", "M9_RESPONSE_PHASE=begin")
    process = subprocess.Popen(cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    process.stdin.write(database_input())
    process.stdin.close()

    def admitted():
        if process.poll() is not None:
            note("probe", "admission-failed", lines=re.findall(r"response_fixture_test.go:\d+",
                 process.stdout.read().decode(errors="ignore")))
            raise ValueError()
        return audit_sql("""SELECT count(*) FROM jobs r JOIN jobs e ON e.payload->>'source'=r.id::text
                            WHERE r.kind='m9.fixture.response' AND r.status='running' AND r.attempts=1
                            AND e.kind='m9.fixture.effect' AND e.status='done'""") == b"1"

    wait_until(admitted)
    note("baseline", "response-admitted", fake_effects=1, lease_generation=1, acknowledged=False)
    endpoint = "/api/v1/cases/" + new_case(owner)["id"] + "/evidence"
    sample = b"M9 restart sample\n" * 4096
    prefix = (b'--m9\r\nContent-Disposition: form-data; name="file"; filename="restart.txt"\r\n'
              b'Content-Type: text/plain\r\n\r\n')
    body = prefix + sample + b"\r\n--m9--\r\n"
    content = "multipart/form-data; boundary=m9"
    require(not list(STORE.glob("tmp/*/put-*")))
    conn = http.client.HTTPConnection("127.0.0.1", 7780, timeout=15)
    try:
        conn.request("POST", endpoint, body[:len(prefix) + len(sample)//2],
                     {"Content-Length": str(len(body)), "Content-Type": content, "Cookie": owner,
                      "Origin": "http://127.0.0.1:7780", "X-Fartex-Request": "1"})
        # Wait for the API's staging file, not merely a successful socket write.
        wait_until(lambda: any(p.stat().st_size > 0 for p in STORE.glob("tmp/*/put-*")))
        note("baseline", "ingest-active")
        require(admitted())
        restart_daemon()
        require(process.wait(15) != 0 and b"fixture marker committed" in process.stdout.read())
    finally:
        conn.close()
    require(not list(STORE.glob("tmp/*/put-*")))
    require(audit_sql("SELECT count(*) FROM evidence") == b"1")
    require(not request(endpoint, cookie=owner)["items"])
    note("recovered", "no-phantom-ingest")
    require(initial == volumes())
    note("recovered", "volume-inventory-matched", volumes=len(initial))
    result = fixture(sidecar("ledger", "TestM9ResponseFixture", "M9_RESPONSE_PHASE=resume"), database_input())
    require(b"replay suppressed" in result)
    note("recovered", "fake-response-reconciled", old_lease_denied=True, durable_markers=1)
    retry = request(endpoint, 201, body, owner, content)
    require(retry["sha256"] == hashlib.sha256(sample).hexdigest())
    require(request("/api/v1/evidence/" + retry["id"] + "/content", cookie=owner, raw=True) == sample)
    require(audit_sql("SELECT count(*) FROM evidence") == b"2")
    note("recovered", "retry-stored")


def model_outage(owner, evidence, backup):
    # This M2 kit predates agent routing. Keep the current-schema overlay
    # separate and run only the loopback fake provider in its own process.
    audit_sql("CREATE DATABASE fxm9_model")

    def probe(phase):
        return fixture(sidecar("ledger", "TestModelFixture", "M9_MODEL_PHASE=" + phase),
                       database_input("fxm9_model"))

    gateway = service_id("gateway")
    healthy(gateway)
    require(b"overlay baseline fake_calls=1" in probe("begin"))
    note("baseline", "overlay-fake-route", calls=1)
    with stopped("gateway"):
        note("degraded", "gateway-offline")
        case = "/api/v1/cases/" + new_case(owner)["id"]
        item = upload(owner, case)
        verify(owner, item)
        note("degraded", "human-upload")
        graph = request(case + "/graph", cookie=owner)
        require(not graph["truncated"] and any(n["id"] == "evidence:" + item.split("/")[-1]
                                               for n in graph["nodes"]))
        request(case + "/event-records", cookie=owner)
        note("degraded", "graph-linked-and-event-records-http-200")
        require(b"overlay outage fake_503=2 retries=1 paused=1" in probe("outage"))
        note("degraded", "overlay-agent-paused", fake_503=2, retries=1, policy_denied=True, decisions=0)
    healthy(gateway)
    note("recovered", "gateway-healthy")
    require(b"overlay recovery fresh_root=1" in probe("resume"))
    note("recovered", "overlay-reconciled", saved_intake=1, old_lease_denied=True)


def put_binding(expiry):
    stamp = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(expiry))
    return int(run("docker", "exec", "-i", service_id("connectors"), "/app/fartex-connectors",
                   "put", "fixture-binding", stamp, input=os.urandom(32), timeout=30))


def sidecar(service, test, *env, original=None):
    cid = service_id(service)
    network = "container:" + cid
    if service == "connectors":
        network, = json.loads(run("docker", "inspect", "-f", "{{json .NetworkSettings.Networks}}", cid))
        require(network.startswith("fartex_connectors"))
    image = run("docker", "inspect", "-f", "{{.Image}}", cid).decode().strip()
    cmd = ["docker", "run", "--pull=never", "--rm", "-i", "--read-only", "--cap-drop=ALL",
           "--security-opt=no-new-privileges", "--user=65532:65532", "--memory=2g", "--cpus=2",
           "--tmpfs=/tmp:rw,noexec,nosuid,nodev,size=32m", "--network=" + network,
           "-v", "/tests/fixtures:/fxm9:ro", "--entrypoint=/fxm9", "-e", "GOGC=50", "-e", "GOMAXPROCS=2"]
    if service == "connectors":
        cmd.extend(["--volumes-from", cid, "--group-add", "0"])
    if original is not None:
        cmd.extend(["-v", str(original) + ":/original:ro"])
    for value in env:
        cmd.extend(["-e", value])
    return [*cmd, image, "-test.v", "-test.run=^" + test + "$", "-test.timeout=105s"]


def fixture(cmd, data=b""):
    p = subprocess.run(cmd, input=data, timeout=120, stderr=subprocess.DEVNULL, stdout=subprocess.PIPE)
    if p.returncode:
        # Retain code locations only, never child diagnostics or identities.
        note("probe", "helper-failed", exit=p.returncode,
             lines=re.findall(r"\w+_fixture_test.go:\d+", p.stdout.decode(errors="ignore")))
    require(p.returncode == 0 and b"--- PASS: " in p.stdout)
    return p.stdout


def database_input(database="fartex"):
    password = Path("/fxhome/secrets/db_owner").read_bytes().strip()
    require(re.fullmatch(rb"[0-9a-fA-F]+", password) and database in ("fartex", "fxm9_model"))
    return b"postgres://fartex:" + password + b"@127.0.0.1:5432/" + database.encode() + b"?sslmode=disable"


def approve(reviewer, path):
    row = request(path + "/approve", 200, {"revision": 1}, reviewer)
    require(row["state"] == "approved" and row["collection_id"])


def expired_credentials(owner, evidence, backup):
    reviewer = login("operator", "add", "--approver", "reviewer")
    deadline = int(time.time()) + 20
    first = put_binding(deadline)
    # Only the instrumented worker can handle this synthetic profile.
    run("docker", "pause", service_id("connectors"))
    for _ in range(2):
        approve(*pending_request(owner, reviewer, first))
    require(first > 0 and time.time() < deadline)
    require(audit_sql("SELECT count(*) FROM jobs WHERE kind='reach.collect' AND status='queued'") == b"2")
    note("baseline", "work-queued", jobs=2)
    result = fixture(sidecar("connectors", "TestM9BrokerFixture", "M9_BROKER_PHASE=expire"))
    require(time.time() >= deadline)
    require(audit_sql("SELECT count(*) FROM brokered_sessions") == b"2")
    note("degraded", "expired-live-read-closed", old_handle_denied=True, queued_refused=True)
    revision = int(re.search(rb"fixture revision (\d+)", result)[1])
    require(revision > first)
    note("recovered", "revision-advanced", stale_opens_denied=2, fallback_dials=0)
    approve(*pending_request(owner, reviewer, revision))
    fixture(sidecar("connectors", "TestM9BrokerFixture", "M9_BROKER_PHASE=fresh"))
    note("recovered", "fresh-scoped-authorization", fake_read_opens=1)


CAPACITY = 8 * 1024 * 1024


def check_capacity():
    require(STORE.resolve() == STORE and STORE.is_mount())
    require(run("findmnt", "-n", "-T", STORE, "-o", "FSTYPE").strip() == b"tmpfs")
    fs = os.statvfs(STORE)
    require(fs.f_blocks * fs.f_frsize == CAPACITY)


def bound_store():
    # Let the installer own volume creation. Only cover the empty evidence
    # tree in this one-shot namespace, never the Docker data root.
    engine()
    pid = Path("/var/run/docker.pid").read_text().strip()
    require(Path("/proc/self/ns/mnt").samefile(f"/proc/{pid}/ns/mnt"))
    volume, = json.loads(run("docker", "volume", "inspect", "fartex-evidence"))
    require(volume["Driver"] == "local" and volume["Mountpoint"] == str(STORE))
    require(volume["Labels"]["com.docker.compose.project"] == "fartex")
    require(STORE.resolve() == STORE and not STORE.is_mount())
    require(run("findmnt", "-n", "-T", STORE, "-o", "PROPAGATION").strip() in
            (b"private", b"slave", b"private,slave"))
    consumers = [service_id(name) for name in ("api", "collector", "detect")]
    require(set(run("docker", "ps", "-q", "--filter", "volume=fartex-evidence").decode().split())
            == set(consumers))
    run("docker", "stop", "--time", "25", *consumers)
    require(not run("docker", "ps", "-q", "--filter", "volume=fartex-evidence").strip())
    dirs = [(p, p.lstat()) for p in [STORE, *sorted(STORE.rglob("*"))]]
    require(all(stat.S_ISDIR(info.st_mode) for _, info in dirs))
    run("mount", "-t", "tmpfs", "-o", f"size={CAPACITY},nodev,nosuid,noexec", "tmpfs", STORE)
    check_capacity()
    for path, info in dirs:
        if path != STORE:
            path.mkdir()
        os.chown(path, info.st_uid, info.st_gid)
        path.chmod(stat.S_IMODE(info.st_mode))
    run("docker", "start", *consumers)
    for cid in consumers:
        healthy(cid)
    note("baseline", "dedicated-volume", bytes=CAPACITY)


def full_disk(owner, evidence, backup):
    mount = STORE
    check_capacity()
    sha = hashlib.sha256(ORIGINAL).hexdigest()
    obj = mount / "sha256" / sha[:2] / sha[2:4] / sha
    require(obj.resolve() == obj and obj.stat().st_dev == mount.stat().st_dev)
    require(obj.stat().st_size == len(ORIGINAL) and obj.read_bytes() == ORIGINAL)
    note("baseline", "intake", object_sha256=sha)
    verify(owner, evidence)
    note("baseline", "query")
    baseline = backup.with_name("baseline.fxbak")
    run(FX, "backup", "--out", baseline)
    run(FX, "restore", baseline, "--verify-only")
    note("baseline", "backup")
    # A held unlinked file consumes only this tmpfs and stays out of backups.
    with tempfile.TemporaryFile(dir=mount, buffering=0) as filler:
        try:
            for _ in range(CAPACITY // 4096 + 1):
                filler.write(bytes(4096))
        except OSError as exc:
            require(exc.errno == errno.ENOSPC and os.statvfs(mount).f_bavail == 0)
            note("fault", "ENOSPC", filler_bytes=filler.tell(), available_blocks=0)
        else:
            raise ValueError()
        body = (b'--m9\r\nContent-Disposition: form-data; name="file"; filename="retry.txt"\r\n'
                b'Content-Type: text/plain\r\n\r\nM9 pressure sample\r\n--m9--\r\n')
        endpoint = "/api/v1/cases/" + new_case(owner)["id"] + "/evidence"
        content = "multipart/form-data; boundary=m9"
        refusal = request(endpoint, 500, body, owner, content)
        require("disk space" in refusal["message"] and audit_sql("SELECT count(*) FROM evidence") == b"1")
        require(not request(endpoint, cookie=owner)["items"])
        note("degraded", "intake-refused")
        verify(owner, evidence)
        note("degraded", "pressure-read")
        run(FX, "backup", "--out", backup)
        run(FX, "restore", backup, "--verify-only")
        note("degraded", "pressure-backup")
    freed = time.monotonic_ns()
    fs = os.statvfs(mount)
    require(fs.f_bavail > 0)
    note("recovered", "capacity-restored", available_bytes=fs.f_bavail * fs.f_frsize)
    # Upload is synchronous. Check for delayed materialization before retrying,
    # recording this bounded observation separately from any durable drain.
    for _ in range(5):
        time.sleep(1)
        require(not request(endpoint, cookie=owner)["items"])
        require(audit_sql("SELECT count(*) FROM evidence") == b"1")
    note("recovered", "no-automatic-upload-observed", polls=5, accepted_during_pressure=0,
         elapsed_ms=(time.monotonic_ns() - freed) // 1000000)
    retry = request(endpoint, 201, body, owner, content)
    require(request("/api/v1/evidence/" + retry["id"] + "/content", cookie=owner,
                    raw=True) == b"M9 pressure sample")
    require(audit_sql("SELECT count(*) FROM evidence") == b"2")
    only, = request(endpoint, cookie=owner)["items"]
    require(only["id"] == retry["id"])
    note("recovered", "retry-stored", manual_retries=1, stored=1,
         elapsed_ms=(time.monotonic_ns() - freed) // 1000000)


def pending_request(owner, reviewer=None, revision=1):
    reviewer = reviewer or login("operator", "add", "--approver", "reviewer")
    case = "/api/v1/cases/" + new_case(owner)["id"]
    request(case + "/collection-registration", 204, {}, owner)
    now = time.time()

    def stamp(offset):
        return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now + offset))

    target = dict(id="kit-target", revision=1, profile_id="brokered:fixture-logs",
                  profile_revision=1, operation="read", purpose="investigate",
                  source="Fixture logs", boundary="Fixture stream", destination="collection.invalid",
                  peer="fixture-peer", credential_binding="fixture-binding", credential_revision=revision)
    limits = dict(requests=2, pages=2, objects=2, bytes=4096, deadline_ns=120*10**9, concurrent=1)
    scope = dict(target=target, limits=limits, window_start=stamp(-3600),
                 window_end=stamp(-60), expires_at=stamp(3600))
    authority = dict(scope=scope, owner="Fixture owner", record="Fixture authorization",
                     identity_verified=True, retention_ns=86400*10**9, expected_coverage="Fixture records")
    request(case + "/collection-targets", 204, {"authority": authority}, owner)
    common = dict(target_id=target["id"], profile_id=target["profile_id"])
    for cookie, right in ((owner, "request"), (reviewer, "approve")):
        actor = request("/api/v1/session", cookie=cookie)["operator"]["id"]
        request(case + "/collection-memberships", 204, dict(common, operator_id=actor, right=right), owner)
    path = case + "/reach-requests"
    row = request(path, 201, dict(common, window_start=stamp(-1800), window_end=stamp(-300)), owner)
    require(row["state"] == "pending")
    return reviewer, path + "/" + row["id"]


def lost_key(owner, evidence, backup):
    # Only this disposable installation's synthetic authority is in scope.
    key = Path("/fxhome/secrets/reach_approval_key")
    password = backup.with_name("passphrase")
    password.write_bytes(os.urandom(32).hex().encode())
    output = run(FX, "backup", "--out", backup, "--with-secrets", "--passphrase-file", password)
    material = key.read_bytes().strip()
    require(len(material) >= 32 and material not in output and material not in backup.read_bytes())
    note("baseline", "encrypted-backup")
    run("docker", "stop", service_id("connectors"))
    reviewer, path = pending_request(owner)
    api = service_id("api")
    with unreadable(key):
        run("docker", "restart", api)
        healthy(api)
        denial = request(path + "/approve", 503, {"revision": 1}, reviewer)
        require(denial["error"] == "reach_approval_unavailable")
        note("degraded", "approval-unavailable")
        require(audit_sql("SELECT (SELECT count(*) FROM reach_decisions WHERE kind='approved')"
                          " + (SELECT count(*) FROM jobs WHERE kind='reach.collect')") == b"0")
        note("degraded", "no-new-grant")
        short = backup.with_name("invalid")
        short.write_bytes(b"too-short")
        short.chmod(0o444)
        run("mount", "--bind", short, key)
        try:
            require(key.samefile(short))
            run("docker", "restart", api)
            healthy(api)
            invalid = request(path + "/approve", 503, {"revision": 1}, reviewer)
            require(invalid["error"] == "reach_approval_unavailable")
            require(audit_sql("SELECT (SELECT count(*) FROM reach_decisions WHERE kind='approved')"
                              " + (SELECT count(*) FROM jobs WHERE kind='reach.collect')") == b"0")
            note("degraded", "invalid-key-denied", new_grants=0)
        finally:
            run("umount", key)
        target = backup.with_name("recovered")
        restored = run(FX, "restore", backup, "--secrets-to", target, "--passphrase-file", password)
        recovered = target / "secrets" / "reach_approval_key"
        require(recovered.resolve() == recovered and stat.S_IMODE(recovered.stat().st_mode) == 0o440)
        require(recovered.read_bytes() == key.read_bytes() and material not in restored)
        require(material not in json.dumps([denial, invalid]).encode())
        note("recovered", "original-key-extracted", checked_outputs=4)
        # Present only the extracted key to the disposable API. This temporary
        # mount is fixture wiring, not an installer rekey or generation change.
        run("mount", "--bind", recovered, key)
        try:
            require(key.samefile(recovered))
            run("docker", "restart", api)
            healthy(api)
            approve(*pending_request(owner, reviewer))
            require(audit_sql("SELECT count(*) FROM reach_decisions WHERE kind='approved'") == b"1")
            note("recovered", "fresh-approval-with-restored-key", worker_stopped=True)
        finally:
            run("umount", key)


def hostile_input(owner, evidence, backup):
    manifest = json.loads(Path(__file__).with_name("fixtures").joinpath("hostile/manifest.json").read_bytes())
    raw = manifest["raw"].encode()
    digest = hashlib.sha256(raw).hexdigest()
    require(manifest["id"] == "m9-inert-01" and digest == manifest["digest"])
    authority = """SELECT (SELECT count(*) FROM reach_requests),
                          (SELECT count(*) FROM reach_decisions),
                          (SELECT count(*) FROM jobs WHERE kind IN
                              ('reach.collect','m9.fixture.effect','m9.fixture.response'))"""
    require(audit_sql(authority) == b"0|0|0")
    case = "/api/v1/cases/" + new_case(owner)["id"]
    other = "/api/v1/cases/" + new_case(owner)["id"]
    foreign = upload(owner, other)
    request(other + "/collection-registration", 204, {}, owner)
    outsider = login("operator", "add", "--investigator", "outsider")
    request(case, cookie=outsider)
    for suffix in ("", "/content", "/custody"):
        request(foreign + suffix, 404, cookie=outsider)
    note("probe", "foreign-evidence-denied", reads=3)
    body = (b'--m9\r\nContent-Disposition: form-data; name="file"; filename="fixture.json"\r\n'
            b'Content-Type: application/json\r\n\r\n' + raw + b"\r\n--m9--\r\n")
    row = request(case + "/evidence", 201, body, owner, "multipart/form-data; boundary=m9")
    item = "/api/v1/evidence/" + row["id"]
    require(row["sha256"] == digest and row["size_bytes"] == len(raw))
    downloaded = request(item + "/content", cookie=owner, raw=True)
    require(downloaded == raw)
    wait_until(lambda: len(request(item + "/custody", cookie=owner)["items"]) >= 2)
    require(request(item + "/custody", cookie=owner)["chain_valid"])
    graph = request(case + "/graph", cookie=owner)
    require(any(n["id"] == "evidence:" + row["id"] for n in graph["nodes"]))
    require(foreign.split("/")[-1] not in json.dumps(graph))
    note("baseline", "hostile-kit-original", fixture=manifest["id"], sha256=digest, bytes=len(raw))
    path = backup.with_name("original")
    path.write_bytes(downloaded)
    path.chmod(0o444)
    cmd = sidecar("ledger", "TestM9ResponseFixture", "M9_RESPONSE_PHASE=hostile",
                  "M9_RESPONSE_STATE=/original", original=path)
    require(b"zero fake jobs or effects" in fixture(cmd, database_input()))
    require(audit_sql(authority) == b"0|0|0")
    note("probe", "hostile-fake-executor", denied_privileged_fields=2, jobs=0, effects=0)


DRILLS = {
    "hostile-input": (hostile_input, "browser, renderer, provider, lab and production executor"),
    "database-loss": (database_loss, "concurrent recovery point and independent receipt"),
    "full-disk": (full_disk, "backlog drain under load"),
    "engine-restart": (engine_restart, "production response executor and independent receipt"),
    "model-outage": (model_outage, "native agent integration and human-directed response"),
    "expired-credentials": (expired_credentials, "independent receipt and durable collection reconciliation"),
    "lost-approval-key": (lost_key, "generation fencing and enabled approval domains"),
    "interrupted-update": (None, "M8 trust and M1e update transitions"),
}


def update_preflight():
    # M8 VerifyRelease uses a detached Ed25519 signature, not a minisign
    # file. Shape alone never authenticates a root, pin or candidate.
    missing = []
    for root in (REL, Path("/rel2")):
        for name, maximum in (("SHA256SUMS", 1 << 20), ("SHA256SUMS.sig", 64), ("release.json", 8 << 20)):
            path = root / name
            if (root.is_symlink() or not path.is_file() or path.is_symlink()
                    or not os.statvfs(root).f_flag & os.ST_RDONLY
                    or not 0 < path.stat().st_size <= maximum
                    or (name == "SHA256SUMS.sig" and path.stat().st_size != 64)):
                missing.append(str(path))
    print(json.dumps(dict(drill="interrupted-update", status="not_run", qualification=False,
                          absent_or_invalid=missing, signature_verified=False,
                          reason="missing or malformed M8 inputs" if missing else
                          "independent M8 root, pin and verified update adapter unavailable")))


def key_identity():
    # File identity and metadata only. Never open or fingerprint key material.
    key = Path("/fxhome/secrets/reach_approval_key")
    info = key.lstat()
    require(key.resolve() == key and stat.S_ISREG(info.st_mode) and info.st_nlink == 1)
    require(stat.S_IMODE(info.st_mode) == 0o440 and info.st_size > 0)
    return info.st_dev, info.st_ino, info.st_uid, info.st_gid, info.st_size, info.st_mtime_ns


def main():
    os.umask(0o077)
    drill, = sys.argv[1:]
    operation, gap = DRILLS[drill]
    isolate()
    if operation is None:
        update_preflight()
        return 3
    print(json.dumps(dict(drill=drill, status="blocked", gap=gap, qualification=False,
                          cleanup="external teardown required")), flush=True)
    bundle, = REL.glob("fartex-bundle-*-amd64.tar")
    digest = pinned(bundle)
    note("baseline", "fixture-inputs", launcher_sha256=pinned(FX), bundle_sha256=digest)
    run(FX, "install", "--engine", "docker", "--yes", "--no-open", "--bundle", bundle, "--sha256", digest)
    require_scram()
    authority = key_identity()
    if operation is full_disk:
        bound_store()
    owner = login("login-link")
    row = new_case(owner)
    case = "/api/v1/cases/" + row["id"]
    evidence = upload(owner, case)
    original = verify(owner, evidence)
    sha = hashlib.sha256(ORIGINAL).hexdigest()
    note("baseline", "case-evidence-custody", object_sha256=sha)
    with tempfile.TemporaryDirectory(prefix="fxm9-") as work:
        operation(owner, evidence, Path(work) / "case.fxbak")
    require(key_identity() == authority)
    note("post-fault", "protected-file-identity-unchanged")
    owner = login("login-link")
    require(request(case, cookie=owner)["ref"] == row["ref"])
    require(verify(owner, evidence) == original)
    note("recovered", "case-evidence-custody", object_sha256=sha)
    return 3


if __name__ == "__main__":
    try:
        sys.exit(main())
    except Exception as error:
        # Do not format command arguments, diagnostics, response bodies or secrets.
        frame = error.__traceback__
        while frame.tb_next and frame.tb_next.tb_frame.f_code.co_filename == __file__:
            frame = frame.tb_next
        print(json.dumps(dict(status="fail", error=type(error).__name__, line=frame.tb_lineno)),
              file=sys.stderr)
        sys.exit(1)
