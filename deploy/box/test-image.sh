#!/usr/bin/env bash
# Boots a built FTW box image in a container and checks its first boot:
# FTW serves its setup page, ftw-box-net answers port 80, no SSH server
# runs, and nothing waits at the console. The radio, the box's own network
# and the Raspberry Pi's firmware need a real Pi; see docs/ftw-box.md.
#
#   sudo deploy/box/test-image.sh bin/box/ftw-box-<tag>-<date>.img.xz
#
# Runs as root on an arm64 Linux host with systemd-nspawn (systemd-container).
set -euo pipefail

image="${1:?usage: test-image.sh IMAGE.img.xz}"
work="${FTW_BOX_WORK:-/var/tmp/ftw-box-build}/test"
machine=ftw-box-test
[[ $EUID -eq 0 ]] || { echo "test-image: run as root" >&2; exit 1; }
command -v systemd-nspawn >/dev/null || { echo "test-image: install systemd-container" >&2; exit 1; }

loops=()
cleanup() {
  set +e
  machinectl terminate "$machine" >/dev/null 2>&1
  sleep 1
  mountpoint -q "$work/root" && umount -R "$work/root"
  for l in "${loops[@]}"; do losetup -d "$l"; done
  rm -f "$work/box.img"
}
trap cleanup EXIT

mkdir -p "$work/root"
xz -dc "$image" > "$work/box.img"
mapfile -t parts < <(partx -g -o START,SECTORS "$work/box.img")
read -r bs bn <<< "${parts[0]}"
read -r rs rn <<< "${parts[1]}"
boot="$(losetup -f --show -o $((bs * 512)) --sizelimit $((bn * 512)) "$work/box.img")"
loops+=("$boot")
root="$(losetup -f --show -o $((rs * 512)) --sizelimit $((rn * 512)) "$work/box.img")"
loops+=("$root")
mount "$root" "$work/root"
mount "$boot" "$work/root/boot/firmware"

# A label file, as provision.py writes it.
printf '{"id":"TEST","wifi_password":"test-pass-1234","country":"SE"}\n' > "$work/root/boot/firmware/ftw-box.json"

systemd-nspawn -q -D "$work/root" --boot --machine="$machine" --private-network \
  --bind="$work/root/boot/firmware:/boot/firmware" >"$work/console.log" 2>&1 &

fails=0
check() { # description command...
  if "${@:2}" >/dev/null 2>&1; then
    echo "ok    $1"
  else
    echo "FAIL  $1"
    fails=$((fails + 1))
  fi
}
in_box() { systemd-run -M "$machine" --wait --pipe --quiet "$@"; }

# First boot regenerates keys and runs cloud-init; FTW waits for the network.
for _ in $(seq 1 90); do
  in_box curl -fsS -o /dev/null http://127.0.0.1:8080/setup 2>/dev/null && break
  sleep 2
done

check "FTW serves its setup page on 8080" in_box curl -fsS -o /dev/null http://127.0.0.1:8080/setup
check "FTW is new: /api/health is 404" \
  in_box sh -c '[ "$(curl -s -o /dev/null -w %{http_code} http://127.0.0.1:8080/api/health)" = 404 ]'
check "port 80 sends ftw.local to FTW" \
  in_box sh -c 'curl -s -o /dev/null -w %{redirect_url} -H "Host: ftw.local" http://127.0.0.1/setup | grep -qx "http://ftw.local:8080/setup"'
check "ftw-box-net runs as ftw-net" \
  in_box sh -c '[ "$(ps -o user= -C ftw-box-net)" = ftw-net ]'
check "ftw-box-net read the label" in_box sh -c 'journalctl -u ftw-box-net -b | grep -q "box=FTW-TEST"'
check "ftw-box-net reads NetworkManager over D-Bus" \
  in_box sh -c 'sleep 6; ! journalctl -u ftw-box-net -b | grep -q -e "network state unavailable" -e "cannot reach NetworkManager"'
check "no SSH server is enabled" in_box sh -c '! systemctl is-enabled -q ssh.service && ! systemctl is-enabled -q ssh.socket'
check "nothing listens on port 22" in_box sh -c '! ss -Hltn "sport = :22" | grep -q .'
check "systemd-networkd stays off" in_box sh -c '! systemctl is-enabled -q systemd-networkd.service'
check "the console asks for no user" in_box sh -c '! systemctl is-active -q userconfig.service'
check "no account can log in" \
  in_box sh -c '! awk -F: '"'"'$2 !~ /^[!*]/ && $2 != "" {print}'"'"' /etc/shadow | grep -q .'
check "the host name is ftw" in_box sh -c '[ "$(hostname)" = ftw ]'
check "the forward firewall is loaded" in_box nft list table inet ftw_box
check "unattended-upgrades is on" in_box systemctl is-enabled -q unattended-upgrades.service
check "the box writes its log to the card" in_box sh -c '/bin/sh /usr/local/libexec/ftw-box-log && grep -q "== ftw-box-net" /boot/firmware/ftw-box-log.txt && systemctl is-enabled -q ftw-box-log.timer'
check "each box made its own SSH host keys" in_box sh -c 'ls /etc/ssh/ssh_host_ed25519_key'

echo
in_box journalctl -u ftw-box-net -b --no-pager -o cat | tail -5 || true
in_box systemctl --failed --no-legend --plain || true
if ((fails)); then
  echo "$fails check(s) failed. Console log: $work/console.log" >&2
  exit 1
fi
echo "All checks passed."
