"""Installed synthetic OpenSSH to custody to event search in the private Debian lane."""
from contextlib import ExitStack
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import time
import uuid

from driver import HERE, audit_sql, login, request, require, run, service_id, stopped


SOURCE = "fxm2-linux-fixture-v1"
IMAGE = "fxm2b-ssh:dev"
WINDOW = dict(window_start="2026-01-01T00:00:00Z", window_end="2026-01-01T01:00:00Z")
RECORDS = {
    "journal": (b"__REALTIME_TIMESTAMP=1767225600000000\n_SYSTEMD_UNIT=sshd.service\nMESSAGE=fixture journal auth\n\n",
                b"__REALTIME_TIMESTAMP=1767227400000000\n_SYSTEMD_UNIT=systemd-logind.service\nMESSAGE=fixture journal login\n\n"),
    "audit": (b"type=USER_AUTH msg=audit(1767225600.000:2): res=success\n",
              b"type=USER_LOGIN msg=audit(1767227400.125:4): res=success\n"),
}
DIGESTS = {key: hashlib.sha256(b"".join(rows)).hexdigest() for key, rows in RECORDS.items()}


def configure(config, data):
    with stopped("connectors"):
        config.write_bytes(data)


def collect(owner, name, peer, expiry, revision):
    case = request("/api/v1/cases", 201, {"title": "Synthetic OpenSSH collection"}, owner)["id"]
    base = "/api/v1/cases/" + case
    reviewer = login("operator", "add", "--approver", name)
    actor = request("/api/v1/session", cookie=owner)["operator"]["id"]
    other = request("/api/v1/session", cookie=reviewer)["operator"]["id"]
    require(actor != other)
    request(base + "/collection-registration", 204, {}, owner)
    target = dict(id=name, revision=1, profile_id="brokered:linux-ssh", profile_revision=1,
                  operation="ssh-fixed-reads", purpose="investigate", source=SOURCE,
                  boundary="Synthetic dispatcher", destination=name + ":22", peer=peer,
                  credential_binding=name, credential_revision=revision)
    limits = dict(requests=4, pages=3, objects=3, bytes=65536, deadline_ns=30*10**9, concurrent=1)
    scope = dict(target=target, limits=limits, expires_at=expiry, **WINDOW)
    authority = dict(scope=scope, owner="Fixture owner", record="Disposable OpenSSH fixture",
                     identity_verified=True, retention_ns=3650*86400*10**9, expected_coverage="Fixed fixture hour")
    request(base + "/collection-targets", 204, {"authority": authority}, owner)
    common = dict(target_id=name, profile_id=target["profile_id"])
    for operator, right in ((actor, "request"), (other, "approve")):
        request(base + "/collection-memberships", 204, dict(common, operator_id=operator, right=right), owner)
    policy = dict(sources=["ssh"], readers=[actor])
    require(request(base + "/analysis-policy", 200, policy, owner, method="PUT") == policy)
    requests = base + "/reach-requests"
    row = request(requests, 201, dict(common, **WINDOW), owner)
    approved = request(requests + "/" + row["id"] + "/approve", 200, {"revision": 1}, reviewer)
    require(approved["state"] == "approved")
    deadline = time.monotonic() + 120
    while True:
        current, = [r for r in request(requests, cookie=owner)["items"] if r["id"] == row["id"]]
        if current["job_status"] == "done":
            break
        require(current["job_status"] in ("queued", "running") and time.monotonic() < deadline)
        time.sleep(1)
    verify(owner, case, approved["collection_id"], current["evidence"])


def verify(owner, case, collection, receipts):
    # Read the independent custody ledger. Only the HTTP API supplies event rows.
    objects = json.loads(audit_sql(f"""
        SELECT jsonb_agg(jsonb_build_array(o.object_key,o.id,a.sha256,a.size_bytes,a.restricted))
        FROM brokered_objects o JOIN brokered_artifacts a ON a.id=o.artifact_id
        WHERE o.collection_id='{uuid.UUID(collection)}' AND a.case_id='{uuid.UUID(case)}'
    """))
    require(len(objects) == 3 and {row[0] for row in objects} == {"journal", "audit", "state"})
    require(len(receipts) == 2)
    expected = {}
    for key, evidence, digest, size, sealed in objects:
        if key == "state":
            require(sealed)
            continue
        first, second = RECORDS[key]
        require(not sealed and digest == DIGESTS[key] and size == len(first + second))
        require({"id": evidence, "size_bytes": size} in receipts)
        fmt = {"journal": "journal.export", "audit": "audit.log"}[key]
        for offset in (0, len(first)):
            locator = "offset:" + str(offset)
            expected[evidence, locator] = dict(case_id=case, evidence_id=evidence, sha256=digest,
                                                size=size, format=fmt, locator=locator)
    path = "/api/v1/cases/" + case + "/event-records"
    deadline = time.monotonic() + 300
    while True:
        page = request(path + "?include_unknown=true", cookie=owner)
        if len(page["items"]) >= 4:
            break
        require(time.monotonic() < deadline)
        time.sleep(1)
    require(page["total_matches"] == len(page["items"]) == 4 and not page["truncated"])
    for event in page["items"]:
        ref = event["ref"]
        require(ref == expected.pop((ref["evidence_id"], ref["locator"])))
        require(request(path + "/" + event["id"], cookie=owner)["ref"] == ref)
    require(not expected)


def main():
    print("Synthetic OpenSSH. M2 milestone exit=false M3 milestone exit=false", flush=True)
    require(os.getenv("FXM3_PRIVATE_ENGINE") == "fxbr" and os.getenv("FARTEX_HOME") == "/fxhome")
    run("sh", HERE.parent / "m3/stack.sh")
    owner = login("login-link")
    connector = service_id("connectors")
    name = "fxbr-ssh-" + uuid.uuid4().hex[:10]
    config = Path("/fxhome/connectors.json")
    require(config.resolve() == config and config.is_file())
    original = config.read_bytes()
    settings = json.loads(original)
    require(not settings.get("ssh_users") and not settings.get("ssh_ordinary_sha256"))
    settings.update(ssh_users={name: "collector"}, ssh_ordinary_sha256={SOURCE: DIGESTS})
    expiry = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() + 3600))
    with ExitStack() as cleanup:
        run("docker", "network", "create", "--internal", name)
        cleanup.callback(run, "docker", "network", "rm", name)
        run("docker", "run", "-d", "--pull=never", "--name", name, "--network", name,
            "--memory", "256m", "--cpus", "1", IMAGE, "sleep", "600")
        cleanup.callback(run, "docker", "rm", "-f", name)
        run("docker", "network", "connect", name, connector)
        cleanup.callback(run, "docker", "network", "disconnect", name, connector)
        cleanup.callback(configure, config, original)
        configure(config, json.dumps(settings).encode())
        target = ["docker", "exec", name]
        keys = "/run/fxm2s-ssh/"
        for key in ("host-key", "client-key"):
            run(*target, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", keys + key)
        run(*target, "sh", "-c", "cd /run/fxm2s-ssh && printf 'restrict ' > authorized_keys && "
            "cat client-key.pub >> authorized_keys && chmod 644 authorized_keys")
        peer = run(*target, "ssh-keygen", "-lf", keys + "host-key.pub").decode().split()[1]
        run(*target, "/usr/sbin/sshd", "-f", "/etc/ssh/fartex-test.conf")
        # Stream the disposable fixture key directly to the installed broker.
        cli = ["docker", "exec", "-i", connector, "/app/fartex-connectors"]
        with subprocess.Popen([*target, "cat", keys + "client-key"], stdout=subprocess.PIPE) as pipe:
            revision = int(run(*cli, "put", name, expiry, stdin=pipe.stdout))
            cleanup.callback(run, *cli, "delete", name)
            require(pipe.wait(timeout=10) == 0)
        collect(owner, name, peer, expiry, revision)
    print("OpenSSH synthetic custody=2 sealed=1 events=4 locators=verified hashes=verified")


if __name__ == "__main__":
    try:
        main()
    except Exception as exc:
        frame = exc.__traceback__
        lines = []
        while frame:
            lines.append(frame.tb_lineno)
            frame = frame.tb_next
        print("OpenSSH fixture failed", type(exc).__name__, lines, file=sys.stderr)
        sys.exit(1)
