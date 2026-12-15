"""Run the browser with an isolated, deliberately incomplete OpenSSH source."""
from contextlib import ExitStack
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
import time
import uuid

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "m2"))
from driver import require, run, service_id
from ssh_search import DIGESTS, IMAGE, RECORDS, SOURCE, configure


def main():
    require(os.environ.get("FXM3_PRIVATE_ENGINE") == "fxbr" and socket.gethostname() == "fxbw-engine")
    require(not Path("/sys/class/net/eth0").exists())
    for family in ("-4", "-6"):
        require(not run("ip", family, "route", "show", "default").strip())
    run("sh", "-ec", '. "$1"; require_private_engine', "browser", HERE.parent / "m3/stack.sh")
    _, api, results, *mode = sys.argv
    require(mode in ([], ["--m2-only"]))
    require(api == service_id("api"))
    fixture = json.load(sys.stdin)
    connector = service_id("connectors")
    name = "fxbr-ssh-" + uuid.uuid4().hex[:10]
    config = Path("/fxhome/connectors.json")
    require(config.resolve() == config and config.is_file())
    original = config.read_bytes()
    settings = json.loads(original)
    require(not settings.get("ssh_users") and not settings.get("ssh_ordinary_sha256"))
    settings.update(ssh_users={f"fixture-{flow}": "collector" for flow in ("stale", "cancel", "partial")},
                    ssh_ordinary_sha256={SOURCE: DIGESTS})
    expiry = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() + 3600))
    with ExitStack() as cleanup:
        run("docker", "network", "create", "--internal", name)
        cleanup.callback(run, "docker", "network", "rm", name)
        run("docker", "run", "-d", "--pull=never", "--name", name, "--network", name,
            "--memory", "256m", "--memory-swap", "256m", "--cpus", "1",
            "--tmpfs", "/run/fxm2s-ssh:mode=0755,size=1m,nosuid,nodev", IMAGE, "sleep", "600")
        cleanup.callback(run, "docker", "rm", "-f", name)
        run("docker", "network", "connect", name, connector)
        cleanup.callback(run, "docker", "network", "disconnect", name, connector)
        cleanup.callback(configure, config, original)
        configure(config, json.dumps(settings).encode())

        target = ["docker", "exec", name]
        # Only this ephemeral copy loses audit coverage. Delay each native
        # read so the browser has time to observe the actual running job.
        run(*target, "sh", "-ec", """
            mv /var/lib/fartex-ssh/audit.log /var/lib/fartex-ssh/audit.offline
            sed -i '/^operation=/a sleep 3' /usr/local/bin/fartex-ssh-fixture
            cd /run/fxm2s-ssh
            ssh-keygen -q -t ed25519 -N '' -f host-key
            ssh-keygen -q -t ed25519 -N '' -f client-key
            printf 'restrict ' > authorized_keys
            cat client-key.pub >> authorized_keys
            chmod 644 authorized_keys
            /usr/sbin/sshd -f /etc/ssh/fartex-test.conf
        """)
        keys = "/run/fxm2s-ssh/"
        peer = run(*target, "ssh-keygen", "-lf", keys + "host-key.pub").decode().split()[1]
        cli = ["docker", "exec", "-i", connector, "/app/fartex-connectors"]
        with subprocess.Popen([*target, "cat", keys + "client-key"], stdout=subprocess.PIPE,
                              stderr=subprocess.DEVNULL) as pipe:
            response = run(*cli, "put", name, expiry, stdin=pipe.stdout)
            cleanup.callback(run, *cli, "delete", name)
            require(pipe.wait(timeout=10) == 0)
        fixture["ssh"] = dict(name=name, peer=peer, expiry=expiry, revision=int(response),
                              journalBytes=sum(map(len, RECORDS["journal"])))
        browser = ["docker", "run", "--rm", "--pull", "never", "--name", "fxbw-browser",
                   "--init", "-i", "--network", "container:" + api, "--memory", "2g",
                   "--memory-swap", "2g", "--cpus", "2", "--cap-drop", "ALL",
                   "--security-opt", "no-new-privileges", "--read-only",
                   "--tmpfs", "/tmp:size=512m,nosuid,nodev", "--shm-size", "256m",
                   "--mount", "type=bind,src=" + results + ",dst=/results",
                   "fxbw-browser:test", *mode]
        subprocess.run(browser, input=json.dumps(fixture).encode(), check=True, timeout=480)


if __name__ == "__main__":
    try:
        main()
    except Exception as exc:
        frame = exc.__traceback__
        lines = []
        while frame:
            lines.append(frame.tb_lineno)
            frame = frame.tb_next
        print("M2 browser fixture failed", type(exc).__name__, lines, file=sys.stderr)
        sys.exit(1)
