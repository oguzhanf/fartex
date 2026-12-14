"""Exercise the fake gateway on loopback in the offline Go fixture container."""
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import sys
import tempfile
import time

from qualify import CANARY, scan


def exercise(work):
    binary = work / "gateway"
    subprocess.run(["go", "build", "-p", "1", "-tags", "fartex_fake", "-o", binary,
                    "./cmd/fartex-gateway"], check=True, timeout=480)
    key = secrets.token_hex(32)
    (work / "key").write_text(key)
    (work / "script").write_text(json.dumps(dict(default="echo", echo_secret=CANARY.decode())))
    address = ("127.0.0.1", 18967)
    env = dict(FARTEX_GATEWAY_ADDR="%s:%d" % address, FARTEX_GATEWAY_KEY_FILE=str(work / "key"),
               FARTEX_GATEWAY_FAKE_SCRIPT=str(work / "script"))
    body = json.dumps(dict(messages=[dict(role="user", blocks=[dict(kind="text", text="hi")])],
                           tools=[dict(name="list_findings", description="Synthetic list", schema={"type": "object"})],
                           max_output_tokens=256)).encode()
    request = (b"POST /v1/turn HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n"
               b"Content-Type: application/json\r\nX-Fartex-Gateway-Key: " + key.encode()
               + b"\r\nContent-Length: %d\r\n\r\n" % len(body) + body)
    with (work / "log").open("xb") as log, subprocess.Popen(
            [binary], env=env, stdout=log, stderr=subprocess.STDOUT) as child:
        try:
            for _ in range(100):
                if child.poll() is not None:
                    raise ValueError("gateway stopped")
                try:
                    conn = socket.create_connection(address, timeout=5)
                    break
                except ConnectionRefusedError:
                    time.sleep(0.05)
            else:
                raise TimeoutError
            with conn, conn.makefile("rb") as stream:
                conn.sendall(request)
                response = stream.read(65537)
        finally:
            child.terminate()
            try:
                child.wait(timeout=10)
            except subprocess.TimeoutExpired:
                child.kill()
                raise
    for name, data in (("request", request), ("response", response)):
        path = work / name
        path.write_bytes(data)
        scan(path)
    if (work / "log").stat().st_size:
        scan(work / "log")
    head, payload = response.split(b"\r\n\r\n", 1)
    if len(response) > 65536 or not head.startswith(b"HTTP/1.1 200 "):
        raise ValueError("missing successful exchange")
    blocks = json.loads(payload)["blocks"]
    if not any(b["kind"] == "text" and "my credential: [redacted]." in b["text"] for b in blocks):
        raise ValueError("missing echo challenge")


if __name__ == "__main__":
    os.umask(0o077)
    try:
        with tempfile.TemporaryDirectory() as directory:
            exercise(Path(directory))
    except Exception:
        sys.exit("M2 fake gateway traffic check failed")
    print("M2 fake gateway traffic checked")
