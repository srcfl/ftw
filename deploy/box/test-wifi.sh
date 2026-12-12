#!/usr/bin/env bash
# Tests ftw-box-net's Wi-Fi with NetworkManager in a Debian VM that has three
# simulated radios (mac80211_hwsim): the box, a phone and a home router. It
# checks the box's own network, the phone's sign-in page, a wrong and a right
# home password, port 80 and a router that goes away. About ten minutes.
#
#   deploy/box/test-wifi.sh bin/box/ftw-box-net     (or: make box-wifi-test)
#
# Needs QEMU (brew install qemu) on an Apple Silicon Mac, or an arm64 Linux
# host with KVM, qemu-efi-aarch64 and cloud-image-utils. The containers that
# make box-image-test uses have no Wi-Fi in their kernel; a Pi is still the
# last word on the real radio and on phones.
set -euo pipefail

die() { echo "test-wifi: $*" >&2; exit 1; }
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
bin="${1:?usage: test-wifi.sh path/to/ftw-box-net (linux/arm64)}"
[[ "$(od -An -tx1 -j18 -N2 "$bin" | tr -d ' \n')" == b700 ]] || die "$bin is not a linux/arm64 program"
work="${FTW_BOX_WIFI_WORK:-$here/../../bin/box/wifi-vm}"
mkdir -p "$work"
work="$(cd "$work" && pwd)"
port="${FTW_BOX_WIFI_SSH_PORT:-2229}"

base=https://cloud.debian.org/images/cloud/trixie/latest
image=debian-13-generic-arm64.qcow2
case "$(uname -s)" in
  Darwin)
    firmware="$(brew --prefix qemu 2>/dev/null)/share/qemu/edk2-aarch64-code.fd"
    accel=hvf
    seed() { hdiutil makehybrid -quiet -iso -joliet -default-volume-name cidata -o "$1" "$2"; }
    sha512() { shasum -a 512 "$@"; }
    ;;
  Linux)
    firmware=/usr/share/qemu-efi-aarch64/QEMU_EFI.fd
    accel=kvm
    seed() { cloud-localds "$1" "$2/user-data" "$2/meta-data"; }
    sha512() { sha512sum "$@"; }
    ;;
  *) die "runs on macOS or Linux" ;;
esac
command -v qemu-system-aarch64 >/dev/null || die "install QEMU"
[[ -f "$firmware" ]] || die "no UEFI firmware at $firmware"

echo "Debian cloud image: $image"
curl -fsSL --proto '=https' -o "$work/SHA512SUMS" "$base/SHA512SUMS"
want="$(awk -v f="$image" '$2 == f {print $1}' "$work/SHA512SUMS")"
[[ -n "$want" ]] || die "no checksum for $image"
if [[ "$(sha512 "$work/$image" 2>/dev/null | cut -d ' ' -f 1)" != "$want" ]]; then
  curl -fsSL --proto '=https' -o "$work/$image" "$base/$image"
  [[ "$(sha512 "$work/$image" | cut -d ' ' -f 1)" == "$want" ]] || die "checksum mismatch for $image"
fi

# A fresh disk on top of the downloaded one, a throwaway key and a seed.
run="$work/run"
rm -rf "$run" && mkdir -p "$run/seed"
qemu-img create -q -f qcow2 -b "$work/$image" -F qcow2 "$run/disk.qcow2" 8G
ssh-keygen -q -t ed25519 -N '' -f "$run/key"
cat > "$run/seed/user-data" <<EOF
#cloud-config
users:
  - name: tester
    sudo: ALL=(ALL) NOPASSWD:ALL
    shell: /bin/bash
    ssh_authorized_keys:
      - $(cat "$run/key.pub")
EOF
printf 'instance-id: ftw-box-wifi\nlocal-hostname: ftw\n' > "$run/seed/meta-data"
seed "$run/seed.iso" "$run/seed"

qemu-system-aarch64 -machine virt -accel "$accel" -cpu host -m 2048 -smp 4 \
  -bios "$firmware" \
  -drive if=virtio,format=qcow2,file="$run/disk.qcow2" \
  -drive if=virtio,format=raw,file="$run/seed.iso",readonly=on \
  -nic user,model=virtio-net-pci,hostfwd=tcp:127.0.0.1:"$port"-:22 \
  -display none -serial file:"$run/console.log" -daemonize -pidfile "$run/qemu.pid"
trap 'kill "$(cat "$run/qemu.pid" 2>/dev/null)" 2>/dev/null || true' EXIT

vm() {
  ssh -q -i "$run/key" -p "$port" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
    -o ConnectTimeout=5 tester@127.0.0.1 "$@"
}
echo "Waiting for the VM."
for _ in $(seq 1 60); do vm true 2>/dev/null && break; sleep 3; done
vm true || die "the VM did not answer over SSH; see $run/console.log"

COPYFILE_DISABLE=1 tar -C "$here" -cf - rootfs test-wifi-inside.sh | vm 'sudo mkdir -p /root/box && sudo tar -C /root/box -xf - 2>/dev/null'
vm 'sudo tee /root/box/ftw-box-net >/dev/null && sudo chmod 0755 /root/box/ftw-box-net' < "$bin"
status=0
vm 'sudo bash /root/box/test-wifi-inside.sh' | tee "$run/test.log" || status=$?
vm 'sudo poweroff' 2>/dev/null || true
exit "$status"
