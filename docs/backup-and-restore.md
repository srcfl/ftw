# Full backup and safe restore

For a move from an older FTW, start with [Install and update FTW](native-beta.md).
2.x and 3.x receive no more updates. A backup is recovery material, not an
automatic migration to new 0.x. Use the tools and archive format supported by
the installed version; not every older release has the Full backups UI below.

A full backup (`.ftwbak`) recovers a site after a failed disk, a reinstall or
a release that changed the stored data, once a copy is on another disk or
computer. Local rollback does not replace it. To keep the home guarded
while a box is down, a second box can [stand by](standby-failover.md).

| Protection | Contains | Survives a failed SD card? | Used for |
|---|---|---:|---|
| Full backup (`.ftwbak`) | config, `state.db`, `history.db`, custom/managed drivers, keys and component versions | Only after copying it elsewhere | disk loss, reinstall or complete recovery |
| Previous release (native `ftw rollback`) | the previous Core release; data stays in place | No | undo an update that reads the same data |
| Older Docker installs (1.x–3.x): local rollback point | settings database and configuration; history stays in place | No | undo a Core update on that line |

A full backup leaves out the box's claim code. A restored box takes its
label's code again if it still used that one, or else makes a new one;
`ftw claim` shows it.

A native install takes no local rollback point. `ftw rollback` returns to the
previous release with the current data, and a release that changes the state
schema is refused until its backup path exists. `ftw status` lists points an
older Core left, with their size and directory; nothing on a native install
uses them.

On older Docker installs, a Core update always creates a local rollback point
when snapshots are enabled. The point copies the settings database and
configuration only; `history.db` stays where it is. Going back across a
history-format change needs a full backup made before that update; the Update
Center refuses such a rollback and says so.

## Let FTW back up by itself

Give FTW a directory on another disk, and it makes a full backup there at
once, then one every seventh night. It keeps the four newest of its own and
never deletes one you made. While the [disk check](#when-ftw-reports-damage-on-the-disk)
finds damage it deletes none, since an old one may hold the last sound data.

Set the directory under **Settings → System → Backup**, or `state.backup_dir`
in the configuration. `state.backup_every_days` changes the interval; 0 turns
it off. Weekly is enough for most homes: what a failed disk costs is then at
most a week of history.

FTW checks every time that the directory is on another disk. With the disk
out it writes nothing, rather than fill its own card. `ftw status`, the Backup
card and `GET /api/backups` say why, and two days after a missed backup the
`backup_overdue` notification does.

### Which disk

- **Space.** The history takes about 18 MB for each reading FTW stores once
  three months have passed, and then hardly grows: about 20 MB after three
  years and 22 MB after five. A home with 100 readings ends near 2 GB, one
  with 600 near 12 GB. While it works, a backup needs four times that free on
  the backup disk.
- **Format.** ext4 or exFAT. FAT32, which many USB sticks come with, holds no
  file over 4 GB, and FTW then refuses a larger backup.
- **An SSD instead of the SD card** makes a failure less likely, and is worth
  it for a box that runs for years. It does not replace a backup on another
  disk.

### Connect a USB disk to a Raspberry Pi

Raspberry Pi OS Lite does not mount a USB disk by itself. Find it, and note
its `UUID` and `FSTYPE`:

```bash
lsblk -o NAME,SIZE,FSTYPE,UUID,MODEL
```

An empty or FAT32 disk needs a new format first. **This erases the disk**, so
check the name twice; here it is `sda1`:

```bash
sudo mkfs.ext4 -L ftw-backup /dev/sda1
```

Mount it at every start, with the UUID `lsblk` now shows, and give FTW a
directory on it:

```bash
sudo mkdir -p /mnt/ftw-backup
echo 'UUID=<uuid> /mnt/ftw-backup ext4 defaults,nofail 0 2' | sudo tee -a /etc/fstab
sudo systemctl daemon-reload
sudo mount /mnt/ftw-backup
sudo install -d -o ftw -g ftw -m 0700 /mnt/ftw-backup/ftw
```

`nofail` lets the box start without the disk. For exFAT, write
`exfat defaults,nofail,uid=ftw,gid=ftw,umask=0077 0 0` after the mount point.
Then set the directory to `/mnt/ftw-backup/ftw`. The first backup starts
within minutes.

In Docker, add `- /mnt/ftw-backup/ftw:/backup` under `volumes:` in
`compose.yaml`, restart, and set the directory to `/backup`. Home Assistant
backs the FTW app up with its own backups.

### Without another disk on the box

**Back up now** and **Download the latest** in the same card put a copy on
your own computer. Do it now and then, and before you change the card.

## Create and export a full backup

On a native install, run on the machine:

```bash
ftw backup --output-dir /media/usb/ftw-backups
```

Core, without stopping control:

1. makes a transactionally consistent SQLite backup;
2. exports the current config from that database snapshot and collects the
   rest of the persistent data directory;
3. records Core, Optimizer and active Driver versions;
4. hashes every file, verifies the finished archive and runs SQLite
   `quick_check` before publishing it.

`ftw backup` waits for the verified archive, copies it to the directory and
compares size and SHA-256 before the copy gets its final name. Without
`--output-dir` the archive stays only in `/var/lib/ftw/backups`, on the same
disk. Point `--output-dir` at another disk, copy the file off the machine, or
[let FTW back up by itself](#let-ftw-back-up-by-itself). Keep at least one
older known-good copy.

The archive leaves out other backups and old rollback points. It carries a
consistent copy of `cache.db`: savings history is costed from its past
prices, and a price provider sends only today and tomorrow. It also carries
a consistent copy of `forecast-archive.db`; if that copy fails its check,
the backup goes on without it and Core logs a warning. Managed-driver
links that point inside the persistent directory become relative links in the
archive, so restore can move the data to another directory or machine.
Backup never follows these
links to copy a host file; verification rejects link chains that escape the
data directory or form a cycle.

From another computer, [`scripts/ftwctl.py`](../scripts/ftwctl.py) can do all
three steps in one command: create the archive, wait for Core's verification,
then download it and compare SHA-256 before naming the local file. Use an SSH
tunnel to the box API if it is not directly reachable:

```bash
ssh -N -L 18080:127.0.0.1:8080 box.example
python3 scripts/ftwctl.py --url http://127.0.0.1:18080 backup --output-dir ~/FTW-backups
```

The CLI prints each phase and elapsed time. It prints completed and total
bytes when Core knows both, and says `total unknown` while SQLite scans rows
without a safe total. A terminal closing before the final SHA-256 comparison
does not leave a file that looks like a finished backup. Set `FTW_API_TOKEN`
in the CLI environment if the site requires LAN auth.

In Docker 0.x, stop FTW and archive the whole data directory, as in
[Docker](native-beta.md#docker).

On older Docker installs (1.x–3.x), open **FTW Update Center → Full backups**,
choose **Create full backup**, then **Download** and save the `.ftwbak` file
on another computer or USB disk. **Verify** rechecks the server copy; it does
not prove that a download exists elsewhere. Archives are stored under
`data/backups/` by default, and the Update Center warns when they are still on
the live data disk.

The archive may contain credentials and household history and is created with
mode `0600`. Store it as sensitive data.

## When FTW reports damage on the disk

A worn SD card can return wrong data, or none, for files nobody has opened in
months. Every night at 03:30, and once soon after a start, Core reads its
databases, its own program files and, on Debian and Raspberry Pi OS, the
system's package files, and asks the kernel about disk errors. Damage shows on
the dashboard, in `ftw status` and `/api/health`, and goes to the owner when
notifications are on. Core repairs nothing here and keeps controlling. The
check gives way to everything else, so a history of many gigabytes takes it
several nights.

1. Make a backup on another disk first: [set the directory](#let-ftw-back-up-by-itself)
   and press **Back up now**. `ftw backup --output-dir` also works, but makes
   the archive on FTW's own disk before it copies it. Keep older backups: one
   made now may already hold damaged data, and a damaged database fails the
   backup's own check.
2. Put a fresh system on a new card, then
   [restore](#restore-a-native-install) there. Do not clone the old card; a
   clone takes the damage along.

`dpkg --verify` lists damaged system files, and `sudo dmesg | grep "I/O error"`
shows failed reads. Reinstalling a package can hide one bad spot, but a card
that has lost data will lose more. `not checked` in `ftw status` names what
this box gave Core no way to read, such as a kernel log closed to services.

## Restore a native install

Restore is offline. Stop the service, then run `ftw-backup restore` from the
current release as the `ftw` user, as in
[When something goes wrong](native-beta.md#when-something-goes-wrong):

```bash
sudo systemctl stop ftw
sudo -u ftw /opt/ftw/releases/<current tag>/ftw-backup restore \
  -archive /var/tmp/ftw-restore.ftwbak -data /var/lib/ftw -yes
sudo systemctl start ftw
```

The archive must be readable by the `ftw` user. Restore verifies the whole
archive and extracts it before it moves anything. It keeps the replaced data,
including earlier backups on the box, in
`/var/lib/ftw/.ftw-pre-restore-<time>` and prints that path. Check the
dashboard and live device telemetry before removing it. To undo the restore,
stop the service and run `ftw-backup revert` with that path; see
[Native helper](#native-helper).

A backup from before v0.155.1 may hold older history that current releases do
not import. Restore it with
[v0.198.0-beta.1](https://github.com/srcfl/ftw/releases/tag/v0.198.0-beta.1),
wait until [the import is done](#finish-an-old-history-import), and then
update.

## Finish an old history import

v0.198 is the last release that imports device history from FTW's older
releases. It does so in the background while FTW runs as usual. If a box
updates before the import is done, some older device charts are missing. Site
charts, energy and cost are complete, and the old files stay on the box. The
dashboard and `ftw status` say so. To check a box that still runs v0.198, go
to step 2.

1. Go back to v0.198. `ftw rollback` does that when `ftw status` shows v0.198
   after `Previous:`. If it shows another release, or FTW runs as a Home
   Assistant app, [ask first](https://discord.gg/UK2ygPBu8N); the files can
   wait.
2. Wait until the import is done. Run this on the box now and then:

   ```bash
   curl -fsS http://localhost:8080/api/health | grep -o '"series_hour":{[^}]*}'
   ```

   `"state":"rebuilding"` means that the import still runs. It is done at
   `"state":"complete"`. You can also open `http://<box-address>:8080/api/health`
   in a browser and look for `series_hour`. Do not go by `History: complete`
   in `ftw status`: v0.198 shows that before it has read all the files.
3. Run `ftw update`.

## Restore an older Docker install (1.x–3.x)

[`scripts/restore-full-backup.sh`](../scripts/restore-full-backup.sh) works
only in an install directory with the old `docker-compose.yml`; it does not
handle a native install or Docker 0.x. Copy the `.ftwbak` archive to the host
and run it from the installation directory:

```bash
curl -fsSL https://raw.githubusercontent.com/srcfl/ftw/master/scripts/restore-full-backup.sh \
  -o /tmp/restore-ftw-backup.sh
bash /tmp/restore-ftw-backup.sh \
  --dir "$PWD" \
  --archive /path/to/ftw-full-backup-YYYYMMDDTHHMMSS.ftwbak
```

The helper verifies the entire archive before stopping anything. It stops only
Core, extracts and verifies into a staging directory, and activates the
restored contents. The previous data is retained under a safety directory.
If Core does not become healthy, the helper automatically reactivates the
previous data and checks health again. It never deletes either state while
deciding which one boots.

After a healthy restore, check the dashboard and live device telemetry before
removing the printed safety directory. A backup records component versions but
does not silently downgrade images; install a protocol-compatible Core or
Optimizer version explicitly if the diagnostics say one is required.

## Native helper

Release packages include `ftw-backup`; on a native install it is
`/opt/ftw/releases/<tag>/ftw-backup`. The offline commands are:

```text
ftw-backup create  -state /var/lib/ftw/state.db -data /var/lib/ftw -output /mnt/backup
ftw-backup verify  -archive /mnt/backup/example.ftwbak
ftw-backup inspect -archive /mnt/backup/example.ftwbak
ftw-backup restore -archive /mnt/backup/example.ftwbak -data /var/lib/ftw -yes
ftw-backup revert  -data /var/lib/ftw -safety /var/lib/ftw/.ftw-pre-restore-<time> -yes
```

Add `-progress` to `ftw-backup create` for elapsed-time JSON progress on
stderr. The final verified archive metadata remains JSON on stdout.

Stop the native FTW service before `restore` or `revert`. `create` opens the
existing database read-only and does not migrate or repair its schema.
It copies without the live 100 ms yield used while Core is collecting, and
refuses to start when the destination cannot hold the database copies, full
archive and verification extract.
Creation verifies on the output filesystem. Restore verifies on its writable
target. Standalone `verify` and `inspect` prefer the archive filesystem and
fall back to the system temporary directory when the source is read-only.
Pass `-config` to `create` when the seed has
a name other than `<data>/config.yaml`. The config seed must be inside the
data directory.

## Svenska – kortversion att skicka till en användare

Enklast är att låta FTW göra det själv: anslut en USB-disk, ställ in katalogen
under **Settings → System → Backup**, så gör FTW en kontrollerad backup i
veckan och behåller de fyra senaste. Stegen för en Raspberry Pi finns
[ovan](#connect-a-usb-disk-to-a-raspberry-pi). För hand:

1. Sätt i ett USB-minne eller anslut en annan disk till datorn där FTW körs.
2. Kör `ftw backup --output-dir /media/usb/ftw-backups` (byt till din
   sökväg).
3. Vänta tills kommandot skriver `Copied and checked:` och filens namn. Då är
   `.ftwbak`-filen kopierad och kontrollerad. Låt inte enda kopian ligga kvar
   på datorns eget SD-kort eller disk.
4. Behåll gärna två generationer. Radera först en äldre kopia när den nya är
   kopierad och kontrollerad.
5. Vid återställning: följ avsnittet om att återställa en native-installation
   ovan. `restore` sparar tidigare data i `/var/lib/ftw/.ftw-pre-restore-<tid>`
   så att den kan läggas tillbaka.

Äldre Docker-installationer (1.x–3.x) gör backup i **FTW Update Center →
Full backups** och återställer med skriptet i avsnittet för äldre
Docker-installationer.

Radera aldrig `state.db-wal`, `state.db-shm`, `history.db-wal`,
`history.db-shm`, `history.journal` eller en safety-katalog för att försöka tvinga igång en
restore.
