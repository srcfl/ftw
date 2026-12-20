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
printf '{"id":"TEST","wifi_password":"test-pass-1234","country":"SE","claim":"TESTC0DE12"}\n' > "$work/root/boot/firmware/ftw-box.json"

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
# With a claim code on the label it starts at once, empty, to wait for its
# owner (ADR 0014).
for _ in $(seq 1 90); do
  in_box curl -fsS -o /dev/null http://127.0.0.1:8080/api/claim 2>/dev/null && break
  sleep 2
done

check "FTW reads the label as its own user" in_box runuser -u ftw -- cat /boot/firmware/ftw-box.json
check "FTW waits for its owner with the label's code" \
  in_box sh -c 'curl -fsS http://127.0.0.1:8080/api/claim | grep -q "\"fromLabel\":true"'
check "FTW is unclaimed: no house password" \
  in_box sh -c 'curl -fsS http://127.0.0.1:8080/api/claim | grep -qv "\"owner\""'
# The FTW app over Bluetooth: the container has no radio, so these are what
# the box needs to be found and to join the Wi-Fi a phone gives it.
check "FTW may use Bluetooth" in_box sh -c 'id -nG ftw | grep -qw bluetooth'
check "Bluetooth is on and starts with the box" \
  in_box sh -c 'systemctl is-enabled -q bluetooth.service && ! grep -qv "^0$" /var/lib/systemd/rfkill/*:bluetooth'
check "a phone that forgot the box may pair again" in_box grep -qx "JustWorksRepairing = always" /etc/bluetooth/main.conf
check "FTW may join a Wi-Fi network" \
  in_box sh -c 'runuser -u ftw -- nmcli -t -f PERMISSION,VALUE general permissions | grep -qx "org.freedesktop.NetworkManager.settings.modify.system:yes"'
check "FTW may not open a Wi-Fi network" \
  in_box sh -c '! runuser -u ftw -- nmcli -t -f PERMISSION,VALUE general permissions | grep -qx "org.freedesktop.NetworkManager.wifi.share.protected:yes"'
check "FTW tells ftw-box-net when a phone sets the box up" \
  in_box sh -c 'systemctl show -p Environment ftw.service | grep -q "FTW_SETUP_LOCK=/run/ftw/setup.lock" && [ "$(stat -c %U:%a /run/ftw)" = ftw:755 ]'
check "a box without a label waits for its owner too" \
  in_box sh -c '[ "$(stat -c %U:%a /var/lib/ftw/claim-link)" = ftw:600 ] && grep -qx on /var/lib/ftw/claim-link'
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
check "the card log counts starts and keeps the last one" \
  in_box sh -c 'echo "2026-01-01T00:00:00Z start an-earlier-start: network open at 20 s" >> /boot/firmware/ftw-box-starts.txt && rm -f /run/ftw-box-log.boot && /bin/sh /usr/local/libexec/ftw-box-log && /bin/sh /usr/local/libexec/ftw-box-log && [ -s /boot/firmware/ftw-box-log-previous.txt ] && [ "$(wc -l < /boot/firmware/ftw-box-starts.txt)" -eq 2 ] && tail -1 /boot/firmware/ftw-box-starts.txt | grep -q "network open at .* chip got new power"'
check "the card log can show the radio and the power supply" in_box sh -c 'command -v iw && command -v vcgencmd'
check "the card log shows a phone's join" \
  in_box sh -c 'grep -qx "== ftw-box-net, NetworkManager and wpa_supplicant" /boot/firmware/ftw-box-log.txt'
check "each box made its own SSH host keys" in_box sh -c 'ls /etc/ssh/ssh_host_ed25519_key'
# The container has no Wi-Fi chip, so the reset itself fails here; what
# counts is that ftw-box-net may start it, and nothing else.
check "Wi-Fi starts switched on" \
  in_box sh -c 'grep -qx WirelessEnabled=true /var/lib/NetworkManager/NetworkManager.state && grep -qx 0 /var/lib/systemd/rfkill/platform-fe300000.mmcnr:wlan'
check "ftw-box-net may reset the Wi-Fi chip" \
  in_box sh -c 'runuser -u ftw-net -- systemctl start ftw-box-wifi-reset.service 2>&1 | grep -q -i -e "access denied" -e "authentication" && exit 1; journalctl -u ftw-box-wifi-reset -b | grep -q "unloading the Wi-Fi driver"'
check "ftw-box-net may start no other unit" \
  in_box sh -c 'runuser -u ftw-net -- systemctl restart ftw.service 2>&1 | grep -q -i -e "access denied" -e "authentication"'
# The owner's last way back in: ftw-reset.txt on the card, then a start.
touch "$work/root/boot/firmware/ftw-reset.txt"
check "ftw-reset.txt starts the claim over and goes" \
  in_box sh -c 'systemctl start ftw-box-reset.service && [ ! -e /boot/firmware/ftw-reset.txt ] && grep -q "Every assistant" /boot/firmware/ftw-reset-done.txt'
check "the reset runs only when the card asks" in_box sh -c 'systemctl start ftw-box-reset.service && systemctl is-enabled -q ftw-box-reset.service'

echo
in_box journalctl -u ftw-box-net -b --no-pager -o cat | tail -5 || true
in_box systemctl --failed --no-legend --plain || true
if ((fails)); then
  echo "$fails check(s) failed. Console log: $work/console.log" >&2
  exit 1
fi
echo "All checks passed."
