# Pair a phone

Install FTW Energy first: from the
[App Store](https://apps.apple.com/app/ftw-energy/id6822024949) on an iPhone, or
from [Google Play](https://play.google.com/store/apps/details?id=energy.ftw.app) on Android.

On the home Wi-Fi, open the box's dashboard in the phone's browser and choose
**Settings → FTW app**.

The app reaches the box through FTW Cloud, which keeps a readable copy of
your energy data while it is on. The first code you make accepts the
[FTW Cloud terms](https://ftw.energy/privacy), as pairing does in
the app. Until then, a line beside the buttons says so. The box runs
without Cloud. Once Cloud is on, the same page offers **Turn FTW Cloud
off**, below the pairing. The copy has no switch of its own: turning
Cloud off is how you stop it.

Choose one way to connect:

- **Show pairing code → Open in FTW on this phone.** The app shows which
  box the link names before you connect it. If the browser keeps the link,
  copy the pairing link and paste it under **Enter pairing code**
  in FTW.
- **Use a pairing code.** In FTW, choose **Enter pairing code**. Enter the
  eight characters and the box address shown beside them. **Copy pairing
  code and address** copies both for the app's Paste button. If the box has
  a house password, enter it when the app asks.
- Take a screenshot of the QR and choose **Choose a picture of the QR**
  in FTW. The app reads the code from that image.

The page also shows the box address beside the QR: the address this page
uses.

Inside the Home Assistant app, the page offers the QR and the pairing link
only. Both go through FTW Cloud. The box address and the short code need
the box's own port, which Home Assistant keeps closed.

The pairing buttons work while the app link runs, which it does on a new
box. If the page shows **Let the FTW app connect to this box**, the link is
off: turn it on, choose **Save and restart FTW** and wait for the page to
return. FTW pauses energy control while it restarts. While the link runs,
**Turn off the app link…** below the pairing stops it the same way.

A short code works once for five minutes. Five wrong tries cancel it.
Making a new code cancels the previous code. The QR and link keep their
existing expiry and single-use checks.

A code from this page first sends `POST /api/cloud/grant` with the current
Cloud scopes and terms when `GET /api/cloud` reports them not yet accepted.
The box applies the same checks as for the Cloud panel. If it refuses, the
page shows why and makes no code.

## Beside the box, over Bluetooth (proposed)

Not released; the protocol and the rules below await review.

A box says over Bluetooth that it is here when it starts, whatever network
it has, and stops when no phone has been there for a minute and a half: 90
seconds after the box started, or after the last phone left. A phone that
is connected keeps it on the air. A box that has gone quiet is found again
once it has been started again: unplug it and plug it back in. Opening the FTW app beside a box with no owner
brings up iOS's own card for it (AccessorySetupKit), and **Connect** there
pairs the phone with the box over Bluetooth: LE Secure Connections, as Just
Works, since a box has no screen. The app then shows **FTW box found**, then
**Connect this box**. The box hands the phone the same pairing link its
Settings page shows, sealed to that phone, and the link pairs as a scanned one
does. It accepts the FTW Cloud terms as the first code on the box's page does,
and the app says so under its button.

The box needs the internet for that, since the phone reaches it through FTW
Cloud. A box with no cable and no Wi-Fi gets a network from the phone first:
the app offers to share the Wi-Fi the iPhone is on, through iOS's Wi-Fi
Infrastructure (iOS 26.2, an Apple Account and an iPhone in the EU), or the
owner types one. The phone writes the network on the encrypted Bluetooth link
and the box joins it through NetworkManager, saved as `ftw-wifi <name>` as the
box image saves one; a network that refuses the password is removed again.
The box takes a network this way only while it has no owner, and says what it
reads over Bluetooth whether it is online and how the join went.

Once paired, the app asks the box to look for devices on the home's network
(`POST /api/discovery`, then `GET /api/discovery` until it is done: the port
scan and the driver fingerprints take a minute or so, longer than the app's
link answers one request). Each Modbus device a driver recognises comes with
the driver block the box would save for it, built as the box's setup page
builds one. The app offers them one at a time: it tries the block
(`POST /api/drivers/test`), shows what the device read, and adds it
(`POST /api/devices/add`, which saves through the same path as a settings
save, at the revision it read). The first meter is offered as the one that
measures the whole home while the home has none. A device the drivers do not
recognise, or one on another protocol, is set up on the box's page. All three
routes are the owner's, with Face ID.

A home set up this way only measures: Core writes to no device until it knows
the main fuse and the owner has said yes. Where a device it added is a battery
FTW can control, the app ends with one more step, "Turn on the plan"
(`GET` and `POST /api/setup/plan`). The owner gives what no device can say,
the price area, the main fuse and how much the battery holds, and the box does
the rest: it saves them while still measuring only, waits until the meter
answers with them, turns control on through the same gates as any other way out
of measurement mode, and restarts in the planner mode. It does not sell from
the battery until the owner allows it. If the meter does not answer, the box
goes on measuring and says so.

Being beside a box with no owner stands in for owning it: whoever is in
Bluetooth range can pair with it, at any time. A box has an owner once it has
a house password, an agent or a phone, and then pairs nobody this way.

A phone paired as an owner can also send the box back to how it came, a
factory reset. The phone proves it is an owner's with the key it paired
with; nobody else can. The box asks FTW Cloud to forget the home, then its
owner, phones, settings, history and keys go, and it starts as new, ready to
be found again. The apps do not ask for it yet: nothing in them resets a box.
On the box itself, an empty file `/var/lib/ftw/factory-reset` and
`sudo systemctl restart ftw` do the same.

It needs Bluetooth and Linux with BlueZ, as on a Raspberry Pi. The installer
adds the `ftw` account to the `bluetooth` group and switches Bluetooth on,
which Raspberry Pi OS ships switched off. While FTW runs, the adapter takes
pairing and FTW answers it. A phone that forgot the box, its app removed and
installed again, pairs anew: the installer sets BlueZ's `JustWorksRepairing =
always` in `/etc/bluetooth/main.conf` (proposed), as BlueZ otherwise refuses a
new pairing while it keeps the old bond; the bond gives a phone nothing, since
owning the box goes through the app's own keys. Where NetworkManager and polkit run, the installer
lets the `ftw` account save and join a Wi-Fi network and nothing more
(`/etc/polkit-1/rules.d/50-ftw-wifi.rules`). The box image
([ftw-box.md](ftw-box.md)) is set up the same way. Its own network service,
`ftw-box-net`, uses the same Wi-Fi radio, so while a phone sets the box up
Core holds a file (`FTW_SETUP_LOCK=/run/ftw/setup.lock`) and the service
leaves the radio alone. On a box installed earlier run
`sudo usermod -a -G bluetooth ftw`, `sudo rfkill unblock bluetooth` and
restart FTW. `journalctl -u ftw` says in a line that starts `nearby:` when
the box is on the air, when it has gone off the air and why Bluetooth is
not available.

On balenaOS (`deploy/balena`) the same setup runs from a container. Core
speaks to the host's BlueZ and NetworkManager over the host's D-Bus
(`io.balena.features.dbus`). balenaOS lets root alone ask NetworkManager
for a network, so the image is built to run Core as root there
(`FTW_RUN_AS`), and as nothing more: no capability, no way to gain a
privilege, and its own files read-only. A new device starts empty and waits
for its owner, as a box does (`FTW_CLAIM_LINK`). balenaOS's BlueZ cannot be
told to let a phone pair anew, so a new box forgets the Bluetooth bonds it
finds (`FTW_NEARBY_OWNS_BLUETOOTH=1`); that is only for a computer whose
Bluetooth is the box's alone. It forgets them once, when it first starts as
new, and notes that beside its settings (`bluetooth-cleared`): the box is
new until it has an owner, and a box that restarts in the middle of its
first setup must keep the bond of the phone that is setting it up, or the
phone is told the box removed its pairing. A factory reset removes the note. With the same setting the box switches the
adapter off and on before it goes on the air: an adapter balenaOS switched
on at boot can leave a phone's pairing request unanswered, so the phone
finds the box, reads it, and then fails to pair after half a minute. balena's supervisor restarts a service, and
reboots the device, when its fleet says so, and it did ten seconds after a
new device first got a network, in the middle of its first setup. While a
phone sets a new box up, Core therefore holds balena's update lock
(`FTW_SETUP_LOCK=/tmp/balena/updates.lock`): from the phone's first word to
the box until the phone has been away for three minutes, and for thirty
minutes at the most. The supervisor writes what the fleet asks meanwhile and
restarts afterwards. Core runs from release slots there too
(`ftw-launcher`, as in Docker), so a factory reset over Bluetooth empties the
data volume as on a box, and keeps the release.

To try it on a Raspberry Pi and start over as often as needed, see
[development.md](development.md#a-test-box).
