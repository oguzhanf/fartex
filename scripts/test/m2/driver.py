"""Disposable-only controller. A missing fixture can never contribute a pass."""
from contextlib import contextmanager
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import shutil
import socket
import stat
import struct
import subprocess
import sys
import tarfile
import tempfile
import time

from qualify import CANARY, require_tests, scan, summary

HERE = Path(__file__).resolve().parent
REL = Path("/rel")
FX = REL / "fartex-linux-amd64"
COMPOSE = ["docker", "compose", "-f", HERE / "compose.yaml", "-p", "fxm2exit"]
FIXTURE_GROUPS = {
    "m2-install-and-upgrade": "isolation offline-cold warm protected-state wrong-checksum".split(),
    "m2-source-matrix": "isolation endpoint-fixtures import-fixtures linux-ssh kind staged-export-matrix".split(),
    "m2-secret-canaries-and-outages": ("isolation request-approval-revoke fake-model-and-outages model-outage-human-upload "
                                      "broker-fixtures credential-seed backup-database-canaries journal-canaries "
                                      "broker-outage api-logs connectors-logs gateway-logs").split(),
    "m2-custody-restore": ("isolation human-upload backup-restore original-custody custody-seed custody-withdraw "
                           "independent-signed-recovery").split(),
}
ADDITIONAL = {
    "m2-install-and-upgrade": ["M1-upgrade", "rollback"],
    "m2-source-matrix": ["windows", "AD", "macOS", "real-API", "source-access-review"],
    "m2-secret-canaries-and-outages": ["audit-outage", "fake-gateway-traffic", "gateway-traces"],
    "m2-custody-restore": ["hold-protected-read", "restored-finding", "restored-grants"],
}
CHECKS = ["m2-analyst-walkthrough", "m2-authorized-live-exit"]
CHECKS.extend(name for groups in (FIXTURE_GROUPS, ADDITIONAL) for group in groups.values() for name in group)


def aggregate(checks, members):
    states = {checks.get(k, "unverified") for k in members}
    if "failed" in states:
        return "failed"
    return "passed" if states == {"passed"} else "unverified"


def operations(lane):
    if lane == "disposable":
        return ("fixtures", "install")
    if lane == "m2-analyst-walkthrough":
        # Only the isolation check and the explicit skip receipt are available.
        return ()
    if lane not in FIXTURE_GROUPS:
        raise ValueError("unknown lane")
    return ("fixtures",) if lane == "m2-source-matrix" else ("install",)


def require(condition):
    if not condition:
        raise ValueError("qualification failed")


def check_preloaded_group(group, daemon, delegated):
    require(group in ("0::/", "0::/init") and delegated and daemon == "0::/init")


def check_preloaded_engine():
    pid = Path("/var/run/docker.pid").read_text().strip()
    require(re.fullmatch("[1-9][0-9]*", pid))
    proc = Path("/proc") / pid
    require((proc / "comm").read_text().strip() == "dockerd")
    check_preloaded_group(Path("/proc/self/cgroup").read_text().rstrip("\n"),
                          (proc / "cgroup").read_text().rstrip("\n"),
                          Path("/sys/fs/cgroup/init").is_dir())
    for namespace in ("cgroup", "pid", "net"):
        require((proc / "ns" / namespace).samefile(Path("/proc/self/ns") / namespace))
    # Verify the PID and root UID of the actual socket peer before any CLI call.
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as client:
        client.settimeout(5)
        client.connect("/var/run/docker.sock")
        creds = client.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, struct.calcsize("iII"))
        peer, uid, _ = struct.unpack("iII", creds)
        require(peer == int(pid) and uid == 0)


def failure_details(exc):
    # Read frame numbers only. Never format exception text, command arguments or source lines.
    frame = exc.__traceback__
    line = frame.tb_lineno
    while frame:
        code = frame.tb_frame.f_code
        if code.co_filename == __file__ and code.co_name not in ("run", "require"):
            line = frame.tb_lineno
        frame = frame.tb_next
    details = dict(error=type(exc).__name__, line=line)
    if isinstance(exc, subprocess.CalledProcessError):
        details["exit"] = exc.returncode
        if exc.stdout:
            details["completed_steps"] = len(re.findall(rb"^PASS ", exc.stdout, re.M))
    return details


def run(*args, timeout=600, **kwargs):
    return subprocess.run(args, check=True, timeout=timeout, stderr=subprocess.DEVNULL,
                          stdout=subprocess.PIPE, **kwargs).stdout


def pinned(file, root=None):
    root = REL if root is None else root
    manifest = root / "SHA256SUMS"
    require(os.statvfs(root).f_flag & os.ST_RDONLY and not manifest.is_symlink())
    require(file.is_file() and not file.is_symlink() and file.parent == root)
    hashes = [m[1] for line in manifest.read_text().splitlines()
              if (m := re.fullmatch(r"([a-f0-9]{64}) [ *](.+)", line)) and m[2] == file.name]
    with file.open("rb") as stream:
        digest = hashlib.file_digest(stream, "sha256").hexdigest()
    require(hashes == [digest])
    return digest


def request(path, code=200, data=None, cookie="", content="application/json", raw=False, *, method=None):
    headers = {"Origin": "http://127.0.0.1:7780", "X-Fartex-Request": "1",
               "Content-Type": content}
    if cookie:
        headers["Cookie"] = cookie
    if isinstance(data, dict):
        data = json.dumps(data)
    conn = http.client.HTTPConnection("127.0.0.1", 7780, timeout=20)
    try:
        conn.request(method or ("GET" if data is None else "POST"), path, data, headers)
        response = conn.getresponse()
        require(response.status == code)
        body = response.read(2**20 + 1)
        require(len(body) <= 2**20)
        if path == "/api/v1/session/login":
            value = response.getheader("Set-Cookie").split(";")[0]
            require(re.fullmatch(r"fartex_session=[A-Za-z0-9_-]+", value))
            return value
        return body if raw else (json.loads(body) if body else None)
    finally:
        conn.close()


def login(*args, launcher=None):
    link = run(launcher or FX, *args).decode()
    token, = re.findall(r"^Sign in: .*/login#token=([A-Za-z0-9_-]{43})$", link, re.M)
    return request("/api/v1/session/login", 204, {"token": token})


def service_id(service):
    cid, = run("docker", "ps", "-q", "--filter", "label=com.docker.compose.project=fartex",
               "--filter", "label=com.docker.compose.service=" + service).decode().split()
    require(re.fullmatch("[a-f0-9]{12}", cid))
    return cid


def put_canary():
    expiry = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() + 3600))
    result = subprocess.run(["docker", "exec", "-i", service_id("connectors"), "/app/fartex-connectors",
                             "put", "fixture-m2-canary", expiry], input=CANARY, timeout=30,
                            stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    require(result.returncode == 0 and re.fullmatch(rb"[1-9][0-9]{0,15}\n", result.stdout))


def scan_backup(path):
    # Original stores are uncompressed nested tars. The ledger is a compressed
    # PG custom archive. Render it as a script only, without a database target.
    scan(path)
    with tarfile.open(path, "r:") as archive:
        required = ("ledger.dump", "collected.tar", "restricted.tar", "evidence.tar")
        names = archive.getnames()
        for name in required:
            require(names.count(name) == 1 and archive.getmember(name).isfile()
                    and archive.getmember(name).size > 0)
        # pg_restore inherits the descriptor offset. Avoid buffered read-ahead
        # when checking the magic bytes and rewinding the archive.
        with archive.extractfile("ledger.dump") as source, tempfile.TemporaryFile(dir=path.parent, buffering=0) as dump:
            shutil.copyfileobj(source, dump)
            dump.seek(0)
            require(dump.read(5) == b"PGDMP")
            dump.seek(0)
            with tempfile.TemporaryDirectory(dir=path.parent) as protected:
                expanded = Path(protected, "ledger")
                with expanded.open("xb") as output:
                    subprocess.run(["docker", "exec", "-i", service_id("ledger"), "pg_restore", "--file=-"],
                                   stdin=dump, stdout=output, stderr=subprocess.DEVNULL, check=True, timeout=180)
                scan(expanded)


@contextmanager
def stopped(service):
    cid = service_id(service)
    run("docker", "stop", "--time", "20", cid)
    try:
        require(run("docker", "inspect", "-f", "{{.State.Running}}", cid).strip() == b"false")
        yield
        require(run("docker", "inspect", "-f", "{{.State.Running}}", cid).strip() == b"false")
    finally:
        run("docker", "start", cid)
        require(run("docker", "inspect", "-f", "{{.State.Running}}", cid).strip() == b"true")


@contextmanager
def unreadable(path):
    # Never read, copy or replace the secret. Restore the same inode on failure.
    require(not path.is_symlink() and path.is_file())
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW)
    try:
        info = os.fstat(fd)
        require(stat.S_ISREG(info.st_mode) and info.st_nlink == 1)
        mode = stat.S_IMODE(info.st_mode)
        require(mode in (0o400, 0o440, 0o444, 0o600, 0o640, 0o644))
        os.fchmod(fd, 0)
        try:
            yield
        finally:
            os.fchmod(fd, mode)
            require(stat.S_IMODE(os.fstat(fd).st_mode) == mode)
    finally:
        os.close(fd)


def startup_outage(name, cid):
    file, expected = {
        "api": ("db_api", b"database password file could not be read"),
        "connectors": ("broker_key", b"connector configuration unavailable or invalid"),
        "gateway": ("gateway_key", b"could not prepare its gateway key file"),
    }[name]
    require(Path("/fxhome/secrets").resolve() == Path("/fxhome/secrets"))
    with stopped(name):
        with unreadable(Path("/fxhome/secrets") / file):
            run("docker", "start", cid)
            try:
                require(run("docker", "wait", cid, timeout=30).strip() == b"1")
            finally:
                run("docker", "stop", "--time", "10", cid)
    deadline = time.monotonic() + 90
    while run("docker", "inspect", "-f", "{{.State.Health.Status}}", cid).strip() != b"healthy":
        require(time.monotonic() < deadline)
        time.sleep(1)
    return expected


def audit_sql(statement):
    return run("docker", "exec", "-i", service_id("ledger"), "psql", "-XqtA",
               "-U", "fartex", "-d", "fartex", "-v", "ON_ERROR_STOP=1",
               input=statement.encode()).strip()


def reject_unaudited_approval(path, reviewer):
    # The fixture case has no other request. The same approval must succeed
    # after removing the fault, ruling out an unrelated permanent denial.
    audit_sql("ALTER TABLE audit_log ADD CONSTRAINT fixture_no_approval "
              "CHECK (action <> 'reach.approved') NOT VALID")
    try:
        request(path + "/approve", 500, {"revision": 1}, reviewer)
        require(audit_sql("""
            SELECT (SELECT count(*) FROM reach_decisions WHERE kind='approved')
                 + (SELECT count(*) FROM audit_log WHERE action='reach.approved')
                 + (SELECT count(*) FROM case_events WHERE type='reach.approved')
                 + (SELECT count(*) FROM jobs WHERE kind='reach.collect')
        """) == b"0")
    finally:
        audit_sql("ALTER TABLE audit_log DROP CONSTRAINT fixture_no_approval")


def approval(owner, case):
    reviewer = login("operator", "add", "--approver", "reviewer")
    actor = request("/api/v1/session", cookie=owner)["operator"]["id"]
    other = request("/api/v1/session", cookie=reviewer)["operator"]["id"]
    require(actor != other)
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
    for operator, right in ((actor, "request"), (other, "approve")):
        request(case + "/collection-memberships", 204, dict(common, operator_id=operator, right=right), owner)
    window = dict(window_start=stamp(-1800), window_end=stamp(-300))
    requests = case + "/reach-requests"
    row = request(requests, 201, dict(common, **window), owner)
    require(row["state"] == "pending")
    path = requests + "/" + row["id"]
    request(path + "/approve", 403, {"revision": 1}, owner)
    request(path + "/approve", 409, {"revision": 2}, reviewer)
    reject_unaudited_approval(path, reviewer)
    accepted = request(path + "/approve", 200, {"revision": 1}, reviewer)
    require(accepted["state"] == "approved" and accepted["collection_id"])
    # The disabled broker must leave work queued, with no result or receipt.
    for _ in range(3):
        time.sleep(1)
        current, = [r for r in request(requests, cookie=owner)["items"] if r["id"] == row["id"]]
        require(current["job_status"] == "queued" and not current["outcome"]
                and not current["evidence"] and current["collection_id"] == accepted["collection_id"])
    require(request(path + "/revoke", 200, {}, owner)["state"] == "revoked")
    return window


ORIGINAL = b"synthetic M2 offline custody sample\n"
CUSTODY_IMAGE = "fxm2b-custody:dev"


def has_custody_image():
    # Only an explicitly staged checker can run this separate recovery drill.
    if os.environ.get("FXM2_PRELOADED") != "1":
        return False
    return subprocess.run(["docker", "image", "inspect", CUSTODY_IMAGE], stdout=subprocess.DEVNULL,
                          stderr=subprocess.DEVNULL, timeout=20).returncode == 0


def custody(op, trust=b"", reject=False):
    require(op in ("seed", "verify", "withdraw") and (not reject or op == "verify"))
    access = "ro" if op == "verify" else "rw"
    command = ["docker", "run", "--rm", "-i", "--pull", "never", "--network", "none",
               "--memory", "2g", "--cpus", "2", "--user", "65532:65532", "--read-only",
               "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "-e", "GOMAXPROCS=2",
               "-e", "GOGC=50", "-v", "fartex-collected:/data/collected:" + access,
               "-v", "fartex-restricted:/data/restricted:" + access,
               "--entrypoint", "/custody", CUSTODY_IMAGE, op]
    result = subprocess.run(command, input=trust, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=60)
    require(result.returncode == (1 if reject else 0))
    if op == "seed":
        require(0 < len(result.stdout) <= 4096)
        return result.stdout


def upload(owner, case):
    body = (b'--fxm2\r\nContent-Disposition: form-data; name="file"; filename="sample.txt"\r\n'
            b'Content-Type: text/plain\r\n\r\n' + ORIGINAL + b'\r\n--fxm2--\r\n')
    row = request(case + "/evidence", 201, body, owner, "multipart/form-data; boundary=fxm2")
    require(row["sha256"] == hashlib.sha256(ORIGINAL).hexdigest() and row["size_bytes"] == len(ORIGINAL))
    return "/api/v1/evidence/" + row["id"]


def verify(owner, evidence):
    prior = request(evidence + "/custody", cookie=owner)
    require(prior["chain_valid"] is True and not prior["file_verify_failed_at"])
    require(request(evidence + "/content", cookie=owner, raw=True) == ORIGINAL)
    # The API flushes the body before committing its read receipt. Wait only
    # for that append. Never accept an older completed read or a changed prefix.
    deadline = time.monotonic() + 10
    while True:
        chain = request(evidence + "/custody", cookie=owner)
        require(chain["chain_valid"] is True and not chain["file_verify_failed_at"])
        if chain["items"] != prior["items"]:
            break
        require(time.monotonic() < deadline)
        time.sleep(0.1)
    require(chain["file_verified_at"] and chain["items"][:-1] == prior["items"])
    require(chain["items"][0]["prev_hash"] == hashlib.sha256(ORIGINAL).hexdigest())
    last = chain["items"][-1]
    require(last["action"] == "read" and last["detail"]["outcome"] == "completed"
            and last["detail"]["bytes_sent"] == len(ORIGINAL))
    return chain["items"][0]["entry_hash"]


class Driver:
    def __init__(self, results, work, lane="disposable"):
        self.lane = lane
        self.path = results / "status.json"
        self.work = work
        self.checks = dict.fromkeys(CHECKS, "unverified")
        self.details = {"walkthrough": "not run", "requested": None, "covered": None,
                        "model": "fake only", "live": "not run",
                        "native_adapters_unverified": ["Windows", "AD", "cloud or SaaS API"]}
        if lane == "m2-analyst-walkthrough":
            self.details["walkthrough"] = dict(status="skipped", reason="No reviewed pinned browser harness")
        self.current = "isolation"

    def save(self):
        fixture_groups = {}
        for gate, members in FIXTURE_GROUPS.items():
            inputs = [k for k in ("ssh-input", "kind-input", "dbtest-input") if k in self.checks]
            required = members + (inputs if gate == "m2-source-matrix" else [])
            fixture_groups[gate] = aggregate(self.checks, required)
            self.checks[gate] = aggregate(self.checks, required + ADDITIONAL[gate])
        report = dict(summary(self.checks), details=self.details, lane=self.lane,
                      fixture_groups=fixture_groups, additional_requirements=ADDITIONAL)
        tmp = self.path.with_suffix(".tmp")
        tmp.write_text(json.dumps(report, indent=2) + "\n")
        tmp.replace(self.path)
        return report

    def begin(self, name):
        self.current = name
        print("M2 checking", name, flush=True)
        self.checks[name] = "failed"
        self.save()

    def passed(self):
        self.checks[self.current] = "passed"
        self.save()

    def install(self):
        self.begin("wrong-checksum")
        pinned(FX)
        bundle, = REL.glob("fartex-bundle-*-amd64.tar")
        digest = pinned(bundle)
        self.details["candidate_sha256"] = digest
        cmd = [FX, "install", "--engine", "docker", "--yes", "--no-open", "--bundle", bundle, "--sha256"]
        bad = subprocess.run([*cmd, "0"*64], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=120)
        require(bad.returncode != 0 and re.search(b"checksum|does not match|refused", bad.stdout, re.I))
        require(not run("docker", "ps", "-aq").strip())
        self.passed()
        upgrade = self.lane == "m2-install-and-upgrade" and Path("/m1").is_dir()
        if upgrade:
            self.begin("M1-upgrade")
            from historical import upgrade_m1
            self.details["M1-upgrade"] = upgrade_m1(bundle, digest)
            self.passed()
            # Update preserves M1's disabled fleet. Apply the requested overlay
            # separately so the next install must still be a genuine no-op.
            if os.getenv("FARTEX_ANALYSIS") == "1":
                self.begin("analysis-after-upgrade")
                run(*cmd, digest, env=dict(os.environ, FARTEX_ANALYSIS="1"))
                services = ["analysis", "lake-query", "yara"]
                for service in services:
                    state = run("docker", "inspect", "-f", "{{.State.Status}}", service_id(service))
                    require(state.strip() == b"running")
                self.details["analysis-after-upgrade"] = services
                self.passed()
        for check in (("warm",) if upgrade else ("offline-cold", "warm")):
            self.begin(check)
            started = time.monotonic()
            output = run(*cmd, digest)
            if check == "warm":
                require(b"already" in output)
            require(b"<html" in request("/login", raw=True).lower())
            owner = login("login-link")
            require(request("/api/v1/session", cookie=owner)["operator"]["id"])
            self.details[check + "_ms"] = round(1000 * (time.monotonic() - started))
            self.passed()
        self.begin("protected-state")
        directory = Path("/fxhome/secrets")
        require(directory.stat().st_mode & 0o777 == 0o700)
        require((directory / "reach_approval_key").stat().st_mode & 0o777 == 0o440)
        self.passed()
        with self.attempt("credential-seed"):
            put_canary()
        self.outages_and_restore(owner)

    def outages_and_restore(self, owner):
        with self.attempt("model-outage-human-upload"):
            with stopped("gateway"):
                case = "/api/v1/cases/" + request("/api/v1/cases", 201, {"title": "M2 synthetic"}, owner)["id"]
                evidence = upload(owner, case)
                original = verify(owner, evidence)
            self.checks["human-upload"] = "passed"
        with self.attempt("broker-outage"):
            with stopped("connectors"):
                delegated = request("/api/v1/cases", 201, {"title": "M2 synthetic approvals"}, owner)
                self.details["requested"] = approval(owner, "/api/v1/cases/" + delegated["id"])
            self.details["broker"] = "synthetic request stayed queued for three reads before revoke"
            self.checks["audit-outage"] = "passed"
            self.checks["request-approval-revoke"] = "passed"
        if self.checks["human-upload"] != "passed":
            # A gateway outage can fail before upload. Use a separate normal case.
            with self.attempt("human-upload"):
                normal = request("/api/v1/cases", 201, {"title": "M2 synthetic recovery"}, owner)
                evidence = upload(owner, "/api/v1/cases/" + normal["id"])
                original = verify(owner, evidence)
        if self.checks["credential-seed"] == "passed":
            self.logs()
        if self.checks["human-upload"] == "passed":
            try:
                self.restore(owner, evidence, original)
            except Exception as exc:
                self.failure(exc)

    def restore(self, owner, evidence, original):
        finding = None
        if os.getenv("FARTEX_ANALYSIS") == "1":
            self.begin("restored-finding")
            try:
                import restored_finding
                finding = restored_finding.seed(owner, self.work)
            except Exception as exc:
                self.failure(exc)
            else:
                self.checks["restored-finding"] = "unverified"
                self.save()
        anchor = None
        if has_custody_image():
            with self.attempt("custody-seed"):
                # Do not let Docker create empty volumes for a miswired kit.
                run("docker", "volume", "inspect", "fartex-collected", "fartex-restricted")
                with stopped("connectors"):
                    public = custody("seed")
                    custody("verify", public)
                anchor = public
        self.begin("backup-restore")
        backup = self.work / "case.fxbak"
        run(FX, "backup", "--out", backup)
        if self.checks["credential-seed"] == "passed":
            with self.attempt("backup-database-canaries"):
                scan_backup(backup)
            self.begin("backup-restore")
        damaged = self.work / "damaged.fxbak"
        damaged.write_bytes(b"invalid synthetic backup")
        try:
            run(FX, "restore", damaged, "--yes")
        except subprocess.CalledProcessError:
            require(verify(owner, evidence) == original)
        else:
            raise ValueError("damaged backup accepted")
        if anchor:
            with self.attempt("custody-withdraw"):
                with stopped("connectors"):
                    custody("withdraw", anchor)
                    custody("verify", anchor, reject=True)
            self.begin("backup-restore")
        run(FX, "restore", backup, "--yes")
        self.passed()
        if anchor and self.checks["custody-withdraw"] == "passed":
            with self.attempt("independent-signed-recovery"):
                with stopped("connectors"):
                    custody("verify", anchor)
                    custody("verify", reject=True)
        with self.attempt("original-custody"):
            require(verify(login("login-link"), evidence) == original)
        if finding:
            with self.attempt("restored-finding"):
                restored_finding.reproduce(login("login-link"), finding)
        if self.checks["credential-seed"] == "passed":
            with self.attempt("journal-canaries"):
                scan(Path("/fxhome/install-journal.jsonl"))

    def logs(self):
        for name in ("api", "connectors", "gateway"):
            self.begin(name + "-logs")
            try:
                cid = service_id(name)
                expected = startup_outage(name, cid) if self.checks["credential-seed"] == "passed" else None
                log = self.work / name
                with log.open("xb") as stream:
                    subprocess.run(["docker", "logs", cid], stdout=stream, stderr=subprocess.STDOUT,
                                   check=True, timeout=30)
                if log.stat().st_size:
                    scan(log)
                    if expected:
                        require(expected in log.read_bytes())
                    self.passed()
                else:
                    self.checks[self.current] = "unverified"
                    self.details[name + "_logs"] = "empty, unverified"
                    self.save()
            except Exception as exc:
                self.failure(exc)

    @contextmanager
    def attempt(self, name):
        self.begin(name)
        try:
            yield
        except Exception as exc:
            self.failure(exc)
        else:
            self.passed()

    def failure(self, exc):
        self.checks[self.current] = "failed"
        self.details[self.current] = failure_details(exc)
        print("M2 failed", self.current, self.details[self.current], file=sys.stderr, flush=True)
        self.save()

    def fixture_tests(self, preloaded):
        source = (["-v", "/src:/src:ro", "-v", "/go:/go:ro",
                   "-v", "/tmp/fxm2-go-cache:/root/.cache/go-build", "-w", "/src"]
                  if preloaded else [])
        with self.attempt("fake-gateway-traffic"):
            result = run(*COMPOSE, "run", "--rm", "-T", "--no-deps", *source, "fixtures",
                         "python3", "-B", "scripts/test/m2/gateway_traffic.py")
            require(result.strip() == b"M2 fake gateway traffic checked")
        groups = {
            "fake-model-and-outages": [
                "TestAgainstTheFakeProvider", "TestBudgetLimits", "TestProviderOutagesAreInconclusive",
                "TestGatewayRedactsEchoScript"],
            "endpoint-fixtures": [
                "TestM2EndpointCapturesNativeArtifacts", "TestM2EndpointReportsUnavailableArtifacts",
                "TestM2EndpointRefusesUnsafeExecution", "TestM2EndpointInterruptedTransferPreservesPriorCheckpoint"],
            "broker-fixtures": [
                "TestM2BrokerSessionCheckDetectsExternalRevocation", "TestM2BrokerRestoredWithoutBindings",
                "TestM2BrokerRejectsUnavailableGrantAndBinding", "TestM2BrokerKeepsCanariesPrivate",
                "TestM2ExecutorEnforcesBoundsAndCoverage", "TestM2BrokerWorkerKeepsSignedOutputsPrivate",
                "TestM2KubernetesReportsPermissionLossAndAuditGap", "TestM2KubernetesTransportUnavailable",
                "TestM2CustodyManifestAndTransfer"],
            "import-fixtures": ["TestM2ExportImportPreservesProvenance", "TestM2ExportImportRejectsChangedStage",
                                "TestM2ExportImportSourceVerification", "TestM2ExportImportObservesAuditEventWindow"],
            "staged-export-matrix": ["TestM2ExportWindowsFixture", "TestM2ExportADFixture", "TestM2ExportAPIFixture"],
        }
        for group, names in groups.items():
            with self.attempt(group):
                cmd = [*COMPOSE, "run", "--rm", "-T", "--no-deps", *source, "fixtures"]
                require(run(*cmd, "go", "env", "GOVERSION").strip() == b"go1.26.12")
                raw = run(*cmd, "go", "test", "-p", "1", "-count=1", "-tags", "fartex_fake",
                          "-json", "-run", "^(" + "|".join(names) + ")$", "./internal/gateway/fake",
                          "./internal/gateway/qualify", "./internal/broker", "./internal/evidence",
                          "./internal/collector/brokered", "./internal/collector/brokered/kubernetes",
                          "./internal/collector/brokered/importexport", "./internal/collector/brokered/ssh")
                capture = self.work / group
                capture.write_bytes(raw)
                scan(capture)
                expected = list(names)
                if group == "staged-export-matrix":
                    expected.extend(name + "/" + step for name in names
                                    for step in ("preserved", "deny-changed-class", "deny-changed-receipt"))
                require_tests((json.loads(line) for line in raw.splitlines()), expected)
                self.details[group] = len(names)
                if group == "staged-export-matrix":
                    self.details[group] = dict(
                        source="Synthetic staged JSON only, no native adapter or live source",
                        version="fixture-v3", classes=["windows-security", "ad-group-membership", "api-audit"],
                        requested="one hour per export", covered=None, custody="restricted original verified",
                        preserved=3, denied=6)
                if group == "endpoint-fixtures":
                    self.details["macOS"] = dict(source="synthetic logical profile", version="fxm2-macos-fixture-v1",
                        requested=["2026-01-01T00:00:00Z", "2026-01-01T01:00:00Z"], covered=None)

    def fixtures(self):
        preloaded = os.environ.get("FXM2_PRELOADED") == "1"
        if preloaded:
            os.environ["FXM2_DBTEST"] = "fxm2b-go:dev"
            os.environ["FXM2_KIND_INPUT"] = "/fixtures"
        else:
            os.environ["FXM2_DBTEST"] = "fxm2b-dbtest:dev"
            os.environ["FXM2_KIND_INPUT"] = "/rel"

        def available(name, image):
            if preloaded:
                return subprocess.run(["docker", "image", "inspect", image], stdout=subprocess.DEVNULL,
                                      stderr=subprocess.DEVNULL, timeout=20).returncode == 0
            file = REL / (name + ".tar")
            if not file.exists():
                return False
            self.begin(name + "-input")
            pinned(file)
            run("docker", "image", "load", "-i", file)
            run("docker", "image", "inspect", image)
            self.passed()
            return True

        dbtest = os.environ["FXM2_DBTEST"]
        if available("dbtest", dbtest):
            self.fixture_tests(preloaded)
            if available("ssh", "fxm2b-ssh:dev"):
                with self.attempt("linux-ssh"):
                    output = run("sh", HERE / "ssh/run.sh", dbtest,
                                 env=dict(os.environ, FXM2B_SSH_IMAGE="fxm2b-ssh:dev"))
                    capture = self.work / "ssh"
                    capture.write_bytes(output)
                    scan(capture)
                    require(b"28 SSH checks passed" in output and b"--- PASS: TestOpenSSHFixture (" in output)
                    self.details["linux-ssh"] = dict(source="OpenSSH synthetic dispatcher",
                        version="fxm2-linux-fixture-v1", requested=["2026-01-01T00:00:00Z", "2026-01-01T01:00:00Z"],
                        covered=["2026-01-01T00:00:00Z", "2026-01-01T01:00:00Z"], retention_gap=True)
        if available("kind", "fxm2b-kind:dev"):
            with self.attempt("kind"):
                for file in ("node.tar", "fixture.tar"):
                    if preloaded:
                        require((Path("/fixtures") / file).is_file())
                    else:
                        pinned(REL / file)
                output = run(*COMPOSE, "run", "--rm", "-T", "--no-deps", "kind", timeout=1200)
                capture = self.work / "kind"
                capture.write_bytes(output)
                scan(capture)
                require(b"--- SKIP" not in output and b"--- FAIL" not in output)
                for name in ("TestM2KindCollectsWithReadOnlyRole", "TestM2KindPermissionLossReportsGap"):
                    require(b"--- PASS: " + name.encode() + b" (" in output)
                self.details["kind"] = dict(source="kind", version="Kubernetes v1.37.0",
                                            requested="fixture clock -300s through +15s",
                                            covered="partial in permission-loss run",
                                            custody="restricted originals read after permission loss")


def main():
    os.umask(0o077)
    lane, = sys.argv[1:]
    selected = operations(lane)
    results = Path("/results")
    results.mkdir(exist_ok=True)
    directory = Path(tempfile.mkdtemp(dir=results, prefix=lane + "."))
    with tempfile.TemporaryDirectory(prefix="fxm2exit-") as tmp:
        d = Driver(directory, Path(tmp), lane)
        with d.attempt("isolation"):
            require(Path("/.dockerenv").is_file() and Path("/usr/local/share/fartex-m1e-test-lane").is_file())
            require(not any(os.getenv(key) for key in ("DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG")))
            if os.environ.get("FXM2_PRELOADED") == "1":
                check_preloaded_engine()
            require(run("docker", "context", "show").strip() == b"default")
            require(run("docker", "context", "inspect", "default", "--format",
                        "{{.Endpoints.docker.Host}}").strip() == b"unix:///var/run/docker.sock")
            require(run("docker", "info", "--format", "{{.Name}}").decode().strip() == socket.gethostname())
            require(not run("docker", "ps", "-aq").strip())
        if d.checks["isolation"] != "passed":
            return 1
        for operation in selected:
            if operation == "install" and lane == "disposable" and not any(REL.glob("fartex-bundle-*-amd64.tar")):
                continue
            try:
                getattr(d, operation)()
            except Exception as exc:
                d.failure(exc)
        report = d.save()
        print(json.dumps(report), flush=True)
        return 1 if report["status"] == "failed" else 3


if __name__ == "__main__":
    try:
        sys.exit(main())
    except Exception as exc:
        print("M2 controller failed", failure_details(exc), file=sys.stderr)
        sys.exit(1)
