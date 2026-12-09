---
"ftw": minor
---

A connected assistant can now fix or write a Lua driver from chat: read the driver a device runs, stage a change, test it read-only, run it on the device for up to an hour and keep it once it shows fresh readings. You agree in chat before each step. Settings → Devices lists each draft and running trial, with Revert now, Keep and Discard. The MyUplink replay fixture and the owner approval steps for assistant tests are gone. A new draft no longer starts over a running one, so a trial can no longer become permanent by accident. Only you can keep an assistant's driver on a device whose driver could only read, because a kept driver can write. Trial logs and errors mask the device's passwords so they do not reach the chat by accident; an assistant with setup access can still read credentials in backups, so grant it only to one you trust. Replacing a trial no longer extends it, and assistant trials on one driver get 3 hours in any 24.
