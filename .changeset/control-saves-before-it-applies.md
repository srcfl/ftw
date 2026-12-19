---
"ftw": patch
---

A mode, a grid target or the legacy "battery covers the car" switch that the box cannot save is no longer applied and reported as set. Before, the change ran until the next restart and was then lost without a word. Now nothing changes: the page gets an error, the app sees the command rejected, and Home Assistant's command is logged as failed. A grid target from the page or from Home Assistant also keeps to the main fuse, as the peak limit and an assistant's grid target already did.
