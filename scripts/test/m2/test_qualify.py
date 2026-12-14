"""Offline regression checks. No Docker daemon, credentials, browser or lab."""
import base64
import hashlib
from contextlib import nullcontext, redirect_stdout, redirect_stderr
import io
import os
import subprocess
import tarfile
from unittest.mock import patch
import json
import tempfile
import unittest
from pathlib import Path

import qualify
import driver
import restored_finding


class ControllerTests(unittest.TestCase):
    def test_download_requires_a_new_completed_read_after_flush(self):
        digest = hashlib.sha256(driver.ORIGINAL).hexdigest()
        first = dict(action="received", prev_hash=digest, entry_hash="receipt")
        read = dict(action="read", detail=dict(outcome="completed", bytes_sent=len(driver.ORIGINAL)))
        prior = dict(chain_valid=True, file_verified_at="earlier", file_verify_failed_at=None, items=[first, read])
        current = dict(prior, items=[first, read, read])
        with patch.object(driver, "request", side_effect=[prior, driver.ORIGINAL, prior, current]) as call, \
             patch.object(driver.time, "sleep"):
            self.assertEqual(driver.verify("owner", "/fixture"), "receipt")
            self.assertEqual(call.call_count, 4)
        with patch.object(driver, "request", side_effect=[prior, driver.ORIGINAL, prior]), \
             patch.object(driver.time, "monotonic", side_effect=[0, 60]):
            with self.assertRaises(ValueError):
                driver.verify("owner", "/fixture")

    def test_service_outage_restores_original_mode_even_on_failure(self):
        with tempfile.TemporaryDirectory() as tmp:
            file = Path(tmp, "fixture")
            file.touch()
            file.chmod(0o440)
            with self.assertRaisesRegex(RuntimeError, "interrupted"):
                with driver.unreadable(file):
                    self.assertEqual(file.stat().st_mode & 0o777, 0)
                    raise RuntimeError("interrupted")
            self.assertEqual(file.stat().st_mode & 0o777, 0o440)
            alias = Path(tmp, "alias")
            alias.symlink_to(file)
            with self.assertRaises(ValueError):
                with driver.unreadable(alias):
                    self.fail("followed a symlink")

    def test_audit_fixture_is_removed_on_unexpected_approval(self):
        with patch.object(driver, "audit_sql", return_value=b"0") as sql, \
             patch.object(driver, "request", side_effect=ValueError("unexpected approval")):
            with self.assertRaisesRegex(ValueError, "unexpected approval"):
                driver.reject_unaudited_approval("/requests", "reviewer")
            self.assertIn("ADD CONSTRAINT", sql.call_args_list[0].args[0])
            self.assertIn("DROP CONSTRAINT", sql.call_args_list[-1].args[0])

    def test_restored_finding_requires_fresh_identity_and_exact_locator_and_rule(self):
        data = b"synthetic"
        digest = hashlib.sha256(data).hexdigest()
        signature = (digest, "record:1", "rule")
        before = ("old", "finding", signature)
        for result in (("old", "new-finding", signature), ("new", "finding", signature),
                       ("new", "new-finding", (digest, "record:2", "rule")),
                       ("new", "new-finding", (digest, "record:1", "changed"))):
            with patch.object(restored_finding, "request", side_effect=[data, {"chain_valid": True}]), \
                 patch.object(restored_finding, "analyze", return_value=result) as analyze:
                with self.assertRaises(ValueError):
                    restored_finding.reproduce("owner", before)
                analyze.assert_called_once_with("owner", data)
        with patch.object(restored_finding, "request", return_value=b"altered"), \
             patch.object(restored_finding, "analyze") as analyze:
            with self.assertRaises(ValueError):
                restored_finding.reproduce("owner", before)
            analyze.assert_not_called()

    def test_walkthrough_has_no_work_and_serializes_a_skip(self):
        lane = "m2-analyst-walkthrough"
        self.assertEqual(driver.operations(lane), ())
        with tempfile.TemporaryDirectory() as tmp:
            d = driver.Driver(Path(tmp), Path(tmp), lane)
            report = d.save()
            self.assertEqual(report["checks"][lane], "unverified")
            self.assertEqual(report["details"]["walkthrough"]["status"], "skipped")
            self.assertIn("pinned", report["details"]["walkthrough"]["reason"])
            self.assertEqual(report["status"], "incomplete")
            self.assertFalse(report["milestone"])
        with self.assertRaises(ValueError):
            driver.operations("m2-authorized-live-exit")

    def test_fixture_group_requires_all_components_and_cannot_pass_live_gate(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = driver.Driver(Path(tmp), Path(tmp))
            for gate, members in driver.FIXTURE_GROUPS.items():
                d.checks.update(dict.fromkeys(members, "passed"))
                self.assertEqual(d.save()["fixture_groups"][gate], "passed")
                for member in members:
                    d.checks[member] = "unverified"
                    self.assertEqual(d.save()["fixture_groups"][gate], "unverified")
                    d.checks[member] = "failed"
                    self.assertEqual(d.save()["fixture_groups"][gate], "failed")
                    d.checks[member] = "passed"
            result = d.save()
            self.assertFalse(result["milestone"])
            self.assertEqual(result["status"], "incomplete")
            self.assertEqual(result["checks"]["m2-source-matrix"], "unverified")

    def test_synthetic_put_uses_only_stdin_and_never_accepts_echo(self):
        with patch.object(driver, "service_id", return_value="abc"), patch.object(driver.subprocess, "run") as run:
            run.return_value = subprocess.CompletedProcess([], 0, stdout=b"123\n")
            driver.put_canary()
            self.assertNotIn(driver.CANARY.decode(), str(run.call_args.args))
            self.assertEqual(run.call_args.kwargs["input"], driver.CANARY)
            run.return_value = subprocess.CompletedProcess([], 0, stdout=driver.CANARY)
            with self.assertRaises(ValueError):
                driver.put_canary()

    def test_empty_logs_and_missing_seed_cannot_pass_canaries(self):
        with tempfile.TemporaryDirectory() as tmp, redirect_stdout(io.StringIO()):
            d = driver.Driver(Path(tmp), Path(tmp))
            with patch.object(driver, "service_id", return_value="abc"), patch.object(driver.subprocess, "run"):
                d.logs()
            for key in ("api-logs", "connectors-logs", "gateway-logs"):
                self.assertEqual(d.checks[key], "unverified")
            self.assertEqual(d.save()["fixture_groups"]["m2-secret-canaries-and-outages"], "unverified")

    def test_log_leak_is_reported_and_other_logs_are_still_checked(self):
        with tempfile.TemporaryDirectory() as tmp, redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()) as log:
            d = driver.Driver(Path(tmp), Path(tmp))
            def output(cmd, **kwargs):
                kwargs["stdout"].write(driver.CANARY if cmd[-1] == "api" else b"fixture")
            with patch.object(driver, "service_id", side_effect=lambda name: name), \
                 patch.object(driver.subprocess, "run", side_effect=output):
                d.logs()
            self.assertEqual(d.checks["api-logs"], "failed")
            self.assertEqual(d.checks["gateway-logs"], "passed")
            self.assertNotIn(driver.CANARY.decode(), d.path.read_text() + log.getvalue())

    def test_expanded_dump_and_custody_members_must_be_scanned(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp, "backup")
            def archive(parts):
                with tarfile.open(path, "w") as output:
                    for name in parts:
                        info = tarfile.TarInfo(name)
                        data = b"PGDMP" + bytes(16384)
                        info.size = len(data)
                        output.addfile(info, io.BytesIO(data))
            archive(["ledger.dump"])
            with self.assertRaises(ValueError):
                driver.scan_backup(path)
            archive(["ledger.dump", "collected.tar", "restricted.tar", "evidence.tar"])
            with patch.object(driver, "service_id", return_value="abc"), patch.object(driver.subprocess, "run") as run:
                def expand(command, **kwargs):
                    self.assertIn("--file=-", command)
                    self.assertNotIn("-d", command)
                    fd = kwargs["stdin"].fileno()
                    self.assertEqual(os.lseek(fd, 0, os.SEEK_CUR), 0)
                    self.assertEqual(os.read(fd, 5), b"PGDMP")
                    kwargs["stdout"].write(base64.b64encode(driver.CANARY))
                run.side_effect = expand
                with self.assertRaisesRegex(ValueError, "canary detected"):
                    driver.scan_backup(path)

    def test_recovery_check_fails_closed_on_unexpected_helper_result(self):
        for code in (0, 1, 125, 126, 127):
            result = subprocess.CompletedProcess(["helper"], code, stdout=b"")
            with patch.object(driver.subprocess, "run", return_value=result) as helper:
                if code == 1:
                    driver.custody("verify", b"", reject=True)
                else:
                    with self.assertRaises(ValueError):
                        driver.custody("verify", b"", reject=True)
                args = helper.call_args.args[0]
                self.assertIn("fartex-restricted:/data/restricted:ro", args)
                self.assertIn("fartex-collected:/data/collected:ro", args)
                self.assertIn("none", args)

    def test_restore_requires_removed_fixture_and_fresh_verified_read(self):
        with tempfile.TemporaryDirectory() as tmp, redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
            d = driver.Driver(Path(tmp), Path(tmp))
            commands = []
            def stock(*args):
                if args[:3] == ("docker", "volume", "inspect"):
                    return
                commands.append(args[1])
                if "damaged.fxbak" in str(args):
                    raise subprocess.CalledProcessError(1, ["restore"])
            def helper(op, trust=b"", reject=False):
                commands.append(op + ("-reject" if reject else ""))
                return b"public"
            with patch.object(driver, "run", side_effect=stock), patch.object(driver, "scan"), \
                 patch.object(driver, "verify", return_value="digest"), patch.object(driver, "login"), \
                 patch.object(driver, "stopped", side_effect=lambda _: nullcontext()), \
                 patch.object(driver, "has_custody_image", return_value=True), \
                 patch.object(driver, "custody", side_effect=helper):
                d.restore("owner", "evidence", "digest")
            self.assertEqual(commands, ["seed", "verify", "backup", "restore", "withdraw", "verify-reject",
                                        "restore", "verify", "verify-reject"])
            self.assertEqual(d.checks["independent-signed-recovery"], "passed")
    def test_rerun_lanes_do_not_pull_in_unrelated_work(self):
        self.assertEqual(driver.operations("disposable"), ("fixtures", "install"))
        self.assertEqual(driver.operations("m2-source-matrix"), ("fixtures",))
        for lane in ("m2-custody-restore", "m2-install-and-upgrade", "m2-secret-canaries-and-outages"):
            self.assertEqual(driver.operations(lane), ("install",))
        with self.assertRaises(ValueError):
            driver.operations("unknown")

    def test_failed_components_propagate_without_promoting_missing_gates(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = driver.Driver(Path(tmp), Path(tmp), "m2-source-matrix")
            d.checks["kind"] = "passed"
            self.assertEqual(d.save()["checks"]["m2-source-matrix"], "unverified")
            d.checks["linux-ssh"] = "failed"
            report = d.save()
            self.assertEqual(report["lane"], "m2-source-matrix")
            self.assertEqual(report["checks"]["m2-source-matrix"], "failed")
            self.assertEqual(report["checks"]["m2-install-and-upgrade"], "unverified")

    def test_approval_failure_does_not_prevent_backup(self):
        with tempfile.TemporaryDirectory() as tmp, redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
            d = driver.Driver(Path(tmp), Path(tmp), "m2-custody-restore")
            with patch.object(driver, "stopped", side_effect=lambda _: nullcontext()), \
                 patch.object(driver, "request", return_value={"id": "synthetic"}), \
                 patch.object(driver, "upload", return_value="sample"), \
                 patch.object(driver, "verify", return_value="digest"), \
                 patch.object(driver, "approval", side_effect=ValueError("private")), \
                 patch.object(d, "restore") as restore:
                d.outages_and_restore("owner")
            restore.assert_called_once_with("owner", "sample", "digest")
            report = d.save()
            self.assertEqual(report["checks"]["m2-secret-canaries-and-outages"], "failed")
            self.assertEqual(report["checks"]["m2-custody-restore"], "unverified")
            self.assertNotIn("private", d.path.read_text())

    def test_missing_or_empty_capture_is_not_clean(self):
        with tempfile.TemporaryDirectory() as tmp:
            f = Path(tmp, "capture")
            for _ in range(2):
                with self.assertRaises((OSError, ValueError)):
                    qualify.scan(f)
                f.touch()

    def test_gateway_escaped_canaries_across_chunks(self):
        with tempfile.TemporaryDirectory() as tmp:
            capture = Path(tmp, "traffic")
            for marker in (driver.CANARY.replace(b"-", b"%2d"),
                           driver.CANARY.replace(b"-", br"\u002d"),
                           b"".join(br"\u00%02X" % c for c in driver.CANARY)):
                capture.write_bytes(b" " * 65532 + marker)
                with self.assertRaisesRegex(ValueError, "^canary detected$"):
                    qualify.scan(capture)

    def test_canaries_across_chunks(self):
        with tempfile.TemporaryDirectory() as tmp:
            f = Path(tmp, "capture")
            marker = b"fxm2b-synthetic-credential-canary"
            for value in (marker, marker.hex().encode(), base64.b64encode(marker).rstrip(b"="),
                          marker.decode().encode("utf-16-le"),
                          b"".join(b"%%%02X" % c for c in marker)):
                f.write_bytes(b" " * 65535 + value)
                with self.assertRaisesRegex(ValueError, "^canary detected$"):
                    qualify.scan(f)
            f.write_bytes(b"synthetic clean capture")
            qualify.scan(f)

    def test_missing_duplicate_skipped_or_failed_test_cannot_pass(self):
        ok = {"Action": "pass", "Test": "TestExpected"}
        for events in ([], [ok, ok], [dict(ok, Action="skip")], [ok, dict(ok, Action="fail")],
                       [dict(ok, Test="TestExpected/child")]):
            with self.assertRaises(ValueError):
                qualify.require_tests(events, ["TestExpected"])
        qualify.require_tests([ok], ["TestExpected"])

    def test_no_live_or_browser_pass(self):
        report = qualify.summary({"offline": "passed", "restore": "unverified"})
        self.assertFalse(report["milestone"])
        self.assertEqual(report["status"], "incomplete")
        self.assertEqual(report["counts"]["unverified"], 1)
        self.assertEqual(qualify.summary({"offline": "failed"})["status"], "failed")
        for gate in ("m2-authorized-live-exit", "m2-analyst-walkthrough"):
            with self.assertRaises(ValueError):
                qualify.summary({gate: "passed"})

    def test_failure_is_durable_and_other_fixtures_can_continue(self):
        with tempfile.TemporaryDirectory() as tmp, redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()) as log:
            d = driver.Driver(Path(tmp), Path(tmp))
            with d.attempt("linux-ssh"):
                raise subprocess.CalledProcessError(1, ["private-argument"], output=b"PASS one\nprivate-output")
            with d.attempt("kind"):
                pass
            portable = d.path.read_text()
            report = json.loads(portable)
            self.assertEqual(report["checks"]["linux-ssh"], "failed")
            self.assertEqual(report["status"], "failed")
            self.assertEqual(report["checks"]["kind"], "passed")
            self.assertEqual(report["details"]["linux-ssh"]["completed_steps"], 1)
            self.assertGreater(report["details"]["linux-ssh"]["line"], 0)
            self.assertNotIn("private-", portable + log.getvalue())

    def test_preloaded_cgroup_scope(self):
        for group in ("0::/init", "0::/"):
            driver.check_preloaded_group(group, "0::/init", True)
        for group, daemon, delegated in (("0::/init/nested", "0::/init", True),
                                         ("0::/init", "0::/other", True),
                                         ("0::/init", "0::/init", False)):
            with self.assertRaises(ValueError):
                driver.check_preloaded_group(group, daemon, delegated)

    def test_failure_in_outage_always_restarts_only_selected_service(self):
        with patch.object(driver, "run", side_effect=[b"ab1234567890", b"", b"false", b"", b"true"]) as fake:
            with self.assertRaises(ValueError):
                with driver.stopped("gateway"):
                    raise ValueError("synthetic failure")
            self.assertEqual(fake.call_args_list[-2].args, ("docker", "start", "ab1234567890"))

    def test_fixture_manifests_include_current_names(self):
        root = Path(__file__).resolve().parents[3]
        if not (root / "internal").is_dir():
            self.skipTest("standalone controller image")
        import re
        names = re.findall(r'"(Test[A-Za-z0-9]+)"', Path(driver.__file__).read_text())
        self.assertGreaterEqual(len(names), 23)
        files = list((root / "internal").rglob("*_test.go"))
        source = "\n".join(path.read_text(encoding="utf-8") for path in files)
        for name in names:
            self.assertIn("func " + name + "(", source)

    def test_receipt_scope_and_age(self):
        record = dict(lane="authorized-live", isolation=True, s1=True, approved=True,
                      review_closed=True, scenario_sha256="a"*64, candidate_sha256="b"*64,
                      issued=900, expires=1050, model="none")
        qualify.validate(record, "a"*64, "b"*64, 1000)
        for key, bad in dict(isolation=False, review_closed=False, approved=1,
                             lane="disposable", issued=1001, expires=999,
                             candidate_sha256="c"*64, scenario_sha256="d"*64).items():
            with self.assertRaises(ValueError):
                qualify.validate(dict(record, **{key: bad}), "a"*64, "b"*64, 1000)


if __name__ == "__main__":
    unittest.main()
