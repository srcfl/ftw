# ADR 0013: The FTW box, a ready card that a novice connects alone

- Status: retired on 20 December 2026. Fredrik decided that the FTW
  project no longer makes its own Raspberry Pi OS image ("vi underhåller
  inte gamla rpi. bort bort", srcfl/ftw#2505) and that a box joins Wi-Fi
  over Bluetooth only ("kör BLE det går bra", srcfl/ftw#2506). `deploy/box`
  and `go/tools/box-net` are removed. Ready boxes run balenaOS
  (`deploy/balena`); everyone else installs with `install.sh` or the Home
  Assistant add-on. Core still reads `ftw-box.json` and leaves port 80 to
  `ftw-box-net` on a card already flashed from this image (ADR 0007
  decision 9). Before that it was proposed, tested in a container, in a VM
  with simulated radios and on real Raspberry Pi 4s from 2 December 2026.
- Date: 2026-12-01, amended 2026-12-09 and 2026-12-20
- Decided by: Fredrik on 1 December 2026. He wants to hand out flashed
  Sourceful Energy Gateways (Raspberry Pi 4) that anyone can set up alone,
  by cable first, with Wi-Fi as the fallback, with no open SSH, and with
  an assistant able to take over early.
- Goal (Fredrik, 9 December 2026): the box arrives with FTW and its claim
  code on the card. It links to FTW Cloud by itself, and its owner claims
  it from ChatGPT or Claude with the label's QR code or code. It must be
  very, very stable: after a power cut, a lost router or a stuck Wi-Fi
  chip it always finds its way back by itself, and nobody ever logs in to
  fix it. He kept the box's own Wi-Fi network rather than make the image
  cable only.
- Amends: [ADR 0007](0007-self-updating-binary.md) decisions 6 and 10 for
  this image. Builds on [ADR 0011](0011-agent-led-setup.md).
  [ADR 0014](0014-claim-a-box-through-ftw-cloud.md) amends decisions 7
  and 8.

## Context

ADR 0007 removed FTW's Raspberry Pi image: it installed retired Docker 2.x,
opened SSH with a known password, and used a third-party Wi-Fi helper.
Owners now install Raspberry Pi OS and run one line. That suits someone who
can flash a card and type a command. It does not suit a box handed to a
neighbour.

## Decision

1. **One image, the same layout.** `deploy/box` builds Raspberry Pi OS Lite
   (64-bit) from a pinned date and checksum, with FTW installed by the steps
   `scripts/install.sh` takes: `/opt/ftw`, the `ftw` user and
   `ftw-native.service`. `ftw update` and rollback work as on any native
   box. ADR 0007 decision 14 holds.
2. **Cable first.** The box takes an address by DHCP and answers as
   `ftw.local`. Port 80 sends the browser on to FTW on 8080 under the name
   it used.
3. **The box's own Wi-Fi network is the fallback.** `FTW-<id>`, WPA2, with
   a password unique to the box and printed on its label as a QR code. It
   opens when the box has no network (about a minute after power on, 3
   minutes after a loss) and while FTW is still new, so an owner whose phone cannot
   resolve `ftw.local` can read the cable address there. A page lists the
   networks the box saw; the box joins the one chosen and closes its own.
   A refused password reopens it with the reason. It closes once the home
   network works and FTW is set up. Without a label file it never opens.
4. **`ftw-box-net` does this, not Core.** It is a small Go program in the
   image (`go/tools/box-net`), runs as its own user with only the right to
   bind port 80, and asks NetworkManager for each change over D-Bus, where
   polkit grants that user alone those rights. Secrets never appear on a
   command line. It ships with the image, not with Core releases.
   Debian's comitup does the same job and Debian maintains it; it brings a
   Python web stack, names the network and host after itself, and cannot
   show the box's cable address.
5. **Closed by default.** No SSH server and no account that can log in. A
   preset keeps systemd's first boot from enabling units the image did not
   enable, the SSH server among them. Each box makes its own SSH host keys.
   The box forwards no traffic, so its own network never reaches the home
   network. An expert who has the card can put `ssh` and `userconf.txt` on
   it, Raspberry Pi's own way in.
6. **The box patches its operating system.** Nobody logs in to it, so
   unattended upgrades take Debian's security archive and Raspberry Pi's
   archive, without automatic reboots. This replaces ADR 0007 decision 10
   for the image only. FTW itself still updates when its owner chooses.
7. **No Cloud before consent.** The box tells FTW Cloud nothing, not even
   its address, until the owner links it. Finding the box stays local:
   `ftw.local`, the label's network, or the router's list of devices.
   *Amended by ADR 0014:* a box with a claim code links to FTW Cloud
   before its claim, and tells it only that it waits and 24 bits of a hash
   of its code.
8. **The assistant starts on the box page.** The first-run choice between
   the wizard and an assistant is ADR 0011's; the box adds only the way to
   reach that page. *Amended by ADR 0014:* the owner claims the box from
   the assistant, from anywhere; the box's page stays complete for those
   who would rather click.
9. **The box heals itself.** `ftw-box-net` does not take NetworkManager's
   word that the box's network is on the air. With no other way in, the
   first network of each start goes up on a Wi-Fi chip that just got new
   power, and when no phone joins for three minutes it gives the chip new
   power again, by unbinding and binding the SDIO host (`*.mmcnr`); never
   a host with a memory card. It never starts the network during a Wi-Fi
   scan, which stalled the chip until a power cut. The image starts with
   the radio switched on, since Raspberry Pi OS ships it off. The Pi's
   hardware watchdog restarts a box that hangs.
10. **The card is the last way in.** The box writes how each start went to
    its boot partition (`ftw-box-log.txt`, `ftw-box-starts.txt`), so
    whoever holds the card can read it on any computer. An empty
    `ftw-reset.txt` there turns the house password off and starts the
    claim over. FTW never updates itself (Fredrik, 9 December 2026); the
    owner chooses when.
11. **The app comes first** (David, 20 December 2026). The image is handed
    out beside the balenaOS one, and both are set up the same way: the FTW
    app finds the box over Bluetooth, gives it the home's Wi-Fi and pairs.
    It works without a label. The box's own network stays as the way in
    without the app. Both use the box's one Wi-Fi radio, so `ftw-box-net`
    leaves it alone while a phone sets the box up (`FTW_SETUP_LOCK`).

## Not decided here

- Publishing images as release assets, and how often to rebuild them.
- Changing Wi-Fi from FTW's own settings; today the box reopens its network
  when the saved one fails.
- Finding the box from the FTW app on the home network.
- Hardware other than the Raspberry Pi 4 in the Sourceful Energy Gateway.

## Evidence before the status changes

The image was retired before a phone joined the box's own network on a
real Pi after the fixes of 9 December. Its build, tests and hardware
checklist stay in git history (srcfl/ftw#2241, #2459, #2486).
