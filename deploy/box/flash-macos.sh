#!/usr/bin/env bash
# Writes the FTW box image to a memory card on a Mac, then makes the box
# unique and prints its label with provision.py. See docs/ftw-box.md.
#
#   deploy/box/flash-macos.sh bin/box/ftw-box-<tag>-<date>.img.xz disk4 [provision.py options]
#
# `diskutil list external` names the card. The script refuses a disk that
# is not removable or external, and asks you to type its name before it
# erases it. dd needs your password through sudo.
set -euo pipefail

die() {
  echo "flash-macos: $*" >&2
  exit 1
}

[[ $# -ge 2 ]] || die "usage: flash-macos.sh IMAGE.img.xz diskN [provision.py options]"
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
image="$1"
disk="${2#/dev/}"
shift 2
[[ "$(uname -s)" == Darwin ]] || die "this script is for macOS; on Linux use Raspberry Pi Imager"
[[ "$disk" =~ ^disk[0-9]+$ ]] || die "name the whole card, such as disk4"
[[ -f "$image" ]] || die "no image at $image"
command -v uv >/dev/null || die "install uv: https://docs.astral.sh/uv/"

if [[ -f "$image.sha256" ]]; then
  (cd "$(dirname "$image")" && shasum -a 256 -c "$(basename "$image").sha256" >/dev/null) ||
    die "$image does not match its .sha256"
else
  die "no $image.sha256 beside the image"
fi

info="$(diskutil info "/dev/$disk")" || die "no disk /dev/$disk"
field() { awk -F': *' -v k="$1" '$1 ~ "^ *"k"$" {print $2; exit}' <<< "$info"; }
[[ "$(field 'Whole')" == Yes ]] || die "/dev/$disk is a partition; name the whole card"
if [[ "$(field 'Removable Media')" != Removable && "$(field 'Device Location')" != External ]]; then
  die "/dev/$disk is neither removable nor external; refusing to erase it"
fi
bytes="$(field 'Disk Size' | sed -n 's/.*(\([0-9]*\) Bytes).*/\1/p')"
if [[ -z "$bytes" ]] || ((bytes > 512 * 1000 * 1000 * 1000)); then
  die "/dev/$disk is larger than 512 GB; refusing"
fi

name="$(field 'Device / Media Name')"
echo "This erases /dev/$disk: $name, $(field 'Disk Size' | cut -d '(' -f 1)"
read -r -p "Type $disk to continue: " answer
[[ "$answer" == "$disk" ]] || die "stopped"
# The same card as when you answered, not another one plugged in since.
info="$(diskutil info "/dev/$disk")" || die "/dev/$disk is gone"
[[ "$(field 'Device / Media Name')" == "$name" && "$(field 'Disk Size' | sed -n 's/.*(\([0-9]*\) Bytes).*/\1/p')" == "$bytes" ]] ||
  die "/dev/$disk changed while you answered; start again"

diskutil unmountDisk "/dev/$disk" >/dev/null
echo "Writing $(basename "$image"). This takes a few minutes."
xz -dc "$image" | sudo dd of="/dev/r$disk" bs=4m status=progress
sync

diskutil mountDisk "/dev/$disk" >/dev/null || true
# This card's boot partition, wherever macOS mounted it: another card
# already at /Volumes/bootfs would make it "bootfs 1".
boot=""
for _ in $(seq 1 20); do
  boot="$(diskutil info "/dev/${disk}s1" 2>/dev/null | awk -F': *' '$1 ~ /^ *Mount Point$/ {print $2; exit}')"
  [[ -n "$boot" && -f "$boot/cmdline.txt" ]] && break
  sleep 1
done
[[ -n "$boot" && -f "$boot/cmdline.txt" ]] || die "the card's boot partition did not appear; run provision.py by hand"
uv run "$here/provision.py" --boot "$boot" "$@"
# Spotlight may still be reading the new partition; give it a moment.
for _ in 1 2 3 4 5; do
  diskutil eject "/dev/$disk" >/dev/null 2>&1 && break
  sleep 2
done
if diskutil info "/dev/$disk" >/dev/null 2>&1; then
  echo "The card is ready, but macOS would not eject it yet: eject it in Finder."
else
  echo "The card is ready. Print the label and put the card in the box."
fi
