//go:build !linux

package diskcheck

import "os"

func alignedBuffer() []byte { return make([]byte, 256<<10) }

func openDirect(path string) (*os.File, error) { return os.Open(path) }

func directRefused(error) bool { return false }

func diskError(error) bool { return false }

func yieldToOthers() {}

type kernelLog struct{}

func (k *kernelLog) check(...string) result { return result{} }
