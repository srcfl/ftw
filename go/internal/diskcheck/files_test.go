//go:build linux

package diskcheck

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// built is when the test's packages were made. Their files and lists carry
// it, as dpkg's do.
var built = time.Date(2026, 7, 12, 16, 58, 18, 0, time.UTC)

func writeAt(t *testing.T, path, content string, at time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// debian makes a root with one package, bash, holding files.
func debian(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	var list strings.Builder
	for name, content := range files {
		writeAt(t, filepath.Join(root, name), content, built)
		fmt.Fprintf(&list, "%x  %s\n", md5.Sum([]byte(content)), name)
	}
	writeAt(t, filepath.Join(root, "var/lib/dpkg/info/bash.md5sums"), list.String(), built)
	return root
}

func TestSystemFilesFindContentTheDiskLost(t *testing.T) {
	root := debian(t, map[string]string{"usr/bin/bash": "shell", "usr/bin/apt": "packages", "usr/bin/cat": "cat"})
	if got := checkSystemFiles(context.Background(), root); len(got.problems) != 0 || got.files != 3 || len(got.notChecked) != 0 {
		t.Fatalf("a sound system: %+v", got)
	}
	// Other data in the same file, as a worn card returns it: no time moves.
	writeAt(t, filepath.Join(root, "usr/bin/bash"), "other", built)
	got := checkSystemFiles(context.Background(), root)
	want := "1 system file is damaged: " + filepath.Join(root, "usr/bin/bash") + "."
	if len(got.problems) != 1 || got.problems[0].Kind != KindSystemFile || got.problems[0].Detail != want {
		t.Fatalf("got %+v, want %q", got.problems, want)
	}
}

func TestSystemFilesLeaveOwnersAndPackagersAlone(t *testing.T) {
	root := debian(t, map[string]string{"usr/bin/edited": "a", "usr/bin/missing": "b", "usr/bin/diverted": "c", "usr/bin/linked": "d"})
	// Written by someone after the package was built.
	writeAt(t, filepath.Join(root, "usr/bin/edited"), "mine", built.Add(time.Hour))
	if err := os.Remove(filepath.Join(root, "usr/bin/missing")); err != nil {
		t.Fatal(err)
	}
	// Another package's older file under a diverted name.
	writeAt(t, filepath.Join(root, "usr/bin/diverted"), "theirs", built.Add(-time.Hour))
	writeAt(t, filepath.Join(root, "var/lib/dpkg/diversions"), "/usr/bin/diverted\n/usr/bin/diverted.distrib\nother\n", built)
	if err := os.Remove(filepath.Join(root, "usr/bin/linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("edited", filepath.Join(root, "usr/bin/linked")); err != nil {
		t.Fatal(err)
	}
	if got := checkSystemFiles(context.Background(), root); len(got.problems) != 0 {
		t.Fatalf("false alarm: %+v", got.problems)
	}
}

func TestSystemFilesNeedADebianSystem(t *testing.T) {
	got := checkSystemFiles(context.Background(), t.TempDir())
	if len(got.problems) != 0 || len(got.notChecked) != 1 {
		t.Fatalf("got %+v, want only a note that nothing was checked", got)
	}
}

func TestReleaseFiles(t *testing.T) {
	dir := t.TempDir()
	if got := checkReleaseFiles(context.Background(), dir); len(got.problems) != 0 || len(got.notChecked) != 1 {
		t.Fatalf("a build without a list: %+v", got)
	}
	writeAt(t, filepath.Join(dir, "ftw"), "core", built)
	writeAt(t, filepath.Join(dir, "web/app.js"), "page", built)
	list := fmt.Sprintf("%x  ftw\n%x  ftw-launcher\n%x  web/app.js\n%x  ../outside\n",
		sha256.Sum256([]byte("core")), sha256.Sum256([]byte("the Home Assistant app removes it")),
		sha256.Sum256([]byte("page")), sha256.Sum256([]byte("never read")))
	writeAt(t, filepath.Join(dir, ReleaseList), list, built)
	writeAt(t, filepath.Join(filepath.Dir(dir), "outside"), "not ours", built)
	if got := checkReleaseFiles(context.Background(), dir); len(got.problems) != 0 || got.files != 2 {
		t.Fatalf("a sound release: %+v", got)
	}
	writeAt(t, filepath.Join(dir, "web/app.js"), "p\x00ge", built)
	got := checkReleaseFiles(context.Background(), dir)
	if len(got.problems) != 1 || got.problems[0].Kind != KindReleaseFile || len(got.problems[0].Files) != 1 {
		t.Fatalf("got %+v", got.problems)
	}
}

func TestManyDamagedFilesStayReadable(t *testing.T) {
	files := map[string]string{}
	for i := range 130 {
		files[fmt.Sprintf("usr/bin/f%03d", i)] = fmt.Sprint(i)
	}
	root := debian(t, files)
	for name := range files {
		writeAt(t, filepath.Join(root, name), "lost", built)
	}
	p := checkSystemFiles(context.Background(), root).problems[0]
	if len(p.Files) != maxNamedFiles || !strings.HasPrefix(p.Detail, "130 system files ") || !strings.HasSuffix(p.Detail, "f002 and 127 more.") {
		t.Fatalf("%d named, %q", len(p.Files), p.Detail)
	}
}

// A file's size is seldom whole blocks, and a direct read must still give
// every byte of it once.
func TestSumReadsEveryByteOnce(t *testing.T) {
	r := newReader(context.Background())
	for _, size := range []int{0, 1, 4095, 4096, 4097, bufferBytes, bufferBytes + 1, 3*bufferBytes + 777} {
		content := bytes.Repeat([]byte("ftw disk "), size/9+1)[:size]
		path := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(path, content, 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := r.sum(path, sha256.New())
		want := sha256.Sum256(content)
		if err != nil || got != hex.EncodeToString(want[:]) {
			t.Fatalf("%d bytes: %s, %v", size, got, err)
		}
	}
}

func TestDiskErrors(t *testing.T) {
	for _, errno := range []unix.Errno{unix.EIO, unix.EBADMSG, unix.EUCLEAN} {
		if !diskError(&os.PathError{Op: "read", Path: "/usr/bin/bash", Err: errno}) {
			t.Errorf("%v is the disk's fault", errno)
		}
	}
	for _, err := range []error{nil, os.ErrNotExist, os.ErrPermission, unix.EINVAL, context.Canceled} {
		if diskError(err) {
			t.Errorf("%v is not the disk's fault", err)
		}
	}
}
