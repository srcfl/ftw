//go:build unix

package site

import (
	"os"
	"testing"
)

// A git hook exports GIT_DIR and the other repository variables for the
// repository being committed. The tests here run git in directories of their
// own, and an inherited GIT_DIR sends those commands, git init among them,
// to the repository being committed instead.
func TestMain(m *testing.M) {
	for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_PREFIX"} {
		os.Unsetenv(key)
	}
	os.Exit(m.Run())
}
