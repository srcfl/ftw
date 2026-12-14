package state

import "syscall"

// onFAT reports whether dir is on a FAT file system, as USB sticks often are.
func onFAT(dir string) bool {
	const msdosMagic = 0x4d44
	var st syscall.Statfs_t
	return syscall.Statfs(dir, &st) == nil && int64(st.Type) == msdosMagic
}
