//go:build !unix

package main

import "io/fs"

// ownerUID is not known here.
func ownerUID(fs.FileInfo) (uint32, bool) { return 0, false }
