# ADR 0013: The FTW box, a ready card that a novice connects alone

- Status: proposed. Built and tested in a container; no Raspberry Pi has
  booted it yet.
- Date: 2026-12-01
- Decided by: Fredrik on 1 December 2026. He wants to hand out flashed
  Sourceful Energy Gateways (Raspberry Pi 4) that anyone can set up alone,
  by cable first, with Wi-Fi as the fallback, with no open SSH, and with
  an assistant able to take over early.
- Amends: [ADR 0007](0007-self-updating-binary.md) decisions 6 and 10 for
  this image. Builds on [ADR 0011](0011-agent-led-setup.md).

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
   opens when the box has no network (90 seconds after boot, 3 minutes
   after a loss) and while FTW is still new, so an owner whose phone cannot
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
8. **The assistant starts on the box page.** The first-run choice between
   the wizard and an assistant is ADR 0011's; the box adds only the way to
   reach that page.

## Not decided here

- Publishing images as release assets, and how often to rebuild them.
- Changing Wi-Fi from FTW's own settings; today the box reopens its network
  when the saved one fails.
- Finding the box from the FTW app on the home network.
- Hardware other than the Raspberry Pi 4 in the Sourceful Energy Gateway.

## Evidence before the status changes

`make box-image-test` boots the image in a container and checks the first
boot. The checklist in [The FTW box](../ftw-box.md#before-you-ship-an-image)
needs a real Pi: the radio, the box's network, phones' sign-in pages and a
first setup by someone who has never done one.
