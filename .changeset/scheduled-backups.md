---
"ftw": minor
---

FTW now makes full backups by itself. Give it a directory on another disk, such as a USB disk or a network share, under Settings → System → Backup: it makes a checked backup there at once, then one every seventh night, and keeps the four newest of its own. If `state.backup_dir` already points at another disk, this starts with the update; `state.backup_every_days: 0` turns it off. With the disk out FTW writes nothing to its own card and tells you, in `ftw status`, on the Backup card and, with notifications on, through the new `backup_overdue` rule. The same card makes a backup on demand and downloads it to your computer.
