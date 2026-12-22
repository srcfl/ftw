# The FTW box

An FTW box is a Raspberry Pi with FTW already on its memory card, such as a
Sourceful Energy Gateway. It runs balenaOS ([`deploy/balena`](../deploy/balena)).
You set it up with the FTW app, over Bluetooth. How a box is claimed by its
owner's assistant: [ADR 0014](adr/0014-claim-a-box-through-ftw-cloud.md).

Installing FTW on a computer of your own instead? See
[Install FTW](install.md).

## Start the box

Plug a network cable from your router into the box if you can, then plug in
the power. Get the FTW app for iPhone or Android:
[ftw.energy/box](https://ftw.energy/box) has the links and shows each step.

Stand beside the box, open the app and choose **Discover FTW box**. The app
connects over Bluetooth, gives the box your Wi-Fi if it has no cable, makes
your phone the box's owner, and opens your home. The box is on the air for a
minute and a half after it starts, and for as long as a phone is there. Not
found? Pull the power, plug it in again and look within that time.

The home then asks for its devices (from app 1.2.4): **Add a device** lets
the box look for the inverter and meters in your home, and one it does not
find you name yourself with **Add a device by hand**. The same Add a device
is in the app's Settings whenever a device is new.

Your own assistant can then set the box up with you over FTW Cloud, from
anywhere; see [agents](agents.md). If you would rather click, the box's own
page at [http://ftw.local](http://ftw.local) on the same network sets it up
step by step; see [Set up your home](install.md#set-up-your-home).

## If it is not found

- **The app does not find the box.** Keep the phone within a few metres,
  with Bluetooth on, and start the box again. The box goes off the air a
  minute and a half after it starts unless a phone is there.
- **The box does not join your Wi-Fi.** The app says why. Check the
  password, or move the box closer to the router. A box on Wi-Fi works best
  on the 2.4 GHz band, and it cannot join a network that asks for a user
  name or a certificate. A cable always works.
- **`ftw.local` does not open.** Some routers and older Android phones do not
  pass `.local` names. Your router's list of devices shows the box, named
  `ftw`.
- **Two boxes on one network.** The second answers as `ftw-2.local`.

## Updates

FTW updates only when you choose: **More → Version → Update FTW**, in the
app, or by asking your assistant.

## A card from the old FTW box image

Until 20 December 2026 some boxes were handed out with a Raspberry Pi OS
image of their own, a label, and a Wi-Fi network the box opened for setup
(`FTW-<id>`). That image is retired: we no longer build it, and the box's
own network is no longer developed. Setup is the app's, over Bluetooth.

A card flashed from it keeps working. FTW on it still updates when you
choose, still reads the claim code from `ftw-box.json` on the card, and
leaves port 80 to the card's own network program, and its operating system
still installs its own security updates. To move to a supported setup, ask whoever gave you the
box for a new card, or install FTW yourself on a second card
([Install FTW](install.md)) and keep the old one until the new one works.
