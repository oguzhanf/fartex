"""Forward the lane registry until a collector blob is partly downloaded."""

import shutil
import sys
from contextlib import closing
from http.client import HTTPConnection, HTTPException
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from threading import Lock


control = Path(sys.argv[1])
cut = control / "cut"
reopen = control / "reopen"
cut_lock = Lock()
prefix_bytes = 4096


class RegistryProxy(BaseHTTPRequestHandler):
    # Send a status line for malformed TLS probes so Docker can fall back to HTTP.
    default_request_version = "HTTP/1.0"

    def log_message(self, *_args):
        pass

    def do_GET(self):
        self.forward()

    def do_HEAD(self):
        self.forward()

    def forward(self):
        if cut.exists() and not reopen.exists():
            return  # Close the request while the registry is unavailable.
        try:
            with closing(HTTPConnection("127.0.0.1", 5001, timeout=10)) as upstream:
                upstream.putrequest(self.command, self.path)
                # Docker sends its accepted manifest types as separate header fields.
                for key in ("Accept", "Range", "If-Range"):
                    for value in self.headers.get_all(key, ()):
                        upstream.putheader(key, value)
                upstream.endheaders()
                response = upstream.getresponse()
                if (
                    self.command == "GET"
                    and self.path.startswith("/v2/fartex/fartex-collector/blobs/")
                    and response.status in (200, 206)
                    and int(response.getheader("Content-Length", "0")) > prefix_bytes
                ):
                    with cut_lock:
                        if not cut.exists():
                            chunk = response.read(prefix_bytes)
                            if len(chunk) == prefix_bytes:
                                self.send_registry_headers(response)
                                self.wfile.write(chunk)
                                # Preserve Content-Length and close with the body incomplete.
                                cut.touch()
                                return
                        elif not reopen.exists():
                            return
                self.send_registry_headers(response)
                if self.command == "GET":
                    shutil.copyfileobj(response, self.wfile, length=64 * 1024)
        except (OSError, HTTPException):
            # A client may drop a connection while canceling its other blob downloads.
            return

    def send_registry_headers(self, response):
        self.send_response_only(response.status, response.reason)
        for key, value in response.getheaders():
            if key.lower() not in ("connection", "keep-alive", "transfer-encoding"):
                self.send_header(key, value)
        self.send_header("Connection", "close")
        self.end_headers()


with ThreadingHTTPServer(("127.0.0.1", 5000), RegistryProxy) as server:
    server.serve_forever()
