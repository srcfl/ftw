---
"ftw": minor
---

FTW now looks for silent damage on the disk it runs from. A worn SD card can lose data without any error until a command or a restart fails. Every night, and once soon after a start, FTW checks its databases, its own program files and, on Debian and Raspberry Pi OS, the system's files against their packages' checksums, and reads the kernel's disk errors. Damage shows on the dashboard, in `ftw status` and in `/api/health`. If you have notifications on, it also reaches you through ntfy or web push; the `disk_damaged` rule turns that off. FTW repairs nothing by itself: copy a full backup to another disk and replace the card.
