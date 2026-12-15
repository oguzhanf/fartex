"""Single-use, offline M1e lane. Emit observations only, never recovery receipts."""
import errno
import hashlib
import http.client
import json
import os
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
    before = checkpoint(owner, evidence)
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
    after = checkpoint(login("login-link"), evidence)
    require(after == before)
    note("recovered", "graph-continuity", nodes=len(after[0]), custody=len(after[2]), objects=1)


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
        restart_daemon()
    finally:
        conn.close()
    require(not list(STORE.glob("tmp/*/put-*")))
    require(audit_sql("SELECT count(*) FROM evidence") == b"1")
    require(not request(endpoint, cookie=owner)["items"])
    note("recovered", "no-phantom-ingest")
    retry = request(endpoint, 201, body, owner, content)
    require(retry["sha256"] == hashlib.sha256(sample).hexdigest())
    require(request("/api/v1/evidence/" + retry["id"] + "/content", cookie=owner, raw=True) == sample)
    require(audit_sql("SELECT count(*) FROM evidence") == b"2")
    note("recovered", "retry-stored")


def model_outage(owner, evidence, backup):
    gateway = service_id("gateway")
    healthy(gateway)
    with stopped("gateway"):
        note("degraded", "gateway-offline")
        case = "/api/v1/cases/" + new_case(owner)["id"]
        verify(owner, upload(owner, case))
        note("degraded", "human-upload")
        request(case + "/graph", cookie=owner)
        request(case + "/event-records", cookie=owner)
        note("degraded", "graph-and-search-http-200")
    healthy(gateway)
    note("recovered", "gateway-healthy")


def expired_credentials(owner, evidence, backup):
    def put(expiry):
        stamp = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(expiry))
        return int(run("docker", "exec", "-i", service_id("connectors"), "/app/fartex-connectors",
                       "put", "fixture-m9-expiry", stamp, input=os.urandom(32), timeout=30))

    deadline = int(time.time()) + 8
    first = put(deadline)
    require(first > 0 and time.time() < deadline)
    wait_until(lambda: time.time() > deadline)
    note("degraded", "expiry-elapsed")
    require(put(time.time() + 300) > first)
    note("recovered", "revision-advanced")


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
    retry = request(endpoint, 201, body, owner, content)
    require(request("/api/v1/evidence/" + retry["id"] + "/content", cookie=owner,
                    raw=True) == b"M9 pressure sample")
    require(audit_sql("SELECT count(*) FROM evidence") == b"2")
    only, = request(endpoint, cookie=owner)["items"]
    require(only["id"] == retry["id"])
    note("recovered", "retry-stored", manual_retries=1, stored=1,
         elapsed_ms=(time.monotonic_ns() - freed) // 1000000)


def pending_request(owner):
    # M2's synthetic registration, stopping before any decision or dispatch.
    reviewer = login("operator", "add", "--approver", "reviewer")
    case = "/api/v1/cases/" + new_case(owner)["id"]
    request(case + "/collection-registration", 204, {}, owner)
    now = time.time()

    def stamp(offset):
        return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now + offset))

    target = dict(id="kit-target", revision=1, profile_id="brokered:fixture-logs",
                  profile_revision=1, operation="read", purpose="investigate",
                  source="Fixture logs", boundary="Fixture stream", destination="collection.invalid",
                  peer="fixture-peer", credential_binding="fixture-binding", credential_revision=1)
    limits = dict(requests=2, pages=2, objects=2, bytes=4096, deadline_ns=10**9, concurrent=1)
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
    # Stop the worker for the remainder of this disposable lane. No key is
    # copied or reissued. Only restore filesystem permissions on teardown.
    run("docker", "stop", service_id("connectors"))
    reviewer, path = pending_request(owner)
    api = service_id("api")
    with unreadable(Path("/fxhome/secrets/reach_approval_key")):
        run("docker", "restart", api)
        healthy(api)
        denial = request(path + "/approve", 503, {"revision": 1}, reviewer)
        require(denial["error"] == "reach_approval_unavailable")
        note("degraded", "approval-unavailable")
        require(audit_sql("SELECT (SELECT count(*) FROM reach_decisions WHERE kind='approved')"
                          " + (SELECT count(*) FROM jobs WHERE kind='reach.collect')") == b"0")
        note("degraded", "no-new-grant")


DRILLS = {
    "database-loss": (database_loss, "independent reproduction and stale dispatch fencing"),
    "full-disk": (full_disk, "backlog drain under load"),
    "engine-restart": (engine_restart, "admitted effect reconciliation and lease fencing"),
    "model-outage": (model_outage, "provider route, retries and agent reconciliation"),
    "expired-credentials": (expired_credentials, "old handle refusal and queued or in-flight work"),
    "lost-approval-key": (lost_key, "approved recovery and generation fencing"),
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
    if operation is lost_key:
        return 3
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
