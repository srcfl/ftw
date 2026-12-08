//go:build linux

package driverlab

import (
	"errors"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	workerSupported = true
	memoryAllowance = 48 << 20
)

// Go reserves address space before main starts. Cap growth relative to this
// child's initial mappings instead of assuming a fixed start address or size.
// RLIMIT_DATA also bounds writable mappings, since virtual address-space size
// alone says little about the memory committed inside an existing reservation.
func boundWorkerMemory() error {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return err
	}
	for _, bound := range []struct {
		field string
		kind  int
	}{
		{"VmSize:", unix.RLIMIT_AS},
		{"VmData:", unix.RLIMIT_DATA},
	} {
		current, err := memoryField(status, bound.field)
		if err != nil {
			return err
		}
		var limit unix.Rlimit
		if err := unix.Getrlimit(bound.kind, &limit); err != nil {
			return err
		}
		limit.Cur = min(limit.Cur, current+memoryAllowance)
		limit.Max = limit.Cur
		if err := unix.Setrlimit(bound.kind, &limit); err != nil {
			return err
		}
	}
	// The input sample must never be written to a crash dump.
	return unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{})
}

func memoryField(status []byte, name string) (uint64, error) {
	for line := range strings.SplitSeq(string(status), "\n") {
		if value, found := strings.CutPrefix(line, name); found {
			fields := strings.Fields(value)
			if len(fields) == 2 && fields[1] == "kB" {
				kb, err := strconv.ParseUint(fields[0], 10, 52)
				if err == nil && kb > 0 {
					return kb << 10, nil
				}
			}
			break
		}
	}
	return 0, errors.New("could not read worker memory footprint")
}
