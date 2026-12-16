//go:build !linux

package state

func onFAT(string) bool { return false }
