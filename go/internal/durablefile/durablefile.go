// Package durablefile writes small files so that a power cut leaves the old
// file or the new one on disk, never an empty or short one.
//
// It imports nothing but the standard library, so the FTW Cloud uplink may
// use it.
package durablefile

import (
	"os"
	"path/filepath"
)

// Replace writes data to path through a temporary file that is synced before
// it is renamed over path, then syncs the folder so the rename itself lasts.
//
// The temporary file is path + ".tmp". A power cut can leave it behind, and a
// backup keeps the secrets in it out by that name. One name means the caller
// must not write the same path twice at once.
func Replace(path string, data []byte, mode os.FileMode) error {
	return write(path, data, mode, os.Rename)
}

// Create is Replace for a file that must not exist yet. A hard link fails
// when path exists, so Create leaves that file alone and returns an error
// that matches fs.ErrExist.
func Create(path string, data []byte, mode os.FileMode) error {
	return write(path, data, mode, os.Link)
}

func write(path string, data []byte, mode os.FileMode, place func(tmp, path string) error) error {
	tmp := path + ".tmp"
	if err := writeSynced(tmp, data, mode); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	err := place(tmp, path)
	_ = os.Remove(tmp)
	if err != nil {
		return err
	}
	// Some systems cannot sync a folder. The file is in place and whole, so
	// that is no reason to report a failed write.
	if folder, err := os.Open(filepath.Dir(path)); err == nil {
		_ = folder.Sync()
		_ = folder.Close()
	}
	return nil
}

func writeSynced(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return f.Close()
}
