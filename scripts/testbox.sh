#!/usr/bin/env bash
# A test box: a Raspberry Pi, or another Linux computer, that runs this
# checkout of FTW as a new box and can be made new again as often as wanted.
# It is for trying first setup with a real phone, over Bluetooth, again and
# again.
#
#   scripts/testbox.sh <ssh-host> install   build this checkout and install it
#   scripts/testbox.sh <ssh-host> reset     factory reset: a new box again
#   scripts/testbox.sh <ssh-host> status    owner, Bluetooth, FTW Cloud
#   scripts/testbox.sh <ssh-host> logs      follow Core's log
#   scripts/testbox.sh <ssh-host> offline   take its Wi-Fi away for a while
#   scripts/testbox.sh <ssh-host> online    give it its Wi-Fi back now
#
# The same three, reset, offline and online, also go over Bluetooth, so a box
# with no network is still in reach: install puts ftw-testbox-ble on the box,
# which adds a service beside Core's, and scripts/testbox-ble.swift sends
# them from a Mac beside it (swift scripts/testbox-ble.swift reset).
#
# install builds the checkout as a release package and runs scripts/install.sh
# on the box against it, so the box is set up exactly as a published release
# sets one up: the ftw account, /opt/ftw, /var/lib/ftw and the ftw service. It
# starts empty and waits for its owner. An FTW that an earlier install of this
# script left is wiped first.
#
# reset is the factory reset. The box gets its Wi-Fi back if offline took it,
# asks FTW Cloud to forget its home, and then its owner, phones, settings,
# history and keys go, and every phone's Bluetooth bond. The release stays.
# Core starts as on a first start: a new box with a new name, found over
# Bluetooth by the app beside it. The phone then forgets the old home under
# About FTW -> Remove this phone.
#
# offline is for trying the app's Wi-Fi step: a new box with no network asks
# the phone for one. It disconnects the box's Wi-Fi, without forgetting the
# network, a moment after it answers, so this ssh session ends cleanly. The
# phone then shares its Wi-Fi from the app, or the box connects again by
# itself after ten minutes (TESTBOX_OFFLINE_MINUTES), or at its next
# restart. A box on a cable as well stays online; unplug it first.
#
# Both wipe every trace of a home, so they run only on a box this script
# installed: install leaves /etc/ftw-testbox, and without it they refuse. A
# computer that already runs an FTW of its own is never touched.
#
# The box talks to the real FTW Cloud, as any box does. Its claim code is
# masked in what this script prints; --show-claim shows it.
#
# Needs: ssh to the box as a user who may sudo without a password, Raspberry
# Pi OS or Debian (64-bit for a Pi), and on this computer Go, Python 3 and make.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
marker=/etc/ftw-testbox
stage=/tmp/ftw-testbox

# usage prints the comment at the top of this file.
usage() {
  awk 'NR > 1 && /^#/ { sub(/^# ?/, ""); print; next } NR > 1 { exit }' "${BASH_SOURCE[0]}"
}

die() {
  echo "testbox: $*" >&2
  exit 2
}

show_claim=no
words=()
for word in "$@"; do
  case "$word" in
    --show-claim) show_claim=yes ;;
    -h|--help) usage; exit 0 ;;
    *) words+=("$word") ;;
  esac
done
if (( ${#words[@]} != 2 )); then
  usage >&2
  exit 2
fi
host=${words[0]}
command=${words[1]}
[[ "$host" != -* ]] || die "the first word is the box's ssh host, not an option"

# A claim code is ten characters of Crockford base32, shown XXXXX-XXXXX.
mask() {
  if [[ "$show_claim" == yes ]]; then
    cat
  else
    sed -E 's/(^|[^0-9A-Za-z])[0-9A-HJKMNP-TV-Za-hjkmnp-tv-z]{5}-[0-9A-HJKMNP-TV-Za-hjkmnp-tv-z]{5}([^0-9A-Za-z]|$)/\1XXXXX-XXXXX\2/g'
  fi
}

# on_box runs a script on the box. The script comes on stdin and its
# arguments are words without spaces: tags, paths and numbers.
on_box() {
  ssh -o BatchMode=yes -o ConnectTimeout=10 "$host" bash -s -- "$@"
}

# What every command on the box starts with.
preamble='
set -euo pipefail
marker=/etc/ftw-testbox
api=http://127.0.0.1:8080
if ! sudo -n true 2>/dev/null; then
  echo "testbox: sudo asks for a password on this box; let this user sudo without one." >&2
  exit 2
fi
# field prints one field of a JSON answer from Core, or nothing.
field() {
  curl -fsS -m 4 "$api$1" 2>/dev/null |
    python3 -c "import json,sys
try:
    v = json.load(sys.stdin).get(sys.argv[1], \"\")
except Exception:
    v = \"\"
print(str(v).lower() if isinstance(v, bool) else v)" "$2" 2>/dev/null || true
}
# forget_cloud asks FTW Cloud to forget this home and waits for its receipt,
# so a box that is wiped leaves nothing behind at the service.
forget_cloud() {
  if ! curl -fsS -m 5 "$api/api/health" >/dev/null 2>&1; then
    echo "Core does not answer, so FTW Cloud was not asked to forget the home."
    return 0
  fi
  if [ "$(field /api/cloud link)" = off ]; then
    return 0
  fi
  if ! curl -fsS -m 5 -X DELETE "$api/api/cloud" >/dev/null 2>&1; then
    echo "Core would not end its FTW Cloud link; the home may stay at the service."
    return 0
  fi
  for _ in $(seq 1 30); do
    if [ "$(field /api/cloud link)" = off ]; then
      echo "FTW Cloud has forgotten the home."
      return 0
    fi
    sleep 1
  done
  echo "FTW Cloud did not confirm within 30 s; the home may stay at the service for now."
}
# online_now gives the box back the Wi-Fi offline took, and waits a little
# for it. A box that is online is left as it is.
online_now() {
  sudo systemctl stop ftw-testbox-online.timer ftw-testbox-online.service \
    ftw-testbox-offline.timer ftw-testbox-offline.service >/dev/null 2>&1 || true
  command -v nmcli >/dev/null 2>&1 || return 0
  dev=$(nmcli -t -f DEVICE,TYPE device | awk -F: '"'"'$2 == "wifi" { print $1; exit }'"'"')
  [ -n "$dev" ] || return 0
  if [ "$(nmcli -t -f GENERAL.STATE device show "$dev" | cut -d: -f2 | cut -d" " -f1)" != 100 ]; then
    sudo nmcli device connect "$dev" >/dev/null 2>&1 || true
  fi
  for _ in $(seq 1 20); do
    if [ "$(nmcli -t -f GENERAL.STATE device show "$dev" | cut -d: -f2 | cut -d" " -f1)" = 100 ]; then
      echo "The box is online on $dev."
      return 0
    fi
    sleep 1
  done
  echo "The box did not get its Wi-Fi back within 20 s."
}
# started waits for Core and says what it logged about Bluetooth setup.
started() {
  for _ in $(seq 1 45); do
    if curl -fsS -m 3 "$api/api/health" >/dev/null 2>&1; then
      break
    fi
    sleep 1
  done
  if ! curl -fsS -m 3 "$api/api/health" >/dev/null 2>&1; then
    echo "Core did not answer within 45 s: sudo journalctl -u ftw -n 80" >&2
    return 1
  fi
  sleep 3
  sudo journalctl -u ftw -o cat --since "-90s" --no-pager 2>/dev/null | grep -F "nearby:" | tail -2 || true
}
'

# What install checks on the box before anything is built or copied: an FTW
# this script did not install is left alone.
box_guard() {
  cat <<'REMOTE'
installed=no
for path in /opt/ftw /var/lib/ftw /etc/systemd/system/ftw.service /usr/local/bin/ftw; do
  if sudo test -e "$path"; then installed=yes; fi
done
if [ "$installed" = yes ] && ! sudo test -e "$marker"; then
  echo "testbox: this computer has an FTW that this script did not install. It is left as it is." >&2
  echo "testbox: a test box is a computer with no FTW of its own; see docs/native-beta.md to remove one by hand." >&2
  exit 2
fi
REMOTE
}

# What install does on the box. $1 is the tag and $2 the commit.
box_install() {
  box_guard
  cat <<'REMOTE'
tag=$1
commit=${2:-unknown}
stage=/tmp/ftw-testbox

# Bluetooth, which a new box says it is here with.
if ! command -v bluetoothctl >/dev/null 2>&1; then
  echo "Installing BlueZ."
  sudo apt-get update -qq
  sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq bluez >/dev/null
fi
# Raspberry Pi OS ships Bluetooth switched off in rfkill. rfkill lives in
# /usr/sbin, which is on root's path and not on this user's.
sudo rfkill unblock bluetooth 2>/dev/null || true
sudo systemctl enable --now bluetooth.service >/dev/null 2>&1 ||
  echo "The bluetooth service did not start; the box will not be findable over Bluetooth."

if [ "$installed" = yes ]; then
  echo "Removing the test box's earlier FTW."
  online_now >/dev/null
  forget_cloud
  sudo systemctl disable --now ftw.service >/dev/null 2>&1 || true
  sudo rm -rf /opt/ftw /var/lib/ftw /usr/local/bin/ftw /etc/ftw-native-install.pending \
    /etc/systemd/system/ftw.service /etc/systemd/system/forty-two-watts.service
  sudo systemctl daemon-reload
  if id ftw >/dev/null 2>&1; then sudo userdel ftw; fi
fi
printf 'Installed by scripts/testbox.sh, which may wipe this FTW.\n%s from %s\n' "$tag" "$commit" |
  sudo tee "$marker" >/dev/null

# The release comes from the box's own disk, served as GitHub serves one.
port=18142
python3 -m http.server "$port" --bind 127.0.0.1 --directory "$stage" >/dev/null 2>&1 &
server=$!
trap 'kill "$server" 2>/dev/null || true' EXIT
for _ in $(seq 1 20); do
  if curl -fsS -m 2 "http://127.0.0.1:$port/install.sh" >/dev/null 2>&1; then break; fi
  sleep 0.5
done
FTW_RELEASE_MIRROR="http://127.0.0.1:$port" bash "$stage/install.sh" --fresh-host --tag "$tag" </dev/null
kill "$server" 2>/dev/null || true
trap - EXIT

# A box in a home is on the air over Bluetooth for a minute and a half after
# it starts, and while a phone is there. A test box stays on the air: the
# people and agents who test against it reach it at any hour.
sudo install -d -m 0755 /etc/systemd/system/ftw.service.d
sudo tee /etc/systemd/system/ftw.service.d/testbox.conf >/dev/null <<'UNIT'
# scripts/testbox.sh installed this: Bluetooth setup stays on the air.
[Service]
Environment=FTW_NEARBY_ALWAYS_ON=1
UNIT
sudo systemctl daemon-reload
sudo systemctl restart ftw.service

# reset, offline and online over Bluetooth too, so the box is in reach with
# no network. Root runs them; they are the scripts this checkout runs over ssh.
sudo systemctl disable --now ftw-testbox-ble.service >/dev/null 2>&1 || true
sudo install -d -m 0755 /usr/local/lib/ftw-testbox
sudo install -m 0755 "$stage/ble/ftw-testbox-ble" /usr/local/lib/ftw-testbox/ftw-testbox-ble
for script in reset offline online; do
  sudo install -m 0700 "$stage/ble/$script.sh" "/usr/local/lib/ftw-testbox/$script.sh"
done
sudo tee /etc/systemd/system/ftw-testbox-ble.service >/dev/null <<'UNIT'
[Unit]
Description=FTW test box over Bluetooth (reset, offline, online); scripts/testbox.sh installed it
After=bluetooth.service
Wants=bluetooth.service
ConditionPathExists=/etc/ftw-testbox

[Service]
ExecStart=/usr/local/lib/ftw-testbox/ftw-testbox-ble
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
UNIT
# What went over Bluetooth, kept for looking at after a try that went wrong:
# btmon -r /var/tmp/ftw-testbox.btsnoop. A reset starts the trace afresh.
sudo tee /etc/systemd/system/ftw-testbox-btmon.service >/dev/null <<'UNIT'
[Unit]
Description=FTW test box: a trace of its Bluetooth traffic; scripts/testbox.sh installed it
After=bluetooth.service
ConditionPathExists=/etc/ftw-testbox

[Service]
ExecStartPre=-/bin/mv -f /var/tmp/ftw-testbox.btsnoop /var/tmp/ftw-testbox.btsnoop.1
ExecStart=/usr/bin/btmon -w /var/tmp/ftw-testbox.btsnoop
StandardOutput=null
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
UNIT
sudo systemctl daemon-reload
sudo systemctl enable ftw-testbox-btmon.service >/dev/null 2>&1 || true
sudo systemctl restart ftw-testbox-btmon.service >/dev/null 2>&1 || echo "btmon did not start; no Bluetooth trace is kept."
if sudo systemctl enable --now ftw-testbox-ble.service >/dev/null 2>&1; then
  echo "Reset, offline and online go over Bluetooth too: swift scripts/testbox-ble.swift reset"
else
  echo "ftw-testbox-ble did not start: sudo journalctl -u ftw-testbox-ble"
fi
rm -rf "$stage"
if ! id -nG ftw | tr ' ' '\n' | grep -qx bluetooth; then
  echo "The ftw account is not in the bluetooth group; the box will not be findable over Bluetooth."
fi
echo
started
REMOTE
}

# What online does on the box: the Wi-Fi offline took comes back now.
box_online() {
  cat <<'REMOTE'
if ! sudo test -e "$marker"; then
  echo "testbox: this is not a test box ($marker is missing); its network is left alone." >&2
  exit 2
fi
online_now
REMOTE
}

# What reset does on the box.
box_reset() {
  cat <<'REMOTE'
if ! sudo test -e "$marker"; then
  echo "testbox: this is not a test box ($marker is missing). A factory reset wipes a home; it is refused here." >&2
  exit 2
fi
if ! sudo test -d /var/lib/ftw || ! sudo test -x /opt/ftw/ftw-launcher; then
  echo "testbox: no FTW is installed here; run install first." >&2
  exit 2
fi
# FTW Cloud is told to forget the home, so the box needs its network back.
online_now
forget_cloud
# The answer to "Set up with your assistant?" is the installer's, not the
# home's: it stays, so the box starts as it did after its install.
answer=$(sudo cat /var/lib/ftw/claim-link 2>/dev/null || echo on)
sudo systemctl stop ftw.service
sudo find /var/lib/ftw -mindepth 1 -delete
printf '%s\n' "$answer" > /tmp/ftw-testbox-claim-link
sudo install -m 0600 -o ftw -g ftw /tmp/ftw-testbox-claim-link /var/lib/ftw/claim-link
rm -f /tmp/ftw-testbox-claim-link
sudo sync
# No phone stays paired over Bluetooth: each pairs anew, as with a new box.
for device in $(bluetoothctl devices Bonded 2>/dev/null | cut -d" " -f2); do
  bluetoothctl remove "$device" >/dev/null 2>&1 || true
done
# The Bluetooth trace starts afresh with the new box; the last one stays as .1.
sudo systemctl restart ftw-testbox-btmon.service >/dev/null 2>&1 || true
sudo systemctl start ftw.service
echo "Factory reset done: the box is new."
started
REMOTE
}

# What offline does on the box: $1 is the minutes until it connects again.
box_offline() {
  cat <<'REMOTE'
if ! sudo test -e "$marker"; then
  echo "testbox: this is not a test box ($marker is missing); its network is left alone." >&2
  exit 2
fi
command -v nmcli >/dev/null 2>&1 || { echo "testbox: no NetworkManager here." >&2; exit 2; }
dev=$(nmcli -t -f DEVICE,TYPE device | awk -F: '$2 == "wifi" { print $1; exit }')
[ -n "$dev" ] || { echo "testbox: this box has no Wi-Fi." >&2; exit 2; }
if nmcli -t -f TYPE,STATE device | grep -qx 'ethernet:connected'; then
  echo "testbox: the box is on a cable too and stays online; unplug it to see the Wi-Fi step." >&2
fi
minutes=$1
# The way back first: NetworkManager connects the Wi-Fi again by itself.
sudo systemctl stop ftw-testbox-online.timer ftw-testbox-online.service >/dev/null 2>&1 || true
sudo systemd-run --quiet --unit=ftw-testbox-online --collect --on-active="${minutes}m" nmcli device connect "$dev"
# Then away, once this session has had its answer.
sudo systemctl stop ftw-testbox-offline.timer ftw-testbox-offline.service >/dev/null 2>&1 || true
sudo systemd-run --quiet --unit=ftw-testbox-offline --collect --on-active=3s nmcli device disconnect "$dev"
echo "In a few seconds the box's Wi-Fi ($dev) disconnects, and this ssh with it."
echo "Share the phone's Wi-Fi from the app; otherwise the box connects again by itself in $minutes minutes, or at its next restart."
REMOTE
}

# What status asks the box.
box_status() {
  cat <<'REMOTE'
if sudo test -e "$marker"; then
  echo "Test box: $(sudo sed -n 2p "$marker")"
else
  echo "Not a test box: $marker is missing."
fi
echo "Service: ftw $(systemctl is-active ftw.service 2>/dev/null || true), bluetooth $(systemctl is-active bluetooth.service 2>/dev/null || true)"
if ! curl -fsS -m 3 "$api/api/health" >/dev/null 2>&1; then
  echo "Core does not answer on $api."
  exit 0
fi
owner=$(field /api/claim owner)
echo "Owner: ${owner:-none, the box is new}"
echo "Phones paired: $(field /api/app-link/status paired_devices)"
echo "FTW Cloud: link $(field /api/cloud link), connected $(field /api/cloud connected), terms accepted $(field /api/cloud cloudTermsAccepted)"
if id ftw >/dev/null 2>&1; then
  if id -nG ftw | tr ' ' '\n' | grep -qx bluetooth; then
    echo "Bluetooth: the ftw account may use it"
  else
    echo "Bluetooth: the ftw account is NOT in the bluetooth group"
  fi
fi
# Without its daemon bluetoothctl waits for good; five seconds is enough.
if command -v bluetoothctl >/dev/null 2>&1 && [ "$(systemctl is-active bluetooth.service 2>/dev/null)" = active ]; then
  timeout 5 bluetoothctl show 2>/dev/null | grep -E "Powered|ActiveInstances" | sed 's/^[[:space:]]*/  /' || true
fi
echo "Bluetooth setup, as Core last said:"
sudo journalctl -u ftw -o cat --no-pager -n 4000 2>/dev/null | grep -F "nearby:" | tail -3 | sed 's/^/  /' || true
REMOTE
}

case "$command" in
  install)
    command -v go >/dev/null || die "Go is not installed on this computer"
    arch=$(ssh -o BatchMode=yes -o ConnectTimeout=10 "$host" uname -m) || die "could not reach $host over ssh"
    case "$arch" in
      aarch64) arch=arm64 ;;
      x86_64) arch=amd64 ;;
      *) die "the box is $arch; FTW runs on 64-bit ARM and x86 (for a Pi: Raspberry Pi OS 64-bit)" ;;
    esac
    version=$(sed -n 's/^  "version": "\(.*\)",$/\1/p' "$root/package.json")
    [[ -n "$version" ]] || die "could not read the version from package.json"
    { printf '%s\n' "$preamble"; box_guard; } | on_box
    # A beta of the version this checkout builds toward, with a number no
    # published beta has.
    tag="v${version}-beta.999"
    commit=$(git -C "$root" rev-parse --short HEAD 2>/dev/null || echo unknown)
    if [[ -n "$(git -C "$root" status --porcelain 2>/dev/null)" ]]; then
      commit="$commit+changes"
    fi

    build=$(mktemp -d)
    trap 'rm -rf "$build"' EXIT
    echo "Building $tag for linux/$arch from $commit."
    make -C "$root" --no-print-directory drivers-present
    VERSION="$tag" bash "$root/scripts/build-core.sh" linux "$arch" "$build/bin"
    VERSION="$tag" python3 "$root/scripts/package-linux.py" "$arch" --binaries "$build/bin" --output "$build/out" >/dev/null
    archive="ftw-linux-${arch}.tar.gz"

    echo "Copying it to $host."
    on_box "$tag" <<'REMOTE'
set -euo pipefail
rm -rf /tmp/ftw-testbox
mkdir -p "/tmp/ftw-testbox/download/$1"
REMOTE
    scp -q -o BatchMode=yes "$build/out/$archive" "$build/out/$archive.sha256" "$host:$stage/download/$tag/"
    scp -q -o BatchMode=yes "$root/scripts/install.sh" "$host:$stage/install.sh"
    # The Bluetooth way to reset, offline and online, with the very scripts
    # those commands run over ssh.
    mkdir -p "$build/ble"
    (cd "$root/go" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o "$build/ble/ftw-testbox-ble" ./cmd/ftw-testbox-ble)
    { printf '%s\n' "$preamble"; box_reset; } > "$build/ble/reset.sh"
    { printf '%s\n' "$preamble"; box_offline; } > "$build/ble/offline.sh"
    { printf '%s\n' "$preamble"; box_online; } > "$build/ble/online.sh"
    scp -q -o BatchMode=yes -r "$build/ble" "$host:$stage/ble"

    { printf '%s\n' "$preamble"; box_install; } | on_box "$tag" "$commit" 2>&1 | mask
    ;;

  reset)
    { printf '%s\n' "$preamble"; box_reset; } | on_box 2>&1 | mask
    ;;

  status)
    { printf '%s\n' "$preamble"; box_status; } | on_box 2>&1 | mask
    ;;

  logs)
    exec ssh -t "$host" sudo journalctl -u ftw -f -o cat -n 40
    ;;

  online)
    { printf '%s\n' "$preamble"; box_online; } | on_box
    ;;

  offline)
    minutes=${TESTBOX_OFFLINE_MINUTES:-10}
    [[ "$minutes" =~ ^[1-9][0-9]*$ ]] || die "TESTBOX_OFFLINE_MINUTES is a whole number of minutes"
    { printf '%s\n' "$preamble"; box_offline; } | on_box "$minutes"
    ;;

  *)
    usage >&2
    exit 2
    ;;
esac
