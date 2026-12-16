package durablefile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// The syncs cannot be seen from a test. What can is that the file ends whole,
// and that the temporary file a power cut left, under the name a backup keeps
// out, is used up and not left beside it.
func TestReplaceWritesTheWholeFileAndLeavesNoTemporary(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "applink.json")
	for _, name := range []string{path, path + ".tmp"} {
		if err := os.WriteFile(name, []byte("old and longer"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := Replace(path, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "new" {
		t.Fatalf("read %q, %v", raw, err)
	}
	assertOnlyFile(t, dir, "applink.json")
}

func TestAFailedReplaceLeavesNoTemporary(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "applink.json")
	if err := os.MkdirAll(filepath.Join(path, "full"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Replace(path, []byte("new"), 0o600); err == nil {
		t.Fatal("replaced a folder")
	}
	assertOnlyFile(t, dir, "applink.json")
}

// Create never replaces a file that is there: a key on disk may be one that
// phones already dial.
func TestCreateNeverReplaces(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cloud.key")
	if err := Create(path, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Create(path, []byte("second"), 0o600); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second create: %v, want fs.ErrExist", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "first" {
		t.Fatalf("read %q, %v", raw, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", info.Mode().Perm())
	}
	assertOnlyFile(t, dir, "cloud.key")
}

func assertOnlyFile(t *testing.T, dir, name string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != name {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("folder holds %v, want only %s", names, name)
	}
}
