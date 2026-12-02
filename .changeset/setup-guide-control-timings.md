---
"ftw": patch
---

The setup guide now gives a new home Core's control timings: a 2 s control
interval, a 3000 W ramp limit per cycle and 2 s between battery commands. It
wrote 5 s, 500 W and 5 s, so a battery could take 30 s to follow a sudden drop
in house load. Settings → Control shows the same values as its defaults. Homes
already set up keep their stored timings.
