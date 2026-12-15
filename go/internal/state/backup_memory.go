package state

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// backupMemoryAvail is how much more memory Core may use. A test replaces it.
var backupMemoryAvail = memoryAvail

// memoryAvail is what the system has available, or less when a cgroup caps
// Core, as systemd's MemoryMax and a container's memory limit do. A file in
// /dev/shm is memory, and the kernel charges it to the cgroup that wrote it.
func memoryAvail() (int64, error) {
	avail, err := memAvailable("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	if room, ok := cgroupMemoryRoom("/proc/self/cgroup", "/sys/fs/cgroup"); ok {
		avail = min(avail, room)
	}
	return avail, nil
}

// memAvailable reads MemAvailable from a meminfo file.
func memAvailable(path string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		rest, ok := strings.CutPrefix(lines.Text(), "MemAvailable:")
		if !ok {
			continue
		}
		kb, err := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "kB")), 10, 64)
		if err != nil {
			return 0, err
		}
		return kb << 10, nil
	}
	if err := lines.Err(); err != nil {
		return 0, err
	}
	return 0, errors.New("no MemAvailable in " + path)
}

// cgroupMemoryRoom is the least room under memory.max in this process's
// cgroup v2 and the groups above it. ok is false when none sets a limit.
func cgroupMemoryRoom(procCgroup, root string) (room int64, ok bool) {
	raw, err := os.ReadFile(procCgroup)
	if err != nil {
		return 0, false
	}
	var own string
	for line := range strings.Lines(string(raw)) {
		if path, found := strings.CutPrefix(strings.TrimSpace(line), "0::"); found {
			own = path
			break
		}
	}
	if own == "" {
		return 0, false
	}
	root = filepath.Clean(root)
	for dir := filepath.Join(root, own); ; dir = filepath.Dir(dir) {
		if dir != root && !strings.HasPrefix(dir, root+string(filepath.Separator)) {
			break
		}
		if limit, err := readCgroupBytes(filepath.Join(dir, "memory.max")); err == nil {
			if used, err := cgroupMemoryUsed(dir); err == nil {
				left := max(limit-used, 0)
				if !ok || left < room {
					room = left
				}
				ok = true
			}
		}
		if dir == root {
			break
		}
	}
	return room, ok
}

// cgroupMemoryUsed is memory.current less the file cache the kernel drops
// first, as docker stats counts. Reads and writes of the databases fill the
// group with cache, and memory.current alone said 3 MB were left under a
// 160 MB limit while Core used 35 MB. A file in /dev/shm is not such cache.
func cgroupMemoryUsed(dir string) (int64, error) {
	used, err := readCgroupBytes(filepath.Join(dir, "memory.current"))
	if err != nil {
		return 0, err
	}
	stat, err := os.ReadFile(filepath.Join(dir, "memory.stat"))
	if err != nil {
		return used, nil
	}
	for line := range strings.Lines(string(stat)) {
		if rest, ok := strings.CutPrefix(line, "inactive_file "); ok {
			if cache, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64); err == nil {
				return max(used-cache, 0), nil
			}
		}
	}
	return used, nil
}

// readCgroupBytes reads a cgroup file that holds a number of bytes. "max"
// sets no limit and reads as an error.
func readCgroupBytes(path string) (int64, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
}
