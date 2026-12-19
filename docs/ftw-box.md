# The FTW box

An FTW box is a Raspberry Pi with FTW already on its memory card, such as a
Sourceful Energy Gateway. Its label carries its name, `FTW-<id>`, its claim
code, and the password of the Wi-Fi network it opens for setup. Why it works
this way: [ADR 0013](adr/0013-ftw-box.md) and
[ADR 0014](adr/0014-claim-a-box-through-ftw-cloud.md).

## Start the box

**With a cable (best).** Plug the network cable into your router, then plug
in the power. Scan the label's first QR code and choose ChatGPT, Claude or
another assistant. The code takes you to FTW Cloud's claim page, which
carries the claim code to your assistant; or give the assistant the code
printed under it when it asks. Your assistant then sets up the box with you,
and you never need to open the box's own page.

The box links to FTW Cloud as soon as it has internet, so the claim works
from anywhere. Until someone claims it, FTW Cloud knows only that the box
is waiting and 24 bits of a hash of its code: nothing about your home.
The box's own page is still at [http://ftw.local](http://ftw.local) on the
same network.

**Without a cable.** Plug in the power. The box's network appears about
a minute later, longer the first time. Scan the
label's Wi-Fi code with your phone's camera, or join `FTW-<id>` with the
password on the label. A page opens by itself; if not, open
[http://10.42.0.1](http://10.42.0.1). Choose your home Wi-Fi, type its
password and choose **Join**. Your phone leaves the box's network; connect
it to your home Wi-Fi again.

Then claim the box as with a cable: scan the label's first QR code and choose
your assistant. If you would rather click, the box's own page at
`http://ftw.local` sets it up step by step; see
[Set up your home](install.md#set-up-your-home).

## If it does not open

- **`ftw.local` does not open.** Wait two more minutes. Some routers and
  older Android phones do not pass `.local` names. While FTW is new, the box
  keeps its own network open even on a cable: join `FTW-<id>` and the page
  shows the box's address on your home network. Your router's list of
  devices shows it too, named `ftw`.
- **The box's network does not appear.** It opens only when the box has no
  home network, or while FTW is new. On a cable that already works, use
  `ftw.local`. A box with no other way in checks its own network: when no
  phone has joined it for three minutes, it restarts its Wi-Fi chip, as a
  power cut would, and opens the network again. So wait five minutes
  before you pull the power.
- **The page said the password was wrong**, or that it could not find the
  network: check the password, or move the box closer to the router. A box
  on Wi-Fi works best on the 2.4 GHz band, and it cannot join a network
  that asks for a user name or a certificate.
- **You changed your Wi-Fi.** When the box cannot reach its saved network
  for three minutes, it opens its own network again. Every five minutes it
  tries the saved one once more, unless someone is using the page.
- **Two boxes on one network.** The second answers as `ftw-2.local`.
- **Still nothing.** Take out the card and put it in any computer. On its
  boot partition (`bootfs`), `ftw-box-log.txt` tells how this start went,
  `ftw-box-log-previous.txt` the start before, and `ftw-box-starts.txt`
  lists each start. They hold no password or code; send them to whoever
  helps you.

## What the box does by itself

- Installs security updates for its operating system every day. It never
  restarts by itself; a new kernel waits for the next power cut.
- Restarts if it hangs, through the Raspberry Pi's hardware watchdog.
- FTW updates only when you choose: **More → Version → Update FTW**, in the
  app, or by asking your assistant.

## If you are locked out

Lost your assistant's access and forgot the house password? Take out the
card and put it in any computer. On its boot partition (`bootfs`), create an
empty file named `ftw-reset.txt`. Put the card back and start the box. When
FTW has started, the box turns the house password off and starts the claim
over: every assistant's access goes and the box makes a new claim code.
Devices, settings and history stay. The box writes what it did, with the new
code, to `ftw-reset-done.txt` on the same partition. Give your assistant that
code. Anyone holding the card can do this; keep the box where strangers
cannot.

## What is open

- Port 8080: FTW's page and API. Changes need the house password you set
  during setup.
- Port 80: on the home network it sends browsers to port 8080; on the box's
  own network it is the Wi-Fi page.
- mDNS for the name `ftw.local`.
- The box's own network, only when described above: WPA2 with the label's
  password. The box passes no traffic between that network and your home
  network.

No SSH server runs and no account can log in. Before its claim the box
tells FTW Cloud only what [ADR 0014](adr/0014-claim-a-box-through-ftw-cloud.md)
lists, and turning **Wait for my assistant on FTW Cloud** off on its welcome page stops
even that. The label's Wi-Fi password and claim code are also in
`ftw-box.json` on the card, where anyone holding the card can read them.

**Expert access.** Take out the card and, on its boot partition, create an
empty file named `ssh` and a file `userconf.txt` holding one line,
`name:hash`, where `hash` comes from `openssl passwd -6`. On the next start
the box makes that account and turns SSH on. Anyone holding the card can do
this; keep the box where strangers cannot.

## Make boxes

For Sourceful staff and anyone who builds cards. Everything runs on one
Mac with [OrbStack](https://orbstack.dev) and [uv](https://docs.astral.sh/uv/);
on Linux the image targets use `sudo` instead.

1. Once, create the build machine:

   ```bash
   orb create debian:trixie ftw-box-build
   orb -m ftw-box-build -u root apt-get install -y xz-utils curl parted fdisk e2fsprogs systemd-container
   ```

2. Build the image from a published release and test its first boot:

   ```bash
   make box-image TAG=v0.175.0-beta.1
   make box-image-test IMAGE=bin/box/ftw-box-v0.175.0-beta.1-20261201.img.xz
   ```

   The image starts from the Raspberry Pi OS named in
   [`deploy/box/base-image.env`](../deploy/box/base-image.env), checked
   against its SHA-256.

3. Flash a card and make the box unique. `diskutil list external` names the
   card; the script refuses internal disks and asks before it erases:

   ```bash
   deploy/box/flash-macos.sh bin/box/ftw-box-v0.175.0-beta.1-20261201.img.xz disk4
   ```

   Or write the image with Raspberry Pi Imager (**Use custom**, no
   customisation), then run `uv run deploy/box/provision.py` while the card
   is still in the Mac.

4. Print `~/ftw-boxes/FTW-<id>.html` (90 × 55 mm) and stick it on the box.
   `~/ftw-boxes/boxes.csv` lists every box, its Wi-Fi password and its claim
   code: keep it private. A reflashed card gets its old label back with
   `provision.py --id <id> --password <password> --claim <code>`.

A card without `ftw-box.json` still works on a cable; it just never opens
its own network, and it waits for its owner only if `install.sh` said so.

### Before you ship an image

`make box-image-test` covers what a container can: FTW's setup page,
port 80, no SSH, no login, the firewall, first-boot keys.
`make box-wifi-test` runs `ftw-box-net` with NetworkManager in a Debian VM
with simulated radios: the box's own network, a phone's sign-in check,
DNS, a wrong and a right home password, port 80 and a lost router. Run it
after any change to `go/tools/box-net` or `deploy/box/rootfs`. On a real
Pi, check:

- [ ] With a cable: `http://ftw.local` opens FTW's setup page from a
      Mac, an iPhone and an Android phone.
- [ ] With a cable and FTW still new: `FTW-<id>` appears; its page shows
      the cable address; it closes after setup.
- [ ] Without a cable: `FTW-<id>` appears within two minutes; the label's
      QR code joins it; iPhone and Android open the page by themselves.
- [ ] Without a cable, four starts in a row, power pulled each time: a
      phone joins `FTW-<id>` every time, and `ftw-box-starts.txt` on the
      card shows the phone in each start's line.
- [ ] A wrong home Wi-Fi password brings `FTW-<id>` back with the reason.
- [ ] The right one: the box joins, `ftw.local` opens on the home Wi-Fi,
      and the box comes back on Wi-Fi after a power cut.
- [ ] Router off for five minutes, then on: a box on Wi-Fi returns by
      itself.
- [ ] `nmap -p 22 ftw.local` shows port 22 closed.
- [ ] Someone who has never set up FTW does it alone from the label.
