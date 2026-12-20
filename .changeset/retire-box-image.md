---
"ftw": patch
---

The FTW project no longer makes its own Raspberry Pi OS image for the FTW
box, nor the Wi-Fi network that image opened for setup. A box joins Wi-Fi
over Bluetooth with the FTW app. Ready boxes run balenaOS; everyone else
installs with `install.sh` or the Home Assistant add-on. FTW itself is
unchanged: a card already flashed from the old image keeps working, keeps
its claim code and its setup network, and updates FTW when its owner
chooses.
