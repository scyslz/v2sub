#!/usr/bin/env python3
"""Mock Gately STUN API for integration testing v2sub."""
import json, os, sys, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

STATE_FILE = sys.argv[1]
PORT = int(sys.argv[2])
TOKEN = sys.argv[3]


class H(BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):
        sys.stderr.write("mock: " + (fmt % args) + "\n")

    def _send(self, code, body, ctype="application/json"):
        data = body.encode() if isinstance(body, str) else body
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        if self.path != "/api/stun/rules":
            return self._send(404, json.dumps({"error": "not found"}))
        auth = self.headers.get("Authorization", "")
        if auth != "Bearer " + TOKEN:
            return self._send(401, json.dumps({"error": "invalid token"}))
        with open(STATE_FILE) as f:
            st = json.load(f)
        mode = st.get("mode", "ok")
        if mode == "403":
            return self._send(403, json.dumps({"error": "missing scope stun:read"}))
        if mode == "500":
            return self._send(500, json.dumps({"error": "boom"}))
        if mode == "badjson":
            return self._send(200, "[{not json")
        if mode == "slow":
            time.sleep(5)
        self._send(200, json.dumps(st["rules"]))


ThreadingHTTPServer(("127.0.0.1", PORT), H).serve_forever()
