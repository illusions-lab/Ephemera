"""Drive the local setup pages against the disposable GitHub fixture."""

import html
import pathlib
import re
import sys
import urllib.parse
import urllib.request

address, directory = sys.argv[1:]
root = pathlib.Path(directory)
if not re.fullmatch(r"http://127\.0\.0\.1:\d+/setup/[0-9a-f]{64}", address):
    raise ValueError("Unexpected setup address")


def request(path="", data=None):
    with urllib.request.urlopen(address + path, data, timeout=10) as response:
        return response.read().decode()


page = request("/target", urllib.parse.urlencode({"scope": "fixture/ephemera"}).encode())
state = re.search(r"[?&]state=([0-9a-f]{64})", html.unescape(page))
assert state, "App creation page did not include a callback state"
page = request(f"/callback?code=fixture-code&state={state[1]}")
assert "/apps/ephemera-fixture/installations/new" in page, "Fixture App was not registered"

fault = root / "fail-installation"
fault.touch()
try:
    page = request("/verify", b"")
    assert "Confirm the installation and try again" in page, "Setup did not report installation retry"
    assert not (root / "configured" / "config.yaml").exists(), "Failed setup persisted a config"
finally:
    fault.unlink()
page = request("/verify", b"")
assert "GitHub App connected" in page, "Setup did not recover after the fixture became available"
