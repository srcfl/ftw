package diskcheck

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// OnAnotherDisk reports whether dir lies on another physical disk than other,
// so that losing one leaves the other. Two partitions of a card do not, nor
// do two btrfs subvolumes, nor a container's own files. A network share does.
func OnAnotherDisk(dir, other string) (bool, error) {
	a, err := placeOf(dir)
	if err != nil {
		return false, err
	}
	b, err := placeOf(other)
	if err != nil {
		return false, err
	}
	return a.apartFrom(b), nil
}

// place is where a path lies: its file system, the disk under it when there
// is one, and what its mount was made from.
type place struct {
	dev                uint64
	disk, source, kind string
}

// passing are the file systems that end with a container or a restart.
var passing = []string{"overlay", "tmpfs", "ramfs", "devtmpfs", "aufs"}

func (a place) apartFrom(b place) bool {
	switch {
	case a.dev == b.dev || slices.Contains(passing, a.kind):
		return false
	case a.disk != "" && b.disk != "":
		return a.disk != b.disk
	}
	return a.source == "" || a.source != b.source
}

func placeOf(path string) (place, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return place{}, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	out := place{dev: uint64(st.Dev)}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	mounts, _ := os.ReadFile("/proc/self/mountinfo")
	out.source, out.kind = mountSource(string(mounts), path)
	dev, ok := blockDeviceAt("/sys", unix.Major(out.dev), unix.Minor(out.dev))
	if !ok && strings.HasPrefix(out.source, "/dev/") && unix.Stat(out.source, &st) == nil {
		// btrfs gives every subvolume a number of its own.
		dev, _ = blockDeviceAt("/sys", unix.Major(uint64(st.Rdev)), unix.Minor(uint64(st.Rdev)))
	}
	out.disk = dev.disk
	return out, nil
}

// mountSource is what the mount that holds path was made from, such as
// /dev/sda1 or nas:/export, and the kind of file system. For ZFS it is the
// pool, which is what the disks belong to.
func mountSource(mountinfo, path string) (source, kind string) {
	longest := -1
	for line := range strings.Lines(mountinfo) {
		mount, fs, ok := strings.Cut(line, " - ")
		fields, from := strings.Fields(mount), strings.Fields(fs)
		if !ok || len(fields) < 5 || len(from) < 2 {
			continue
		}
		point := unescapeMount(fields[4])
		inside := point == "/" || path == point || strings.HasPrefix(path, point+"/")
		// A later mount on the same point covers the one before.
		if inside && len(point) >= longest {
			source, kind, longest = unescapeMount(from[1]), from[0], len(point)
		}
	}
	if kind == "zfs" {
		source, _, _ = strings.Cut(source, "/")
	}
	return source, kind
}

// unescapeMount undoes the kernel's octal for spaces and such.
func unescapeMount(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				out.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		out.WriteByte(s[i])
	}
	return out.String()
}
