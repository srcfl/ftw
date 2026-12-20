#!/usr/bin/env bash
# Builds the FTW box image: Raspberry Pi OS Lite (64-bit) with FTW installed
# the way scripts/install.sh installs it, so the FTW app finds it over
# Bluetooth, and ftw-box-net for a first connection without the app. See
# docs/ftw-box.md.
#
#   sudo deploy/box/build-image.sh --tag v0.175.0-beta.1 --box-net PATH
#
# Runs as root on Linux with losetup, mount, chroot, parted, resize2fs, curl
# and xz. An arm64 host runs the image's programs directly, for example an
# OrbStack machine on an Apple Silicon Mac. `make box-image` does both steps
# there.
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: build-image.sh --tag v0.X.Y[-beta.N] --box-net PATH [--archive DIR] [--out DIR] [--work DIR]

  --tag      FTW release to install, as published on GitHub.
  --archive  A folder with ftw-linux-arm64.tar.gz and its .sha256, built with
             VERSION=<tag> make release-linux-arm64, instead of downloading
             the tag. For testing a build before it is published.
  --box-net  ftw-box-net built for linux/arm64 (make box-net).
  --out      Where the .img.xz and its .sha256 go. Default: ./out
  --work     Scratch space on a Linux file system. Default: /var/tmp/ftw-box-build
EOF
}

die() {
  echo "build-image: $*" >&2
  exit 1
}

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
tag="" box_net="" archive_dir="" out="$PWD/out" work=/var/tmp/ftw-box-build
while (($#)); do
  case "$1" in
    --tag) tag="${2:-}"; shift 2 ;;
    --box-net) box_net="${2:-}"; shift 2 ;;
    --archive) archive_dir="${2:-}"; shift 2 ;;
    --out) out="${2:-}"; shift 2 ;;
    --work) work="${2:-}"; shift 2 ;;
    -h | --help) usage; exit 0 ;;
    *) usage >&2; exit 2 ;;
  esac
done

[[ "$tag" =~ ^v0\.([1-9][0-9]*)\.(0|[1-9][0-9]*)(-beta\.[1-9][0-9]*)?$ ]] ||
  die "--tag must name a native release such as v0.175.0-beta.1"
[[ -f "$box_net" ]] || die "--box-net must name ftw-box-net built for linux/arm64"
# ELF machine 0xb7 is aarch64.
[[ "$(od -An -tx1 -j18 -N2 "$box_net" | tr -d ' \n')" == b700 ]] || die "$box_net is not a linux/arm64 program"
[[ $EUID -eq 0 ]] || die "run as root: it mounts the image"
if [[ "$(uname -m)" != aarch64 && ! -e /proc/sys/fs/binfmt_misc/qemu-aarch64 ]]; then
  die "this host cannot run arm64 programs; use an arm64 host or install qemu-user-static"
fi
for tool in curl xz parted partx losetup resize2fs e2fsck chroot sha256sum fstrim; do
  command -v "$tool" >/dev/null || die "missing $tool"
done

# shellcheck source=base-image.env
source "$here/base-image.env"
mkdir -p "$work" "$out"
out="$(cd "$out" && pwd)"
mnt="$work/mnt"
img="$work/ftw-box.img"
loops=()

cleanup() {
  set +e
  if mountpoint -q "$mnt"; then
    umount -R "$mnt"
  fi
  for l in "${loops[@]}"; do losetup -d "$l"; done
}
trap cleanup EXIT

fetch_checked() { # url sha256 file
  if [[ -f "$3" ]] && echo "$2  $3" | sha256sum -c --quiet - 2>/dev/null; then
    return
  fi
  curl -fsSL --proto '=https' --proto-redir '=https' --retry 3 -o "$3.part" "$1"
  echo "$2  $3.part" | sha256sum -c --quiet - || die "checksum mismatch for $1"
  mv "$3.part" "$3"
}

echo "Base image: $(basename "$BASE_URL")"
base="$work/$(basename "$BASE_URL")"
fetch_checked "$BASE_URL" "$BASE_SHA256" "$base"

# The FTW release, checked as install.sh checks it.
archive="ftw-linux-arm64.tar.gz"
rel="$work/release-$tag"
mkdir -p "$rel"
url="https://github.com/srcfl/ftw/releases/download/$tag"
if [[ -n "$archive_dir" ]]; then
  echo "FTW build: $tag from $archive_dir (not a published release)"
  rm -rf "$rel" && mkdir -p "$rel"
  cp "$archive_dir/$archive" "$archive_dir/$archive.sha256" "$rel/"
else
  echo "FTW release: $tag"
  curl -fsSL --proto '=https' --proto-redir '=https' --retry 3 -o "$rel/$archive.sha256" "$url/$archive.sha256"
fi
checksum="$(cat "$rel/$archive.sha256")"
expected="${checksum:0:64}"
[[ "$expected" =~ ^[0-9a-f]{64}$ && "${checksum:64:2}" == "  " && "${checksum:66}" == "$archive" ]] ||
  die "the release checksum does not name $archive"
if [[ -n "$archive_dir" ]]; then
  echo "$expected  $rel/$archive" | sha256sum -c --quiet - || die "$archive does not match its .sha256"
else
  fetch_checked "$url/$archive" "$expected" "$rel/$archive"
fi

echo "Unpacking the base image."
xz -dc "$base" > "$img"
# Room for FTW. Raspberry Pi OS grows the root file system to the whole card
# on first boot.
truncate -s +1G "$img"
parted -s "$img" resizepart 2 100%
mapfile -t parts < <(partx -g -o START,SECTORS "$img")
((${#parts[@]} == 2)) || die "expected two partitions in the base image"
read -r boot_start boot_sectors <<< "${parts[0]}"
read -r root_start root_sectors <<< "${parts[1]}"
boot_loop="$(losetup -f --show -o $((boot_start * 512)) --sizelimit $((boot_sectors * 512)) "$img")"
loops+=("$boot_loop")
root_loop="$(losetup -f --show -o $((root_start * 512)) --sizelimit $((root_sectors * 512)) "$img")"
loops+=("$root_loop")
e2fsck -pf "$root_loop" >/dev/null
resize2fs "$root_loop" >/dev/null

mkdir -p "$mnt"
mount "$root_loop" "$mnt"
mount "$boot_loop" "$mnt/boot/firmware"
for d in proc sys dev dev/pts; do mount --bind "/$d" "$mnt/$d"; done

# Leave the image as Raspberry Pi built it, except for what follows.
cp -p "$mnt/etc/machine-id" "$work/machine-id"
had_resolv=no
if [[ -e "$mnt/etc/resolv.conf" || -L "$mnt/etc/resolv.conf" ]]; then
  mv "$mnt/etc/resolv.conf" "$mnt/etc/resolv.conf.ftw-build"
  had_resolv=yes
fi
cp -L /etc/resolv.conf "$mnt/etc/resolv.conf"
printf '#!/bin/sh\nexit 101\n' > "$mnt/usr/sbin/policy-rc.d"
chmod 0755 "$mnt/usr/sbin/policy-rc.d"

in_image() {
  chroot "$mnt" /usr/bin/env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin \
    DEBIAN_FRONTEND=noninteractive LC_ALL=C "$@"
}

echo "Adding unattended-upgrades."
in_image apt-get -qq update
in_image apt-get -y -qq install --no-install-recommends unattended-upgrades >/dev/null
in_image apt-get -qq clean

echo "Installing FTW $tag."
# The same steps as scripts/install.sh: the launcher checks every entry,
# the version, the architecture and the state schema before it makes the
# release visible. Keep the two in step.
stage="$work/stage"
rm -rf "$stage" && mkdir -p "$stage"
tar -xOf "$rel/$archive" ftw-launcher > "$work/ftw-launcher"
chmod 0755 "$work/ftw-launcher"
"$work/ftw-launcher" -root "$stage" install "$tag" "$rel/$archive" "$rel/$archive.sha256"
"$work/ftw-launcher" -root "$stage" init "$tag"
"$work/ftw-launcher" -root "$stage" status >/dev/null
in_image useradd --system --user-group --home-dir /var/lib/ftw --no-create-home ftw
# The app beside a new box finds it over Bluetooth, and gives it the home's
# Wi-Fi. The polkit rule for that, 50-ftw-wifi.rules, is in rootfs.
in_image usermod -a -G bluetooth ftw
bluez_conf="$mnt/etc/bluetooth/main.conf"
sed -i -E 's/^[#[:space:]]*JustWorksRepairing[[:space:]]*=.*/JustWorksRepairing = always/' "$bluez_conf"
grep -qx 'JustWorksRepairing = always' "$bluez_conf" ||
  die "the base image's $(basename "$bluez_conf") has no JustWorksRepairing; a phone that forgot the box could not pair again"
# A new box waits for its owner from its first start, with or without a
# label: the answer install.sh would have asked for.
in_image install -d -m 0700 -o ftw -g ftw /var/lib/ftw
echo on > "$mnt/var/lib/ftw/claim-link"
in_image chown ftw:ftw /var/lib/ftw/claim-link
in_image chmod 0600 /var/lib/ftw/claim-link
install -d -m 0755 "$mnt/opt/ftw"
cp -a "$stage/." "$mnt/opt/ftw/"
install -m 0755 "$work/ftw-launcher" "$mnt/opt/ftw/ftw-launcher"
in_image chown -R ftw:ftw /opt/ftw
in_image /opt/ftw/ftw-launcher -root /opt/ftw status >/dev/null
if [[ -f "$stage/releases/$tag/ftw-cli" ]]; then
  install -m 0755 -o root -g root "$stage/releases/$tag/ftw-cli" "$mnt/usr/local/bin/ftw"
fi
install -m 0644 "$stage/releases/$tag/deploy/ftw-native.service" "$mnt/etc/systemd/system/ftw.service"
in_image systemctl enable ftw.service

echo "Installing ftw-box-net."
install -D -m 0755 -o root -g root "$box_net" "$mnt/usr/local/libexec/ftw-box-net"
in_image useradd --system --user-group --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin ftw-net
(cd "$here/rootfs" && find . -type f ! -name '._*' ! -name .DS_Store) | while read -r f; do
  install -D -m 0644 -o root -g root "$here/rootfs/$f" "$mnt/${f#./}"
done
in_image systemctl enable ftw-box-net.service ftw-box-firewall.service ftw-box-log.timer ftw-box-reset.service

# cloud-init applies Raspberry Pi Imager's settings on first boot and costs
# time on every boot. The box takes its settings from its own page.
touch "$mnt/etc/cloud/cloud-init.disabled"

echo "Naming the box ftw and setting the Wi-Fi country."
echo ftw > "$mnt/etc/hostname"
sed -i 's/^127\.0\.1\.1.*/127.0.1.1\tftw/' "$mnt/etc/hosts"
# cloud-init reads the boot partition on first boot; without a name there
# it could keep Raspberry Pi's. Imager's own hostname, if set, still wins.
grep -q '^local-hostname:' "$mnt/boot/firmware/meta-data" ||
  echo 'local-hostname: ftw' >> "$mnt/boot/firmware/meta-data"
# Wi-Fi stays off until a country is set. The label file may name another;
# provision.py writes it here too.
sed -i -e 's/ *cfg80211\.ieee80211_regdom=[A-Z0-9]*//' -e '1 s/$/ cfg80211.ieee80211_regdom=SE/' \
  "$mnt/boot/firmware/cmdline.txt"
# Raspberry Pi OS also ships NetworkManager with Wi-Fi switched off, and the
# radio then starts blocked until ftw-box-net turns it on. On a Pi 4 the
# box's first network after such a start went up silent (9 December 2026),
# so the radio starts on and unblocked, as it does after every later start.
printf '[main]\nNetworkingEnabled=true\nWirelessEnabled=true\nWWANEnabled=true\n' \
  > "$mnt/var/lib/NetworkManager/NetworkManager.state"
mkdir -p "$mnt/var/lib/systemd/rfkill"
for key in platform-fe300000.mmcnr:wlan platform-3f300000.mmcnr:wlan; do
  echo 0 > "$mnt/var/lib/systemd/rfkill/$key"
done
# The same for Bluetooth, on every model the base image knows.
bluetooth_keys=("$mnt"/var/lib/systemd/rfkill/*:bluetooth)
[[ -e "${bluetooth_keys[0]}" ]] || die "the base image names no Bluetooth radio; it may start switched off"
for key in "${bluetooth_keys[@]}"; do echo 0 > "$key"; done

{
  echo "FTW_BOX_BUILT=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "FTW_TAG=$tag"
  echo "BASE_IMAGE=$(basename "$BASE_URL")"
  echo "BASE_SHA256=$BASE_SHA256"
  echo "FTW_BOX_NET_SHA256=$(sha256sum "$box_net" | cut -d ' ' -f 1)"
} > "$mnt/etc/ftw-box-release"

echo "Cleaning up."
rm -f "$mnt/usr/sbin/policy-rc.d"
rm -f "$mnt/etc/resolv.conf"
if [[ "$had_resolv" == yes ]]; then
  mv "$mnt/etc/resolv.conf.ftw-build" "$mnt/etc/resolv.conf"
fi
cp -p "$work/machine-id" "$mnt/etc/machine-id"
if compgen -G "$mnt/etc/ssh/ssh_host_*" >/dev/null; then
  die "the image has SSH host keys; each box must make its own"
fi
[[ -x "$mnt/usr/sbin/nft" ]] || die "the image has no nft; the box's firewall needs it"
if grep -Eq '^[^#]*(users:|passwd:|ssh_pwauth|enable_ssh|ssh_authorized_keys)' "$mnt/boot/firmware/user-data"; then
  die "the base image's user-data makes a user or turns SSH on"
fi
for unit in multi-user.target.wants/ssh.service sockets.target.wants/ssh.socket; do
  [[ ! -e "$mnt/etc/systemd/system/$unit" ]] || die "the image enables ${unit#*/}; SSH must stay off"
done
for d in dev/pts dev sys proc; do umount "$mnt/$d"; done
fstrim "$mnt" >/dev/null 2>&1 || true
umount "$mnt/boot/firmware"
umount "$mnt"

for l in "${loops[@]}"; do losetup -d "$l"; done
loops=()

name="ftw-box-$tag-$(date -u +%Y%m%d).img"
echo "Compressing $name.xz."
xz -T0 -6 -c "$img" > "$out/$name.xz"
rm -f "$img"
(cd "$out" && sha256sum "$name.xz" > "$name.xz.sha256")
echo "Done: $out/$name.xz"
