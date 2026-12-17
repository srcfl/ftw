package state

import (
	"os"
	"syscall"
)

// syncData waits until f's bytes are on the disk. A file written in place has
// no new size, so the file system need not save anything about it.
func syncData(f *os.File) error {
	for {
		err := syscall.Fdatasync(int(f.Fd()))
		if err != syscall.EINTR {
			return err
		}
	}
}
