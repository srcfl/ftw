---
"ftw": patch
---

When the main fuse needs the car to draw less, the first cut now counts from what the car draws, not from what it is offered. A car that took 9 A of a 16 A offer gave nothing back until the offer was below 9 A, and Core could wait up to three minutes for a cut that had nothing to show.
