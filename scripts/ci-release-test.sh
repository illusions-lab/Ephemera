#!/usr/bin/env bash
# Use only on a disposable runner.
set -euo pipefail
bundle=$(realpath "$1")
image=${2:-ubuntu}
work=$(mktemp -d)
cleanup() {
  status=$?
  if (( status != 0 )); then
    sudo journalctl -u ephemera -n 100 --no-pager || true
    cat "$work/server.log" 2>/dev/null || true
  fi
  sudo systemctl stop ephemera.service ephemera-ci-github.service 2>/dev/null || true
  if [[ -f "$work/hosts" ]]; then sudo cp "$work/hosts" /etc/hosts; fi
  sudo rm -rf -- "$work"
}
trap cleanup EXIT

arch=$(dpkg --print-architecture)
awk -v arch="$arch" -v image="$image" '
  /^  image: / { $0 = "  image: " image }
  /^  arch: / { $0 = "  arch: " arch }
  /^  scale_set_name: / { $0 = "  scale_set_name: ephemera-ubuntu-" arch }
  { print }
  /^  memory_mib:/ { print "  disk_gib: 16" }
' configs/ephemera.example.yaml > "$work/config.yaml"
disk=$(sudo env LIBGUESTFS_BACKEND=direct EPHEMERA_OFFLINE_BOOT_DEBUG=1 \
  "$bundle/ephemera" image prepare --config "$work/config.yaml" --image-cache "$work/image")
test -n "$disk"
sudo qemu-img info --output=json "$disk" | python3 -c \
  'import json, sys; assert json.load(sys.stdin)["virtual-size"] == 16 * 2**30'
guestfish_cmd=(sudo env LIBGUESTFS_BACKEND=direct guestfish --ro --format=qcow2 -a "$disk")
case "$image" in
  ubuntu) expected_release=24.04 ;;
  ubuntu-26.04) expected_release=26.04 ;;
  *) exit 1 ;;
esac
"${guestfish_cmd[@]}" -i cat /etc/os-release | grep -Fx "VERSION_ID=\"$expected_release\""
root_partition=$("${guestfish_cmd[@]}" run : inspect-os)
[[ "$root_partition" =~ ^/dev/sda[0-9]+$ ]]
root_size=$("${guestfish_cmd[@]}" run : blockdev-getsize64 "$root_partition")
[[ "$root_size" =~ ^[0-9]+$ ]]
printf 'Guest root partition %s has %s bytes\n' "$root_partition" "$root_size"
# Leave room for the Ubuntu boot, EFI and reserved partitions.
(( root_size >= 14 * 2**30 && root_size < 16 * 2**30 ))
openssl genrsa -traditional -out "$work/key.pem" 2048
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=github.com \
  -addext 'subjectAltName=DNS:github.com,DNS:api.github.com' \
  -keyout "$work/tls.key" -out "$work/tls.pem"
# The daemon uses a scoped CA bundle. Ordinary CI tools keep their normal trust.
cat /etc/ssl/certs/ca-certificates.crt "$work/tls.pem" > "$work/ca.pem"
chmod 0755 "$work"
chmod 0644 "$work/ca.pem"
sudo mkdir -p /etc/systemd/system/ephemera.service.d
printf '[Service]\nEnvironment=SSL_CERT_FILE=%s\n' "$work/ca.pem" |
  sudo tee /etc/systemd/system/ephemera.service.d/ci.conf >/dev/null
cp /etc/hosts "$work/hosts"
echo '127.0.0.1 github.com api.github.com' | sudo tee -a /etc/hosts >/dev/null
sudo systemd-run --unit=ephemera-ci-github --property="StandardError=append:$work/server.log" \
  python3 "$PWD/scripts/ci-github.py" "$work"
for _ in {1..20}; do
  if curl -s --cacert "$work/tls.pem" https://api.github.com/probe >/dev/null; then break; fi
  sleep 1
done
sudo install -d -m 0700 /var/lib/ephemera
sudo mv "$work/image" /var/lib/ephemera/image
sudo env "SSL_CERT_FILE=$work/ca.pem" bash "$bundle/install.sh" --bundle "$bundle" --non-interactive \
  --config "$work/config.yaml" --github-app-key "$work/key.pem"
systemctl is-active --quiet ephemera.service
test "$(systemctl show -p StatusText --value ephemera.service)" = Healthy
cache_dir="/var/lib/ephemera/image/$(basename "$(dirname "$disk")")"
sudo chown root:root "$cache_dir" "$cache_dir.lock"
sudo ephe image migrate-cache
sudo ephe image migrate-cache
test "$(sudo stat -c '%U' "$cache_dir.lock")" = ephemera
inode=$(sudo stat -c '%i' "$cache_dir/image.qcow2")
{ sudo ephe image prepare --config "$work/config.yaml"; } > "$work/prepare-first" &
first_prepare=$!
{ sudo ephe image prepare --config "$work/config.yaml"; } > "$work/prepare-second" &
second_prepare=$!
wait "$first_prepare"
wait "$second_prepare"
test "$(cat "$work/prepare-first")" = "$cache_dir/image.qcow2"
cmp "$work/prepare-first" "$work/prepare-second"
test "$(sudo stat -c '%i' "$cache_dir/image.qcow2")" = "$inode"
draft=/etc/ephemera/config.yaml
active=/etc/ephemera/active/config.yaml
apply=(sudo env "SSL_CERT_FILE=$work/ca.pem" ephe config apply --yes)
assert_config_state() {
  ephe status --json | python3 -c 'import json, sys
report = json.load(sys.stdin)
assert report["configuration"]["state"] == sys.argv[1], report
' "$1"
}
ephe ps -q | diff - /dev/null
assert_config_state applied
sudo sed -i 's/max_concurrent: 2/max_concurrent: 0/' "$draft"
service_pid=$(systemctl show -p MainPID --value ephemera.service)
if "${apply[@]}"; then
  echo 'invalid draft unexpectedly applied' >&2
  exit 1
fi
test "$(systemctl show -p MainPID --value ephemera.service)" = "$service_pid"
assert_config_state unknown
sudo sed -i 's/max_concurrent: 0/max_concurrent: 3/; s/^\([[:space:]]*\)scale_set_name:.*$/&\n\1labels: [verified-route]/' "$draft"
sudo ephe config validate --config "$draft"
sudo ephe service restart
grep -q 'max_concurrent: 2' "$active"
assert_config_state pending
"${apply[@]}"
grep -q 'max_concurrent: 3' "$active"
assert_config_state applied

# Fail candidate startup only. Rollback must restore a running service
# with the committed settings and keep the pending edit.
sudo sed -i 's/max_concurrent: 3/max_concurrent: 4/; s/verified-route/failed-candidate/' "$draft"
patches=$(grep -c 'PATCH .*runnerscalesets' "$work/server.log" || true)
sudo tee /etc/systemd/system/ephemera.service.d/fail-candidate.conf >/dev/null <<'UNIT'
[Service]
ExecStartPre=/bin/sh -c '! grep -q "max_concurrent: 4" /etc/ephemera/active/config.yaml'
UNIT
sudo systemctl daemon-reload
if "${apply[@]}"; then
  echo 'unhealthy candidate unexpectedly applied' >&2
  exit 1
fi
systemctl is-active --quiet ephemera.service
grep -q 'max_concurrent: 3' "$active"
grep -q 'max_concurrent: 4' "$draft"
test "$(grep -c 'PATCH .*runnerscalesets' "$work/server.log" || true)" = "$patches"
assert_config_state pending
sudo ephe service restart
systemctl is-active --quiet ephemera.service
test "$(systemctl show -p StatusText --value ephemera.service)" = Healthy
sudo ephe service stop
test "$(systemctl show -p ActiveState --value ephemera.service)" = inactive
