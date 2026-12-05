---
"ftw": patch
---

A battery boost follows the car down at once. When the boosted car slowed
or stopped, the battery eased down by about 1 kW every five seconds and
sold the rest to the grid for up to a minute. It now cuts its discharge on
the next tick, past the slew limit, and in the modes that never sell it
reads the latest meter sample to do so.
