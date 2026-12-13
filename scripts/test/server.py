#!/usr/bin/env python3
"""Fake Fartex release server for the bootstrap tests.

Port 8080 serves the release tree in /srv. Special first path parts:
  /redirevil, /redirproto, /redirloop, /redirrel  302 to a non-loopback host, a
                  scheme-relative host, itself, and a relative good path
  /redirhttp/...  302 to http://127.0.0.1:8080/good/... (a redirect that must be refused)
  /slow/...       serves /srv/good, but the launcher arrives one byte a second
Port 8081 is a fake HTTP proxy. It records each request and answers 502.
State files (one line per event) are written to /state.
"""
import http.server
import os
import socketserver
import threading
import time

SRV = "/srv"
STATE = "/state"


def note(name):
    with open(os.path.join(STATE, name), "a") as f:
        f.write("x\n")


class Release(http.server.SimpleHTTPRequestHandler):
    def __init__(self, *a, **k):
        super().__init__(*a, directory=SRV, **k)

    def log_message(self, fmt, *args):
        pass

    def do_GET(self):
        parts = self.path.split("/", 2)  # ['', first, rest]
        first = parts[1] if len(parts) > 1 else ""
        rest = parts[2] if len(parts) > 2 else ""
        if first == "redirhttp":
            self.send_response(302)
            self.send_header("Location", "http://127.0.0.1:8080/good/" + rest)
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        if first in ("redirevil", "redirproto", "redirloop", "redirrel"):
            target = {
                "redirevil": "http://example.com/" + rest,
                "redirproto": "//evil.example/" + rest,
                "redirloop": "/redirloop/" + rest,
                "redirrel": "/good/" + rest,
            }[first]
            self.send_response(302)
            self.send_header("Location", target)
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        if first == "slow":
            self.path = "/good/" + rest
            if rest.rsplit("/", 1)[-1].startswith("fartex-"):
                note("slow-hits")
                self.send_response(200)
                self.send_header("Content-Length", "100000")
                self.end_headers()
                try:
                    for _ in range(100000):
                        self.wfile.write(b"x")
                        self.wfile.flush()
                        time.sleep(1)
                except OSError:
                    pass
                return
        super().do_GET()


class Proxy(http.server.BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):
        pass

    def _refuse(self):
        note("proxy-hits")
        self.send_response(502)
        self.send_header("Content-Length", "0")
        self.end_headers()

    do_CONNECT = do_GET = do_HEAD = do_POST = _refuse


class Server(socketserver.ThreadingMixIn, http.server.HTTPServer):
    daemon_threads = True
    allow_reuse_address = True


os.makedirs(STATE, exist_ok=True)
threading.Thread(target=Server(("0.0.0.0", 8081), Proxy).serve_forever, daemon=True).start()
Server(("0.0.0.0", 8080), Release).serve_forever()
