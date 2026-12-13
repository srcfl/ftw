//go:build linux

package driverlab

import (
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"
)

const limitsProbe = "FTW_DRIVERLAB_LIMITS_PROBE"

// The limits cannot be raised again, so they are tried in a child of their
// own. Go may reserve one more heap arena there, as it must when its heap
// starts near the end of the first, but not write to more than the allowance.
func TestWorkerLimitsLeaveRoomForAHeapArena(t *testing.T) {
	if os.Getenv(limitsProbe) == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
		cmd.Env = append(os.Environ(), limitsProbe+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	if err := boundWorkerMemory(); err != nil {
		t.Fatal(err)
	}
	const flags = unix.MAP_PRIVATE | unix.MAP_ANON
	writable, err := unix.Mmap(-1, 0, memoryAllowance+1<<20, unix.PROT_READ|unix.PROT_WRITE, flags)
	if err == nil {
		_ = unix.Munmap(writable)
		t.Error("the worker could write to more memory than its allowance")
	}
	if _, err := unix.Mmap(-1, 0, heapReservation, unix.PROT_NONE, flags); err != nil {
		t.Errorf("no room to reserve a heap arena: %v", err)
	}
}
