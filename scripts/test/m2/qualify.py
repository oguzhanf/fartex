"""Offline checks shared by the disposable M2 controller and its tests."""
import base64
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import time

CANARY = b"fxm2b-synthetic-credential-canary"


def variants(marker):
    yield marker
    yield marker.hex().encode()
    yield marker.hex().upper().encode()
    yield marker.decode().encode("utf-16-le")
    yield marker.decode().encode("utf-16-be")
    yield b"".join(b"%%%02X" % c for c in marker)
    yield b"".join(b"%%%02x" % c for c in marker)
    for shift in range(3):
        # Match complete base64 sextets even inside a longer encoded value.
        encoded = base64.b64encode(b" " * shift + marker)
        core = encoded[(8 * shift + 5) // 6:(8 * (len(marker) + shift)) // 6]
        yield core
        yield core.translate(bytes.maketrans(b"+/", b"-_"))


ESCAPED_BYTE = re.compile(rb"(?:%|\\u00)([0-9a-fA-F]{2})")


def scan(path):
    if path.is_symlink() or not path.is_file() or not path.stat().st_size:
        raise ValueError("capture unavailable")
    patterns = {p for m in (CANARY, b"fxm2k-synthetic-secret",
                            b"fxm2k-log-canary", b"fxm2k-hidden-pod-field", b"gateway-fixture-secret-0123456789-xy") for p in variants(m)}
    # A JSON escape can occupy six raw bytes. Keep raw overlap so that an
    # escape split across reads is decoded only when both digits are present.
    overlap = 6 * max(map(len, patterns))
    tail = b""
    with path.open("rb") as stream:
        while block := stream.read(65536):
            chunk = tail + block
            decoded = ESCAPED_BYTE.sub(lambda m: bytes([int(m[1], 16)]), chunk)
            if any(pattern in chunk or (decoded is not chunk and pattern in decoded)
                   for pattern in patterns):
                raise ValueError("canary detected")
            tail = chunk[-overlap:]


def require_tests(events, names):
    passed = []
    for event in events:
        if event["Action"] in ("fail", "skip"):
            raise ValueError("failed or skipped fixture")
        if event["Action"] == "pass" and event.get("Test") in names:
            passed.append(event["Test"])
    if not names or sorted(names) != sorted(passed):
        raise ValueError("missing or duplicate fixture")


def summary(checks):
    statuses = ("passed", "failed", "unverified")
    if not checks or set(checks.values()).difference(statuses):
        raise ValueError("invalid results")
    for gate in ("m2-authorized-live-exit", "m2-analyst-walkthrough"):
        if checks.get(gate) == "passed":
            raise ValueError("unsupported result")
    return dict(lane="disposable", environment="Debian Docker amd64, outer network none",
                milestone=False, status="failed" if "failed" in checks.values() else "incomplete",
                checks=checks, counts={s: list(checks.values()).count(s) for s in statuses})


def validate(record, scenario, candidate, now):
    if (record["lane"] != "authorized-live" or record["model"] != "none"
            or any(record[k] is not True for k in ("s1", "isolation", "approved", "review_closed"))
            or record["scenario_sha256"] != scenario or record["candidate_sha256"] != candidate
            or any(type(record[k]) is not int for k in ("issued", "expires"))
            or not record["issued"] <= now < record["expires"] <= record["issued"] + 900):
        raise ValueError("attestation rejected")


def attest():
    key = Path("/etc/fxm2/owner.pub")
    root = Path("/input")
    receipt, signature, scenario = (root / f for f in ("receipt.json", "receipt.sig", "scenario.json"))
    candidate = Path("/rel/SHA256SUMS")
    for f in (key, receipt, signature, scenario, candidate):
        if (f.is_symlink() or not f.is_file() or not 0 < f.stat().st_size <= 1048576
                or f.stat().st_uid != 0 or f.stat().st_mode & (0o022 if f in (key, candidate) else 0o077)
                or not os.statvfs(f).f_flag & os.ST_RDONLY):
            raise ValueError("unprotected input")
    subprocess.run(["openssl", "pkeyutl", "-verify", "-pubin", "-inkey", key, "-rawin",
                    "-in", receipt, "-sigfile", signature], check=True, timeout=10,
                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    validate(json.loads(receipt.read_bytes()), hashlib.sha256(scenario.read_bytes()).hexdigest(),
             hashlib.sha256(candidate.read_bytes()).hexdigest(), int(time.time()))


if __name__ == "__main__":
    try:
        action, *args = sys.argv[1:]
        if action == "scan" and args:
            for item in args:
                scan(Path(item))
        elif action == "attest" and not args:
            attest()
        elif action == "tests":
            with open(args[0]) as stream:
                require_tests((json.loads(line) for line in stream), args[1:])
        else:
            raise ValueError("invalid check")
    except Exception:
        sys.exit("M2 check rejected")
