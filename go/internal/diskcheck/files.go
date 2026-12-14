package diskcheck

import (
	"cmp"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// ReleaseList is the file in a release that holds the SHA-256 of every other
// file in it, as sha256sum writes and reads them. scripts/package-linux.py
// makes it.
const ReleaseList = "release-files.sha256"

const (
	// maxNamedFiles bounds the files a problem lists.
	maxNamedFiles = 100
	// shownFiles is how many of them its sentence names.
	shownFiles = 3
	// maxUnreadable ends a check. An SD card retries a bad sector for half a
	// minute and answers nobody meanwhile, so a card with many must not hold
	// Core's own writes up for long. The verdict is clear by then.
	maxUnreadable = 3
)

var errUnreadable = fmt.Errorf("stopped after %d files the disk could not read", maxUnreadable)

// sumList is a checksum file and the directory its names start from.
type sumList struct {
	path    string
	root    string
	newHash func() hash.Hash
	skip    map[string]bool // full paths whose content is another package's
}

// checkReleaseFiles compares the running release with its own list.
func checkReleaseFiles(ctx context.Context, dir string) result {
	list := sumList{path: filepath.Join(dir, ReleaseList), root: dir, newHash: sha256.New}
	if _, err := os.Lstat(list.path); dir == "" || errors.Is(err, fs.ErrNotExist) {
		return result{notChecked: []string{"FTW's files: this build has no checksum list"}}
	}
	damaged, checked, err := checkLists(ctx, []sumList{list})
	out := fileResult(KindReleaseFile, "FTW program file", damaged, checked)
	if err != nil {
		out.notChecked = append(out.notChecked, "FTW's files: "+err.Error())
	}
	return out
}

// checkSystemFiles compares the files of a Debian system, Raspberry Pi OS
// among them, with the checksums their packages came with. root is "/".
func checkSystemFiles(ctx context.Context, root string) result {
	info := filepath.Join(root, "var/lib/dpkg/info")
	entries, err := os.ReadDir(info)
	if err != nil && !diskError(err) {
		return result{notChecked: []string{"system files: no readable Debian package list"}}
	}
	var unreadable []string
	if err != nil {
		unreadable = append(unreadable, info)
	}
	skip := diversions(root)
	var lists []sumList
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".md5sums") {
			lists = append(lists, sumList{path: filepath.Join(info, entry.Name()), root: root, newHash: md5.New, skip: skip})
		}
	}
	damaged, checked, err := checkLists(ctx, lists)
	out := fileResult(KindSystemFile, "system file", append(unreadable, damaged...), checked)
	if err != nil {
		out.notChecked = append(out.notChecked, "system files: "+err.Error())
	}
	return out
}

// diversions are the paths where dpkg lets another package's file stand in
// for the listed one. The file holds three lines each: the path, where the
// listed file went, and the package.
func diversions(root string) map[string]bool {
	data, err := os.ReadFile(filepath.Join(root, "var/lib/dpkg/diversions"))
	if err != nil {
		return nil
	}
	out := map[string]bool{}
	for i, line := range strings.Split(string(data), "\n") {
		if i%3 == 0 && line != "" {
			out[filepath.Join(root, line)] = true
		}
	}
	return out
}

func fileResult(kind, what string, damaged []string, checked int) result {
	out := result{files: checked}
	if len(damaged) == 0 {
		return out
	}
	n := len(damaged)
	names := strings.Join(damaged[:min(n, shownFiles)], ", ")
	if n > shownFiles {
		names += fmt.Sprintf(" and %d more", n-shownFiles)
	}
	detail := fmt.Sprintf("%d %ss are damaged: %s.", n, what, names)
	if n == 1 {
		detail = fmt.Sprintf("1 %s is damaged: %s.", what, names)
	}
	out.problems = []Problem{{Kind: kind, Detail: detail, Files: damaged[:min(n, maxNamedFiles)], keys: damaged}}
	return out
}

// checkLists returns the damaged files of lists and how many files it read.
// A file the disk cannot read is damaged. One whose content differs is
// damaged only when a second look at its list and its content, after the
// others, still says so: a package may be replaced while the check runs.
func checkLists(ctx context.Context, lists []sumList) (damaged []string, checked int, err error) {
	r := newReader(ctx)
	unreadable, differs := map[string]bool{}, map[int]map[string]bool{}
	for i, list := range lists {
		found, listErr := r.checkList(list, nil)
		checked += found.checked
		for _, path := range found.unreadable {
			unreadable[path] = true
		}
		if len(found.differs) > 0 {
			differs[i] = found.differs
		}
		if ctx.Err() != nil {
			return nil, checked, ctx.Err()
		}
		if listErr != nil {
			err = listErr
		}
		if len(unreadable) >= maxUnreadable {
			err = errUnreadable
			break
		}
	}
	bad := unreadable
	for i, list := range lists {
		if differs[i] == nil {
			continue
		}
		found, _ := r.checkList(list, differs[i])
		for path := range found.differs {
			bad[path] = true
		}
		for _, path := range found.unreadable {
			bad[path] = true
		}
	}
	return sortedKeys(bad), checked, cmp.Or(ctx.Err(), err)
}

// listResult is what reading one list's files gave.
type listResult struct {
	checked    int
	unreadable []string
	differs    map[string]bool
}

// checkList reads one list's files, or only those in only.
//
// Content that differs is damage only when the file is no newer than the
// list. A package's files carry the time it was built, as its list does, so
// a newer file was written by someone since: an owner's edit, not the disk.
// Damage below the file system changes no time. A missing file is not damage
// either: packagers leave files out, as the Home Assistant app does with
// ftw-launcher.
func (r *reader) checkList(list sumList, only map[string]bool) (listResult, error) {
	out := listResult{differs: map[string]bool{}}
	data, listTime, err := readList(list.path)
	if diskError(err) {
		out.unreadable = []string{list.path}
		return out, nil
	}
	if err != nil {
		return out, err
	}
	for line := range strings.Lines(string(data)) {
		want, name, ok := parseSum(strings.TrimSuffix(line, "\n"), list.newHash().Size())
		if !ok {
			continue
		}
		path := filepath.Join(list.root, name)
		if list.skip[path] || (only != nil && !only[path]) {
			continue
		}
		info, err := os.Lstat(path)
		if err == nil && !info.Mode().IsRegular() {
			continue
		}
		var got string
		if err == nil {
			got, err = r.sum(path, list.newHash())
		}
		switch {
		case r.ctx.Err() != nil:
			return out, r.ctx.Err()
		case diskError(err):
			out.unreadable = append(out.unreadable, path)
			if len(out.unreadable) >= maxUnreadable {
				return out, errUnreadable
			}
		case err != nil:
			continue // missing, or only root may read it
		case got != want && !info.ModTime().After(listTime):
			out.differs[path] = true
		}
		out.checked++
	}
	return out, nil
}

func readList(path string) ([]byte, time.Time, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	data, err := os.ReadFile(path)
	return data, info.ModTime(), err
}

// parseSum reads one line as md5sum and sha256sum write it. A name that
// leaves the list's root is refused.
func parseSum(line string, size int) (sum, name string, ok bool) {
	n := hex.EncodedLen(size)
	if len(line) < n+3 || line[n] != ' ' || (line[n+1] != ' ' && line[n+1] != '*') {
		return "", "", false
	}
	sum, name = line[:n], line[n+2:]
	if _, err := hex.DecodeString(sum); err != nil || !filepath.IsLocal(name) {
		return "", "", false
	}
	return sum, name, true
}

// reader hashes files and leaves the disk alone most of the time, so that
// Core's own reads and writes do not queue behind it.
type reader struct {
	ctx   context.Context
	buf   []byte
	since time.Time
}

const (
	// workSlice is how long the reader works before it rests.
	workSlice = 20 * time.Millisecond
	// restFactor is how many times longer it rests than it worked. Four
	// gigabytes of system files then take under an hour of the night.
	restFactor = 4
)

func newReader(ctx context.Context) *reader {
	return &reader{ctx: ctx, buf: alignedBuffer(), since: time.Now()}
}

func (r *reader) rest() error {
	worked := time.Since(r.since)
	if worked < workSlice {
		return r.ctx.Err()
	}
	err := sleep(r.ctx, restFactor*worked)
	r.since = time.Now()
	return err
}

// sum hashes a file as the disk holds it. Read through the page cache, a file
// in use would still look whole after the disk lost it.
func (r *reader) sum(path string, h hash.Hash) (string, error) {
	file, err := openDirect(path)
	if err == nil {
		err = r.copy(h, file)
		file.Close()
	}
	if directRefused(err) {
		// This file system has no direct reads, or not at this alignment.
		h.Reset()
		if file, err = os.Open(path); err == nil {
			err = r.copy(h, file)
			file.Close()
		}
	}
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (r *reader) copy(h hash.Hash, file *os.File) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	// Stop at the size instead of at EOF: a direct read may not start at an
	// end that is not a whole block.
	for left := info.Size(); left > 0; {
		n, err := file.Read(r.buf)
		h.Write(r.buf[:n])
		left -= int64(n)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := r.rest(); err != nil {
			return err
		}
	}
	return r.rest()
}

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
