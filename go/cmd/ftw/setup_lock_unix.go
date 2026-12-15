//go:build unix

package main

import (
	"io/fs"
	"syscall"
)

// ownerUID is the account a file belongs to.
func ownerUID(info fs.FileInfo) (uint32, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return stat.Uid, true
}
