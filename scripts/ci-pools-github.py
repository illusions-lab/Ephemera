"""Loopback GitHub fixture for the independent CLI & Setup E2E workflow."""

import base64
import json
import pathlib
import re
import ssl
import sys
import threading
import time
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlsplit

root = pathlib.Path(sys.argv[1])
sets = {}
patches = []
lock = threading.Lock()


def encoded(value):
    return base64.urlsafe_b64encode(json.dumps(value).encode()).decode().rstrip("=")


class Handler(BaseHTTPRequestHandler):
    def reply(self, status, value=None):
        payload = json.dumps(value).encode() if value is not None else b""
        self.send_response(status)
        if status != 204:
            self.send_header("Content-Length", str(len(payload)))
        if value is not None:
            self.send_header("Content-Type", "application/json")
        self.end_headers()
        if payload:
            self.wfile.write(payload)

    def read_json(self):
        return json.loads(self.rfile.read(int(self.headers.get("Content-Length", "0"))) or b"{}")

    def do_POST(self):
        path = urlsplit(self.path).path.rstrip("/")
        data = self.read_json()
        if path == "/app-manifests/fixture-code/conversions":
            return self.reply(200, {
                "id": 123, "slug": "ephemera-fixture", "pem": (root / "app-key.pem").read_text(),
            })
        if path.endswith(("/access_tokens", "/registration-token")):
            return self.reply(201, {"token": "fixture", "expires_at": "2099-01-01T00:00:00Z"})
        if path == "/actions/runner-registration":
            token = encoded({"alg": "RS256"}) + "." + encoded({"exp": int(time.time()) + 3600}) + ".eA"
            return self.reply(200, {"url": "https://api.github.com", "token": token})
        if path.endswith("/runnerscalesets"):
            with lock:
                if any(
                    item["name"].casefold() == data["name"].casefold()
                    and item["runnerGroupId"] == data["runnerGroupId"]
                    for item in sets.values()
                ):
                    return self.reply(409, {"message": "Scale Set name is already in use"})
                set_id = max(sets, default=0) + 1
                sets[set_id] = {**data, "id": set_id}
                return self.reply(200, sets[set_id])
        session = re.search(r"/runnerscalesets/([0-9]+)/sessions$", path)
        if session:
            set_id = int(session.group(1))
            with lock:
                if set_id not in sets:
                    return self.reply(404)
            return self.reply(200, {
                "sessionId": str(uuid.uuid4()),
                "statistics": {},
                "messageQueueUrl": f"https://api.github.com/queue/{set_id}",
                "messageQueueAccessToken": "fixture",
            })
        self.reply(404)

    def do_GET(self):
        url = urlsplit(self.path)
        path = url.path.rstrip("/")
        if path == "/fixture/health":
            return self.reply(200, {"ready": True})
        if path == "/cdn-cgi/trace":
            payload = b"ip=192.0.2.1\n"
            self.send_response(200)
            self.send_header("Content-Type", "text/plain")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)
            return
        if path == "/fixture/sets":
            with lock:
                return self.reply(200, list(sets.values()))
        if path == "/fixture/patches":
            with lock:
                return self.reply(200, patches)
        if path.startswith(("/orgs/", "/repos/")) and path.endswith("/installation"):
            if (root / "fail-installation").exists():
                return self.reply(404, {"message": "Fixture installation isn't active yet"})
            return self.reply(200, {
                "id": 456,
                "permissions": {"administration": "write", "organization_self_hosted_runners": "write"},
            })
        if path.endswith("/runnerscalesets"):
            query = parse_qs(url.query)
            name = query.get("name", [""])[0].casefold()
            group = query.get("runnerGroupId", [""])[0]
            with lock:
                matches = [
                    item for item in sets.values()
                    if (not name or item["name"].casefold() == name)
                    and (not group or str(item["runnerGroupId"]) == group)
                ]
                return self.reply(200, {"count": len(matches), "value": matches})
        set_match = re.search(r"/runnerscalesets/([0-9]+)$", path)
        if set_match:
            with lock:
                item = sets.get(int(set_match.group(1)))
                return self.reply(200, item) if item else self.reply(404)
        if path.startswith("/queue/"):
            time.sleep(0.1)
            return self.reply(202)
        self.reply(404)

    def do_PATCH(self):
        path = urlsplit(self.path).path.rstrip("/")
        match = re.search(r"/runnerscalesets/([0-9]+)$", path)
        if not match:
            return self.reply(404)
        data = self.read_json()
        set_id = int(match.group(1))
        with lock:
            item = sets.get(set_id)
            if not item:
                return self.reply(404)
            fault = root / "reject-patch"
            if fault.is_file() and item["name"] == fault.read_text().strip():
                return self.reply(403, {"message": "Fixture rejected the label update"})
            patches.append({"name": item["name"], "labels": data["labels"]})
            item["labels"] = data["labels"]
            return self.reply(200, item)

    def do_DELETE(self):
        if re.search(r"/runnerscalesets/[0-9]+/sessions/[^/]+$", urlsplit(self.path).path):
            return self.reply(204)
        self.reply(405)


if __name__ == "__main__":
    server = ThreadingHTTPServer(("127.0.0.1", int(sys.argv[2])), Handler)
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    tls.load_cert_chain(root / "tls.pem", root / "tls.key")
    server.socket = tls.wrap_socket(server.socket, server_side=True)
    server.serve_forever()
