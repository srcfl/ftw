---
"ftw": minor
---

A charger that only starts and stops, such as a Zappi, can now start when 6 A
per phase fits instead of its full current. Turn on "The charger balances its
own load" under Settings > Devices. Do that only if the charger has its own
current clamp on the main supply and a grid limit at least 1 A below FTW's
main fuse. The charger then sets its own current, FTW no longer warns when the
power varies, and FTW still stops it if the main fuse is over its limit. While
a peak import limit is set, the full current must fit first, as before. The
home battery does not raise its output for such a car before the charger has
reported its new power. Self (manual) now says that the home battery also
covers the car.
