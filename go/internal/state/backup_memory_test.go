package state

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func withBackupMemory(t *testing.T, bytes int64) {
	t.Helper()
	orig := backupMemoryAvail
	t.Cleanup(func() { backupMemoryAvail = orig })
	backupMemoryAvail = func() (int64, error) { return bytes, nil }
}

// A tester's Core had 512 MB under systemd and a 716 MB history. Its copy in
// /dev/shm counted against those 512 MB, and Core was killed at each try.
func TestBackupScratchLeavesCoreItsMemory(t *testing.T) {
	shm := t.TempDir()
	orig := backupShmDir
	t.Cleanup(func() { backupShmDir = orig })
	backupShmDir = shm
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previous)

	withBackupMemory(t, 360<<20)
	dst := filepath.Join(t.TempDir(), "full.gz")
	path, cleanup := backupScratchFile(dst, 716<<20)
	cleanup()
	if path != dst+".raw.tmp" {
		t.Fatalf("a copy larger than Core's free memory went to %s", path)
	}
	if !strings.Contains(logs.String(), "memory Core needs") || strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("log %q", logs.String())
	}

	// Half of the free memory is the most it may take.
	path, cleanup = backupScratchFile(dst, 116<<20)
	cleanup()
	if !strings.HasPrefix(path, shm) {
		t.Fatalf("a copy of %d MB with %d MB free went to %s", 116+64, 360, path)
	}
	path, cleanup = backupScratchFile(dst, 117<<20)
	cleanup()
	if path != dst+".raw.tmp" {
		t.Fatalf("a copy of over half the free memory went to %s", path)
	}

	backupMemoryAvail = func() (int64, error) { return 0, errors.New("no /proc") }
	path, cleanup = backupScratchFile(dst, 1<<20)
	cleanup()
	if path != dst+".raw.tmp" {
		t.Fatalf("with free memory unknown the copy went to %s", path)
	}
}

func TestCgroupMemoryRoomTakesTheTightestLimit(t *testing.T) {
	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	proc := filepath.Join(t.TempDir(), "cgroup")
	if err := os.WriteFile(proc, []byte("0::/system.slice/ftw.service\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, ok := cgroupMemoryRoom(proc, root); ok {
		t.Fatal("a limit with no cgroup files")
	}
	write("system.slice/memory.max", "max\n")
	write("system.slice/memory.current", "900000000\n")
	write("system.slice/ftw.service/memory.max", "536870912\n")
	write("system.slice/ftw.service/memory.current", "157286400\n")
	if room, ok := cgroupMemoryRoom(proc, root); !ok || room != 536870912-157286400 {
		t.Fatalf("room under MemoryMax = %d, %v", room, ok)
	}
	write("system.slice/memory.max", "1000000000\n")
	if room, ok := cgroupMemoryRoom(proc, root); !ok || room != 100000000 {
		t.Fatalf("room under the slice's tighter limit = %d, %v", room, ok)
	}
	write("system.slice/memory.current", "1200000000\n")
	if room, ok := cgroupMemoryRoom(proc, root); !ok || room != 0 {
		t.Fatalf("room in a slice over its limit = %d, %v", room, ok)
	}
	write("system.slice/memory.max", "max\n")

	// The database files fill the group with cache that the kernel drops
	// first. A copy in /dev/shm counts as shmem, not as such cache.
	write("system.slice/ftw.service/memory.current", "536000000\n")
	write("system.slice/ftw.service/memory.stat", "anon 150000000\nfile 380000000\nshmem 0\ninactive_file 300000000\nactive_file 80000000\n")
	if room, ok := cgroupMemoryRoom(proc, root); !ok || room != 536870912-236000000 {
		t.Fatalf("room under MemoryMax full of file cache = %d, %v", room, ok)
	}

	// A container sees its own group as the root.
	if err := os.WriteFile(proc, []byte("0::/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	write("memory.max", "1073741824\n")
	write("memory.current", "73741824\n")
	if room, ok := cgroupMemoryRoom(proc, root); !ok || room != 1<<30-73741824 {
		t.Fatalf("room in a container = %d, %v", room, ok)
	}

	// cgroup v1 has no unified line; then the system's figure stands.
	if err := os.WriteFile(proc, []byte("4:memory:/docker/abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := cgroupMemoryRoom(proc, root); ok {
		t.Fatal("a v2 limit read for a v1 cgroup")
	}
}

func TestMemAvailableReadsMeminfo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "meminfo")
	if err := os.WriteFile(path, []byte("MemTotal:        3885396 kB\nMemFree:           96608 kB\nMemAvailable:    3401044 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := memAvailable(path); err != nil || got != 3401044<<10 {
		t.Fatalf("MemAvailable = %d, %v", got, err)
	}
	if err := os.WriteFile(path, []byte("MemTotal:        3885396 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := memAvailable(path); err == nil {
		t.Fatal("a meminfo without MemAvailable read as a number")
	}
}
