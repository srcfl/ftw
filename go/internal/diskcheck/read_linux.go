package diskcheck

import (
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	// bufferBytes is the longest another request waits behind one of ours.
	bufferBytes = 256 << 10
	// bufferAlign covers the block and page sizes direct reads ask for.
	bufferAlign = 1 << 16
)

// alignedBuffer is a read buffer that starts where a direct read may start.
func alignedBuffer() []byte {
	raw := make([]byte, bufferBytes+bufferAlign)
	skip := (bufferAlign - int(uintptr(unsafe.Pointer(&raw[0]))%bufferAlign)) % bufferAlign
	return raw[skip : skip+bufferBytes]
}

// openDirect opens a file for reads that go past the page cache.
func openDirect(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|unix.O_DIRECT, 0)
}

// yieldToOthers gives the calling thread the lowest claim on the processor
// and puts its disk requests in the idle class. Not every disk scheduler
// honours that, so the reader also rests.
func yieldToOthers() {
	const whoProcess, classIdle, lowest = 1, 3 << 13, 19
	_, _, _ = unix.Syscall(unix.SYS_IOPRIO_SET, whoProcess, 0, classIdle)
	_ = unix.Setpriority(unix.PRIO_PROCESS, 0, lowest) // 0 is this thread
}

func directRefused(err error) bool {
	return errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EOPNOTSUPP)
}

// diskError reports an error that says the disk, not the caller, is at fault:
// a failed read, a checksum the file system found wrong, or a structure it
// cannot follow.
func diskError(err error) bool {
	return errors.Is(err, unix.EIO) || errors.Is(err, unix.EBADMSG) || errors.Is(err, unix.EUCLEAN)
}
