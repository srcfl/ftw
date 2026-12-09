package nativeupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const defaultReleaseBaseURL = "https://github.com/srcfl/ftw/releases/download"

// DefaultFixBaseURL is where CI publishes fix builds: a repository of their
// own, so srcfl/ftw's releases, channels and notices never see them.
const DefaultFixBaseURL = "https://github.com/srcfl/ftw-candidates/releases/download"

// FixArchiveGrowth bounds a fix archive by its base release's archive. CI
// refuses a larger build, and the box checks again before downloading.
const FixArchiveGrowth = 2

const maxFixBuildBytes = 64 << 10

var (
	fixCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)
	fixPath   = regexp.MustCompile(`^[A-Za-z0-9._/@+-]{1,200}$`)
)

// FixBuild is ftw-fix.json, CI's description of one fix build.
type FixBuild struct {
	Schema      int               `json:"schema"`
	Tag         string            `json:"tag"`
	ID          string            `json:"id"`
	BaseTag     string            `json:"base_tag"`
	BaseCommit  string            `json:"base_commit"`
	FixCommit   string            `json:"fix_commit"`
	StateSchema int               `json:"state_schema"`
	Files       []string          `json:"files"`
	PatchSHA256 string            `json:"patch_sha256"`
	RunURL      string            `json:"run_url"`
	SHA256      map[string]string `json:"sha256"`
	Bytes       map[string]int64  `json:"bytes"`
}

func (b FixBuild) check(tag, digest, arch string) error {
	match := fixTag.FindStringSubmatch(tag)
	if b.Schema != 1 || b.Tag != tag || match == nil || b.ID != match[2] || b.BaseTag != match[1] {
		return errors.New("ftw-fix.json does not describe this fix")
	}
	if b.SHA256[arch] != digest {
		return errors.New("ftw-fix.json does not name the requested SHA-256")
	}
	if size := b.Bytes[arch]; size <= 0 || size > maxArchiveBytes {
		return errors.New("ftw-fix.json gives no valid archive size")
	}
	if !validDigest(b.PatchSHA256) || !fixCommit.MatchString(b.BaseCommit) || !fixCommit.MatchString(b.FixCommit) {
		return errors.New("ftw-fix.json has an invalid patch hash or commit")
	}
	if len(b.Files) == 0 || len(b.Files) > MaxFixFiles {
		return errors.New("ftw-fix.json has no valid list of changed files")
	}
	for _, file := range b.Files {
		if !fixPath.MatchString(file) || strings.HasPrefix(file, "/") || strings.Contains("/"+file+"/", "/../") {
			return fmt.Errorf("ftw-fix.json names an invalid file %q", file)
		}
	}
	return nil
}

// fetchIdleTimeout ends a transfer that has received nothing for this long,
// whether it waits for the response or for more of the body. The update's
// status turns stale after five minutes of silence; a silent connection
// must fail before that, so the run that is reported failed has really
// stopped and cannot restart Core later. Tests shorten it.
var fetchIdleTimeout = time.Minute

var errFetchIdle = errors.New("no data received")

type Downloader struct {
	Manager        Manager
	ReleaseBaseURL string
	// BaseReleaseURL is where a fix's base release is published. Empty
	// uses srcfl/ftw. InstallFix reads the size of its archive there.
	BaseReleaseURL string
	// BaseCommit is the commit the running Core was built from. InstallFix
	// refuses a fix built on any other commit, so empty refuses every fix.
	BaseCommit string
	HTTPClient *http.Client
	Progress   func(copied, total int64)
	// Downloaded runs once the archive is on disk, before it is verified
	// and unpacked.
	Downloaded func()
}

// Install downloads one published tag's archive and checksum. The caller
// stages the result separately with Manager.Prepare after its data snapshot.
func (d Downloader) Install(ctx context.Context, tag string) error {
	if !ValidTag(tag) {
		return fmt.Errorf("invalid release tag %q", tag)
	}
	return d.install(ctx, tag, "", maxArchiveBytes)
}

// InstallFix downloads one fix build. Its ftw-fix.json and published
// checksum must name the SHA-256 the owner's assistant asked for, and its
// base commit must be BaseCommit, so a replaced asset or another base is
// refused before the archive is fetched. The archive may be at most twice
// its base release's, and the disk must hold it.
func (d Downloader) InstallFix(ctx context.Context, tag, digest string) (FixBuild, error) {
	var build FixBuild
	if !ValidFixTag(tag) {
		return build, fmt.Errorf("invalid fix tag %q", tag)
	}
	if !validDigest(digest) {
		return build, errors.New("invalid fix SHA-256")
	}
	arch := runtime.GOARCH
	if arch != "arm64" && arch != "amd64" {
		return build, fmt.Errorf("unsupported host architecture %s", arch)
	}
	name := "ftw-linux-" + arch + ".tar.gz"
	dir := filepath.Join(d.Manager.Root, ".downloads")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return build, err
	}
	manifest, err := os.CreateTemp(dir, ".fix-*")
	if err != nil {
		return build, err
	}
	manifestPath := manifest.Name()
	manifest.Close()
	defer os.Remove(manifestPath)
	if err := d.fetch(ctx, d.ReleaseBaseURL, tag, "ftw-fix.json", manifestPath, maxFixBuildBytes, nil); err != nil {
		return build, err
	}
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return build, err
	}
	if err := json.Unmarshal(data, &build); err != nil {
		return build, fmt.Errorf("read ftw-fix.json: %w", err)
	}
	if err := build.check(tag, digest, arch); err != nil {
		return build, err
	}
	// The base tag alone is not enough: a tag can move, and a development
	// build can carry a release's version.
	if build.BaseCommit != d.BaseCommit {
		return build, fmt.Errorf("fix %s was built on commit %s, but this Core was built from %q", tag, build.BaseCommit, d.BaseCommit)
	}
	size := build.Bytes[arch]
	baseSize, err := d.size(ctx, d.BaseReleaseURL, build.BaseTag, name)
	if err != nil {
		return build, fmt.Errorf("read the size of %s's archive: %w", build.BaseTag, err)
	}
	if size > FixArchiveGrowth*baseSize {
		return build, fmt.Errorf("the fix archive is %d bytes, more than twice %s's %d", size, build.BaseTag, baseSize)
	}
	state, err := d.Manager.Read()
	if err != nil {
		return build, err
	}
	if err := d.Manager.CheckFixSpace(state.Current, size, baseSize); err != nil {
		return build, err
	}
	return build, d.install(ctx, tag, digest, size)
}

func (d Downloader) install(ctx context.Context, tag, want string, limit int64) error {
	arch := runtime.GOARCH
	if arch != "arm64" && arch != "amd64" {
		return fmt.Errorf("unsupported host architecture %s", arch)
	}
	name := "ftw-linux-" + arch + ".tar.gz"
	dir := filepath.Join(d.Manager.Root, ".downloads")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	d.Manager.removeLeftovers(dir)
	archive, err := os.CreateTemp(dir, ".archive-*")
	if err != nil {
		return err
	}
	archivePath := archive.Name()
	archive.Close()
	defer os.Remove(archivePath)
	checksum, err := os.CreateTemp(dir, ".checksum-*")
	if err != nil {
		return err
	}
	checksumPath := checksum.Name()
	checksum.Close()
	defer os.Remove(checksumPath)
	if err := d.fetch(ctx, d.ReleaseBaseURL, tag, name+".sha256", checksumPath, 512, nil); err != nil {
		return err
	}
	if want != "" {
		published, err := readChecksum(checksumPath, name)
		if err != nil {
			return err
		}
		if published != want {
			return errors.New("the published checksum does not match the requested SHA-256")
		}
	}
	if err := d.fetch(ctx, d.ReleaseBaseURL, tag, name, archivePath, limit, d.Progress); err != nil {
		return err
	}
	if d.Downloaded != nil {
		d.Downloaded()
	}
	return d.Manager.InstallArchive(ctx, tag, archivePath, checksumPath)
}

// size reads a published asset's size without downloading it.
func (d Downloader) size(ctx context.Context, base, tag, asset string) (int64, error) {
	if base == "" {
		base = defaultReleaseBaseURL
	}
	ctx, cancel := context.WithTimeout(ctx, fetchIdleTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, strings.TrimRight(base, "/")+"/"+tag+"/"+asset, nil)
	if err != nil {
		return 0, err
	}
	client := d.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("release asset %s: HTTP %d", asset, resp.StatusCode)
	}
	if resp.ContentLength <= 0 {
		return 0, fmt.Errorf("release asset %s has no size", asset)
	}
	return resp.ContentLength, nil
}

func (d Downloader) fetch(ctx context.Context, base, tag, asset, target string, limit int64, progress func(int64, int64)) error {
	if base == "" {
		base = defaultReleaseBaseURL
	}
	url := strings.TrimRight(base, "/") + "/" + tag + "/" + asset
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idle := time.AfterFunc(fetchIdleTimeout, func() { cancel(errFetchIdle) })
	defer idle.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	client := d.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return idleError(ctx, asset, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("release asset %s: HTTP %d", asset, resp.StatusCode)
	}
	if resp.ContentLength > limit {
		return fmt.Errorf("release asset %s exceeds size limit", asset)
	}
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	var writer io.Writer = f
	if progress != nil {
		writer = &progressWriter{writer: f, total: resp.ContentLength, publish: progress}
	}
	body := &idleReader{reader: resp.Body, timer: idle}
	n, copyErr := io.Copy(writer, io.LimitReader(body, limit+1))
	if copyErr != nil {
		copyErr = idleError(ctx, asset, copyErr)
	} else if n > limit {
		copyErr = errors.New("release asset exceeds size limit")
	}
	if copyErr == nil {
		copyErr = f.Sync()
	}
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

// idleReader restarts the idle timer whenever data arrives.
type idleReader struct {
	reader io.Reader
	timer  *time.Timer
}

func (r *idleReader) Read(data []byte) (int, error) {
	n, err := r.reader.Read(data)
	if n > 0 {
		r.timer.Reset(fetchIdleTimeout)
	}
	return n, err
}

// idleError names the silence when the idle timer ended the transfer.
func idleError(ctx context.Context, asset string, err error) error {
	if errors.Is(context.Cause(ctx), errFetchIdle) {
		return fmt.Errorf("release asset %s: %w for %s", asset, errFetchIdle, fetchIdleTimeout)
	}
	return err
}

type progressWriter struct {
	writer  io.Writer
	total   int64
	copied  int64
	publish func(int64, int64)
}

func (w *progressWriter) Write(data []byte) (int, error) {
	n, err := w.writer.Write(data)
	w.copied += int64(n)
	w.publish(w.copied, w.total)
	return n, err
}
