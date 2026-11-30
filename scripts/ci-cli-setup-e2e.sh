#!/usr/bin/env bash
set -euo pipefail
work=$(mktemp -d)
fixture_unit=ephemera-cli-setup-e2e
cleanup() {
  status=$?
  if [[ -f "$work/hosts" ]]; then
    sudo systemctl stop "$fixture_unit" || true
    sudo cp "$work/hosts" /etc/hosts
  fi
  if (( status != 0 )) && [[ -f "$work/server.log" ]]; then
    cat "$work/server.log"
  fi
  rm -r "$work"
}
trap cleanup EXIT
go build -o "$work/ephe" ./cmd/ephemera

"$work/ephe" help > "$work/help"
grep -F 'image available' "$work/help"
"$work/ephe" image --help | grep -F 'available'
"$work/ephe" config validate --config configs/ephemera.example.yaml
if [[ "$(uname -s):$(uname -m)" == Linux:x86_64 ]]; then
  "$work/ephe" image available > "$work/images"
  grep -F 'ubuntu-24.04/amd64' "$work/images"
  grep -F 'ubuntu-26.04/amd64' "$work/images"
  if grep -F '/arm64' "$work/images"; then exit 1; fi
fi
if "$work/ephe" image prepare does-not-exist --image-cache "$work/cache" > "$work/error" 2>&1; then
  echo 'Unknown image was accepted' >&2
  exit 1
fi
grep -F 'unknown image' "$work/error"
test ! -e "$work/cache"

TERM=xterm-256color expect -f - "$work/ephe" "$work/setup" <<'EXPECT'
set timeout 15
spawn bash -c {stty rows 40 cols 120; exec "$1" setup --local-dir "$2"} bash [lindex $argv 0] [lindex $argv 1]
expect {
    -re {Observe only} { send -- "\003" }
    timeout { puts stderr "Setup prompt did not appear"; exit 1 }
    eof { puts stderr "Setup quit before displaying the prompt"; exit 1 }
}
expect {
    eof { exit [lindex [wait] 3] }
    timeout { puts stderr "Setup did not exit after cancellation"; exit 1 }
}
EXPECT
test ! -e "$work/setup/config.yaml"
test ! -e "$work/setup/credentials"

# GitHub is resolved to a local TLS fixture for this process on a disposable CI runner.
# The basic CLI and cancellation tests above also run on a developer machine.
if [[ "${1:-}" != --fixture ]]; then
  exit 0
fi
if [[ "${GITHUB_ACTIONS:-}" != true || "${RUNNER_ENVIRONMENT:-}" != github-hosted || "$(uname -s):$(uname -m)" != Linux:x86_64 ]]; then
  echo 'The TLS fixture requires a disposable GitHub-hosted Linux x86_64 runner' >&2
  exit 1
fi

openssl genrsa -traditional -out "$work/app-key.pem" 2048
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=github.com \
  -addext 'subjectAltName=DNS:github.com,DNS:api.github.com,DNS:www.cloudflare.com' \
  -keyout "$work/tls.key" -out "$work/tls.pem"
cp /etc/hosts "$work/hosts"
printf '%s\n' '127.0.0.1 github.com api.github.com www.cloudflare.com' | sudo tee -a /etc/hosts >/dev/null
export NO_PROXY="${NO_PROXY:+$NO_PROXY,}127.0.0.1,github.com,api.github.com,www.cloudflare.com"
export no_proxy="$NO_PROXY"
sudo systemd-run --unit="$fixture_unit" --property="StandardError=append:$work/server.log" \
  python3 "$PWD/scripts/ci-pools-github.py" "$work" 443
curl -fsS --retry 10 --retry-connrefused --retry-delay 1 --cacert "$work/tls.pem" https://api.github.com/fixture/health
export SSL_CERT_FILE="$work/tls.pem"
python3 scripts/ci-setup-dual.py "$work/ephe" "$work"
config="$work/configured/config.yaml"
key="$work/configured/credentials/github-app.pem"
"$work/ephe" config validate --config "$config"
"$work/ephe" github check --config "$config" --github-app-key "$key"
cmp "$work/app-key.pem" "$key"
cache="$work/inventory"
record="$cache/ubuntu-26.04-amd64-$(printf '%064x' 1)"
mkdir -p "$record"
printf 'fixture disk\n' > "$record/image.qcow2"
truncate -s 64M "$record/image.qcow2"
python3 - "$record" <<'PY'
import hashlib
import json
import pathlib
import sys

entry = pathlib.Path(sys.argv[1])
with (entry / "image.qcow2").open("rb") as disk:
    digest = hashlib.file_digest(disk, "sha256").hexdigest()
(entry / "manifest.json").write_text(json.dumps({"sha256": digest}) + "\n")
PY
"$work/ephe" image list --config "$config" --image-cache "$cache" --socket "$work/no-daemon.sock" > "$work/inventory.log"
grep -F 'Running image status is unavailable.' "$work/inventory.log"
grep -F 'Saved pool ubuntu-24.04-amd64' "$work/inventory.log"
grep -F "$record/image.qcow2" "$work/inventory.log" | awk '$2 < 64 { measured = 1 } END { exit !measured }'

draft="$work/draft.yaml"
cp "$config" "$draft"
"$work/ephe" image select ubuntu-26.04 --prepare-only --config "$draft"
python3 - "$draft" <<'PY'
import pathlib
import sys

import yaml

pools = yaml.safe_load(pathlib.Path(sys.argv[1]).read_text())["runner_pools"]
assert pools["ubuntu-26.04-amd64"]["prepare_only"], pools
assert not pools["ubuntu-24.04-amd64"].get("prepare_only"), pools
PY
test "$(curl -fsS --cacert "$work/tls.pem" https://api.github.com/fixture/patches)" = '[]'

python3 - "$config" <<'PY'
import pathlib
import sys

import yaml

saved = yaml.safe_load(pathlib.Path(sys.argv[1]).read_text())
assert "execute" not in saved["runner"] and "max_concurrent" not in saved["runner"], saved["runner"]
assert not {"image", "arch", "vcpus", "memory_mib", "disk_gib"}.intersection(saved["vm"]), saved["vm"]
pools = {pool["image"]: pool for pool in saved["runner_pools"].values()}
assert set(pools) == {"ubuntu", "ubuntu-26.04"}, pools
assert pools["ubuntu"]["max_concurrent"] == 1, pools["ubuntu"]
assert pools["ubuntu"]["vcpus"] == 3, pools["ubuntu"]
assert pools["ubuntu-26.04"]["max_concurrent"] == 2, pools["ubuntu-26.04"]
assert all(pool["arch"] == "amd64" and not pool.get("prepare_only") for pool in pools.values()), pools
assert len({pool["scale_set_name"] for pool in pools.values()}) == 2, pools
assert saved["github"]["scope_url"] == "https://github.com/fixture/ephemera", saved["github"]
PY

# Exercise the apply transaction's real routing commands without installing a service.
old="$work/old"
candidate="$work/candidate"
mkdir "$old" "$candidate"
for stage in "$old" "$candidate"; do
  cp "$key" "$stage/github-app.pem"
done
cp "$config" "$candidate/config.yaml"
read -r older newer < <(python3 - "$config" "$old/config.yaml" <<'PY'
import pathlib
import sys

import yaml

saved = yaml.safe_load(pathlib.Path(sys.argv[1]).read_text())
old_id = next(key for key, pool in saved["runner_pools"].items() if pool["image"] == "ubuntu")
old = saved["runner_pools"][old_id]
new = next(pool for pool in saved["runner_pools"].values() if pool["image"] == "ubuntu-26.04")
print(old["scale_set_name"], new["scale_set_name"])
saved["runner_pools"] = {old_id: old}
pathlib.Path(sys.argv[2]).write_text(yaml.safe_dump(saved))
PY
)
route() {
  sudo env SSL_CERT_FILE="$SSL_CERT_FILE" NO_PROXY="$NO_PROXY" "$work/ephe" config --apply-step "$@"
}
routes() {
  curl -fsS --cacert "$work/tls.pem" https://api.github.com/fixture/sets |
    python3 -c 'import json,sys
sets = json.load(sys.stdin)
for item in sets:
    if any(label["name"] == "ephemera-ubuntu-amd64" for label in item["labels"]):
        print(item["name"])'
}
route plan-routing "$old"
route apply-routing "$old"
test "$(routes)" = "$older"

route plan-routing "$candidate"
printf '%s\n' "$newer" > "$work/reject-patch"
if route apply-routing "$candidate" > "$work/rejected-apply" 2>&1; then
  echo 'Apply unexpectedly committed a rejected label update' >&2
  exit 1
fi
grep -F 'Fixture rejected the label update' "$work/rejected-apply"
rm "$work/reject-patch"
route restore-routing "$candidate"
test "$(routes)" = "$older"

route apply-routing "$candidate"
test "$(routes)" = "$newer"
curl -fsS --cacert "$work/tls.pem" https://api.github.com/fixture/sets |
  python3 -c 'import json,sys
sets = json.load(sys.stdin)
assert {item["name"] for item in sets} == set(sys.argv[1:]), sets
assert all(any(label["name"] == item["name"] for label in item["labels"]) for item in sets), sets' "$older" "$newer"
patches_before=$(curl -fsS --cacert "$work/tls.pem" https://api.github.com/fixture/patches)
python3 -c 'import json,sys
old, new = json.load(sys.stdin)[-2:]
assert old["name"] == sys.argv[1] and new["name"] == sys.argv[2], (old, new)
assert not any(label["name"] == "ephemera-ubuntu-amd64" for label in old["labels"]), old
assert any(label["name"] == "ephemera-ubuntu-amd64" for label in new["labels"]), new' "$older" "$newer" <<< "$patches_before"

curl -fsS --cacert "$work/tls.pem" -H 'Content-Type: application/json' \
  --data '{"name":"ephemera-ubuntu-amd64","runnerGroupId":1,"labels":[]}' \
  https://api.github.com/fixture/runnerscalesets >/dev/null
if route plan-routing "$candidate" > "$work/conflict" 2>&1; then
  echo 'External Scale Set collision unexpectedly passed routing validation' >&2
  exit 1
fi
grep -F 'existing Scale Set name' "$work/conflict"
test "$(routes)" = "$newer"
test "$(curl -fsS --cacert "$work/tls.pem" https://api.github.com/fixture/patches)" = "$patches_before"
