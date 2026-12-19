---
"ftw": patch
---

On a slow or failing SD card, saving the cars' record no longer holds up the control loop. Before, a plug-in, a car's new level or a settings save could make one control step wait seconds for the card. On a bad card that could pause the fuse guard, and after 10 s it handed the battery back to its own mode. The record now waits at most a quarter of a second, and the write finishes in the background. A write that fails is tried again at the next step.
