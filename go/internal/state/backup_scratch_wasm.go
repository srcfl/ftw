package state

import (
	"errors"
	"os"
)

// WebAssembly has no flock. As on Windows, a cleanup cannot tell a stopped
// backup from a running one, so it removes nothing.
func lockBackupScratchDir(string, bool) (*os.File, error) {
	return nil, errors.ErrUnsupported
}
