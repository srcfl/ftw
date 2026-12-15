package diskcheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

var card = []blockDevice{{name: "mmcblk0p2", disk: "mmcblk0"}}

// kmsg is a descriptor that behaves as /dev/kmsg does: one record a read, and
// EAGAIN at the end.
func kmsg(t *testing.T, records ...string) int {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fds[0]); unix.Close(fds[1]) })
	for _, record := range records {
		if _, err := unix.Write(fds[0], []byte(record)); err != nil {
			t.Fatal(err)
		}
	}
	return fds[1]
}

func TestKernelLogCountsTheCardsIOErrorsOnce(t *testing.T) {
	boot := time.Date(2026, 12, 14, 8, 0, 0, 0, time.Local)
	records := []string{
		"6,100,1000000,-;mmc0: new high speed SDXC card at address aaaa\n SUBSYSTEM=mmc\n",
		"3,101,60000000,-;I/O error, dev mmcblk0, sector 270336 op 0x0:(READ) flags 0x80700 phys_seg 4 prio class 2\n",
		"3,102,61000000,-;Buffer I/O error on dev mmcblk0p2, logical block 33792, async page read\n",
		"3,103,62000000,-;blk_update_request: I/O error, dev sda, sector 1 op 0x0:(READ)\n",
		"a line without the kernel's header",
	}
	var k kernelLog
	for range 2 { // the second night reads the same ring again
		if err := k.readRecords(kmsg(t, records...), card, boot); err != nil {
			t.Fatal(err)
		}
	}
	got := k.errors["mmcblk0"]
	if len(k.errors) != 1 || got.count != 2 || !got.last.Equal(boot.Add(61*time.Second)) {
		t.Fatalf("%+v, want 2 errors on mmcblk0, last a minute after start", k.errors)
	}
	if err := k.readRecords(kmsg(t, "3,104,63000000,-;I/O error, dev mmcblk0, sector 8 op 0x1:(WRITE)\n"), card, boot); err != nil {
		t.Fatal(err)
	}
	if k.errors["mmcblk0"].count != 3 {
		t.Fatalf("a new error was not counted: %+v", k.errors)
	}
}

func fakeSys(t *testing.T) string {
	t.Helper()
	sys := t.TempDir()
	disk := filepath.Join(sys, "devices/mmc/block/mmcblk0")
	for path, content := range map[string]string{
		filepath.Join(disk, "mmcblk0p2/partition"):           "2\n",
		filepath.Join(sys, "fs/ext4/mmcblk0p2/errors_count"): "0\n",
	} {
		writeAt(t, path, content, built)
	}
	if err := os.MkdirAll(filepath.Join(sys, "dev/block"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../devices/mmc/block/mmcblk0/mmcblk0p2", filepath.Join(sys, "dev/block/179:2")); err != nil {
		t.Fatal(err)
	}
	return sys
}

func TestPartitionAndDisk(t *testing.T) {
	sys := fakeSys(t)
	if got, ok := blockDeviceAt(sys, 179, 2); !ok || got != card[0] {
		t.Fatalf("%+v %v, want %+v", got, ok, card[0])
	}
	if got, ok := blockDeviceAt(sys, 0, 48); ok {
		t.Fatalf("a file system without a partition gave %+v", got)
	}
}

func TestExt4ErrorsOutliveARestart(t *testing.T) {
	sys := fakeSys(t)
	if p, ok := ext4Problem(sys, card[0]); ok {
		t.Fatalf("a sound file system: %+v", p)
	}
	writeAt(t, filepath.Join(sys, "fs/ext4/mmcblk0p2/errors_count"), "4\n", built)
	writeAt(t, filepath.Join(sys, "fs/ext4/mmcblk0p2/last_error_time"), "1797226500\n", built)
	p, ok := ext4Problem(sys, card[0])
	if !ok || p.Kind != KindFileSystem || !strings.HasPrefix(p.Detail, "The file system on mmcblk0p2 has recorded 4 errors, last 2026-12-") {
		t.Fatalf("%+v %v", p, ok)
	}
	if _, ok := ext4Problem(sys, blockDevice{name: "sda1", disk: "sda"}); ok {
		t.Fatal("a disk without ext4 gave a problem")
	}
}
