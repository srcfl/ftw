//go:build !linux

package diskcheck

import (
	"os"
	"path/filepath"
)

func alignedBuffer() []byte { return make([]byte, 256<<10) }

func openDirect(path string) (*os.File, error) { return os.Open(path) }

func directRefused(error) bool { return false }

func diskError(error) bool { return false }

func yieldToOthers() {}

type kernelLog struct{}

func (k *kernelLog) check(...string) result { return result{} }

// OnAnotherDisk tells disks apart by drive letter. Releases run on Linux.
func OnAnotherDisk(dir, other string) (bool, error) {
	if _, err := os.Stat(dir); err != nil {
		return false, err
	}
	return filepath.VolumeName(dir) != filepath.VolumeName(other), nil
}
