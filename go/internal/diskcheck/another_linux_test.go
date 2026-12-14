package diskcheck

import (
	"errors"
	"io/fs"
	"path/filepath"
	"testing"
)

func TestPlacesApart(t *testing.T) {
	card := place{dev: 1, disk: "mmcblk0", source: "/dev/mmcblk0p2"}
	for _, c := range []struct {
		name  string
		other place
		want  bool
	}{
		{"the same file system", card, false},
		{"another partition of the card", place{dev: 2, disk: "mmcblk0", source: "/dev/mmcblk0p1"}, false},
		{"a USB disk", place{dev: 3, disk: "sda", source: "/dev/sda1"}, true},
		{"a network share", place{dev: 4, source: "nas:/backup", kind: "nfs4"}, true},
		{"a container without the volume", place{dev: 5, source: "overlay", kind: "overlay"}, false},
		{"memory", place{dev: 6, source: "usb", kind: "tmpfs"}, false},
	} {
		if got := c.other.apartFrom(card); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	// In a container /dev may lack the disk; the mounts still name it.
	if (place{dev: 5, source: "/dev/sda3"}).apartFrom(place{dev: 6, source: "/dev/sda3"}) {
		t.Error("two subvolumes of one disk are called two disks")
	}
}

func TestMountSource(t *testing.T) {
	const info = `21 1 0:30 /root / rw shared:1 - btrfs /dev/nvme0n1p6 rw,subvol=/root
40 21 0:30 /home /home rw shared:20 - btrfs /dev/nvme0n1p6 rw,subvol=/home
41 21 8:1 / /mnt/usb\040disk rw - ext4 /dev/sda1 rw
42 21 0:50 / /mnt/nas rw - nfs4 nas:/backup rw
43 42 8:17 / /mnt/nas rw - ext4 /dev/sdb1 rw
44 21 0:60 / /tank/a rw - zfs tank/a rw
`
	for path, want := range map[string]string{
		"/var/lib/ftw":      "/dev/nvme0n1p6 btrfs",
		"/home/x":           "/dev/nvme0n1p6 btrfs",
		"/homely":           "/dev/nvme0n1p6 btrfs",
		"/mnt/usb disk/ftw": "/dev/sda1 ext4",
		"/mnt/nas":          "/dev/sdb1 ext4",
		"/tank/a/ftw":       "tank zfs",
	} {
		if source, kind := mountSource(info, path); source+" "+kind != want {
			t.Errorf("%s: %q %q, want %q", path, source, kind, want)
		}
	}
}

func TestOnAnotherDiskReadsTheRealMounts(t *testing.T) {
	dir := t.TempDir()
	if apart, err := OnAnotherDisk(dir, dir); err != nil || apart {
		t.Errorf("a directory and itself: %v, %v", apart, err)
	}
	if _, err := OnAnotherDisk(filepath.Join(dir, "unplugged"), dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing directory: %v", err)
	}
}
