package state

import (
	"strings"
	"testing"
)

func TestALargeBackupIsRefusedOnFAT(t *testing.T) {
	defer func(f func(string) bool) { backupOnFAT = f }(backupOnFAT)
	for _, c := range []struct {
		fat     bool
		largest int64
		refused bool
	}{{true, 5 << 30, true}, {true, 3 << 30, false}, {false, 5 << 30, false}} {
		backupOnFAT = func(string) bool { return c.fat }
		err := EnsureFileFits("/mnt/usb", c.largest)
		if (err != nil) != c.refused || (err != nil && !strings.Contains(err.Error(), "exFAT or ext4")) {
			t.Errorf("%+v: %v", c, err)
		}
	}
	if onFAT(t.TempDir()) {
		t.Error("the test disk is no FAT disk")
	}
}
