package selfupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/nativeupdate"
)

const testFix = "v0.134.0-fix.a1b2c3d4"

// A fix is published elsewhere, but a list that names one must not
// change what a channel offers.
func TestChannelsNeverChooseAFix(t *testing.T) {
	releases := fakeReleasesServer(t, nil,
		fakeRelease{tag: "v0.135.0-fix.a1b2c3d4", prerelease: true},
		fakeRelease{tag: "v0.135.0-beta.1-fix.a1b2c3d4", prerelease: true},
		fakeRelease{tag: "v0.135.0-fix.b1b2c3d4"},
		fakeRelease{tag: "v0.134.0"},
	)
	for _, channel := range []Channel{ChannelStable, ChannelBeta} {
		c := newCheckerOnFakes(t, "v0.133.0", releases, newMemStore())
		if err := c.SetChannel(channel); err != nil {
			t.Fatal(err)
		}
		info, err := c.Check(context.Background(), true)
		if err != nil {
			t.Fatal(err)
		}
		if info.Latest != "v0.134.0" {
			t.Fatalf("%s chose %q", channel, info.Latest)
		}
	}
	c := New(Config{CurrentVersion: "v0.133.0", NativeRoot: t.TempDir(), NativeRestart: func() error { return nil }}, newMemStore())
	if err := c.TriggerUpdate(context.Background(), "v0.135.0-fix.a1b2c3d4", time.Time{}); err == nil {
		t.Fatal("an update installed a fix tag")
	}
}

// A running fix compares as the release it was built from: the same
// release is no update, a newer one is.
func TestAFixComparesAsItsBase(t *testing.T) {
	same := fakeReleasesServer(t, nil, fakeRelease{tag: "v0.134.0-beta.2", prerelease: true})
	c := newCheckerOnFakes(t, "v0.134.0-beta.2-fix.a1b2c3d4", same, newMemStore())
	if c.Info().Channel != ChannelBeta {
		t.Fatalf("channel %q", c.Info().Channel)
	}
	if info, err := c.Check(context.Background(), true); err != nil || info.UpdateAvailable {
		t.Fatalf("the base offered as an update: %+v %v", info, err)
	}
	newer := fakeReleasesServer(t, nil, fakeRelease{tag: "v0.134.0-beta.3", prerelease: true})
	c = newCheckerOnFakes(t, "v0.134.0-beta.2-fix.a1b2c3d4", newer, newMemStore())
	if info, err := c.Check(context.Background(), true); err != nil || !info.UpdateAvailable {
		t.Fatalf("newer release not offered: %+v %v", info, err)
	}
}

func fixArchive(t *testing.T, version string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, data := range map[string]string{
		"ftw": "binary", "web/index.html": "web", "drivers/BUNDLED_SOURCE.json": "{}",
		"optimizer/native/bundle/manifest.json": "{}",
		"release-version.json":                  fmt.Sprintf(`{"version":%q,"arch":%q,"state_schema":7}`, version, runtime.GOARCH),
	} {
		mode := int64(0o644)
		if name == "ftw" {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

// fixBox is a native root running base, with a server that publishes the
// fix the way CI does.
func fixBox(t *testing.T, fixTrials bool) (*Checker, nativeupdate.Manager, string, *int) {
	t.Helper()
	root := t.TempDir()
	manager := nativeupdate.Manager{Root: root}
	base := nativeupdate.ReleaseOf(testFix)
	archive, digest := fixArchive(t, base)
	dir := t.TempDir()
	name := "ftw-linux-" + runtime.GOARCH + ".tar.gz"
	archivePath, checksumPath := filepath.Join(dir, name), filepath.Join(dir, name+".sha256")
	if err := os.WriteFile(archivePath, archive, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(checksumPath, []byte(digest+"  "+name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := manager.InstallArchive(context.Background(), base, archivePath, checksumPath); err != nil {
		t.Fatal(err)
	}
	if err := manager.Init(base); err != nil {
		t.Fatal(err)
	}
	fix, fixDigest := fixArchive(t, testFix)
	build, _ := json.Marshal(nativeupdate.FixBuild{Schema: 1, Tag: testFix, ID: "a1b2c3d4", BaseTag: base,
		BaseCommit: strings.Repeat("1", 40), FixCommit: strings.Repeat("2", 40),
		Files: []string{"go/internal/mpc/plan.go"}, PatchSHA256: strings.Repeat("c", 64),
		SHA256: map[string]string{runtime.GOARCH: fixDigest}, Bytes: map[string]int64{runtime.GOARCH: int64(len(fix))}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fix/" + testFix + "/" + name:
			_, _ = w.Write(fix)
		case "/fix/" + testFix + "/" + name + ".sha256":
			_, _ = fmt.Fprintf(w, "%s  %s\n", fixDigest, name)
		case "/fix/" + testFix + "/ftw-fix.json":
			_, _ = w.Write(build)
		case "/release/" + base + "/" + name:
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	restarts := 0
	c := New(Config{CurrentVersion: base, CurrentCommit: strings.Repeat("1", 40), NativeRoot: root, FixTrials: fixTrials,
		FixReleaseURL: srv.URL + "/fix", NativeReleaseURL: srv.URL + "/release",
		StatusPath:    filepath.Join(root, "update-status.json"),
		NativeRestart: func() error { restarts++; return nil }}, newMemStore())
	return c, manager, fixDigest, &restarts
}

func TestTryFixStagesAVerifiedFixAndRestarts(t *testing.T) {
	c, _, digest, restarts := fixBox(t, true)
	var phases []string
	err := c.StageFix(context.Background(), testFix, digest, 30, func() error { return nil },
		func(phase string, _, _ int64) {
			if len(phases) == 0 || phases[len(phases)-1] != phase {
				phases = append(phases, phase)
			}
		})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.StartFix(testFix); err != nil {
		t.Fatal(err)
	}
	slots, fix, _ := c.FixState()
	if slots.Next != testFix || fix.State != nativeupdate.FixPrepared || *restarts != 1 {
		t.Fatalf("slots %+v fix %+v restarts %d", slots, fix, *restarts)
	}
	if fix.ID != "a1b2c3d4" || len(fix.Files) != 1 || fix.PatchSHA256 != strings.Repeat("c", 64) {
		t.Fatalf("the record does not say what the fix changes: %+v", fix)
	}
	if strings.Join(phases, ",") != "downloading,checking" {
		t.Fatalf("phases %v", phases)
	}
	// Status reads must not report an update for the fix.
	if st := c.Status(); st.State == "restarting" && st.Target == testFix {
		t.Fatalf("fix written as an update: %+v", st)
	}
}

func TestTryFixRefusals(t *testing.T) {
	c, _, digest, _ := fixBox(t, false)
	if err := c.StageFix(context.Background(), testFix, digest, 30, func() error { return nil }, nil); !errors.Is(err, ErrFixTrialsUnsupported) {
		t.Fatalf("no launcher feature: %v", err)
	}
	if err := New(Config{CurrentVersion: "v0.134.0", FixTrials: true}, newMemStore()).FixTrialsSupported(); err == nil {
		t.Fatal("a non-native install supports fix trials")
	}
	c, _, digest, restarts := fixBox(t, true)
	if err := c.StageFix(context.Background(), testFix, strings.Repeat("b", 64), 30, func() error { return nil }, nil); err == nil {
		t.Fatal("a SHA-256 mismatch was accepted")
	}
	revoked := errors.New("grant revoked")
	if err := c.StageFix(context.Background(), testFix, digest, 30, func() error { return revoked }, nil); !errors.Is(err, revoked) {
		t.Fatalf("recheck: %v", err)
	}
	slots, fix, _ := c.FixState()
	if slots.Next != "" || fix != nil || *restarts != 0 {
		t.Fatalf("a refused fix was staged: %+v %+v %d", slots, fix, *restarts)
	}
}

func TestKeepAndRevertAFix(t *testing.T) {
	c, manager, digest, restarts := fixBox(t, true)
	if err := c.StageFix(context.Background(), testFix, digest, 30, func() error { return nil }, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := manager.Select(); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.BeginFix(testFix); err != nil {
		t.Fatal(err)
	}
	if err := c.KeepFix(testFix); err != nil {
		t.Fatal(err)
	}
	slots, fix, _ := c.FixState()
	if slots.Current != testFix || fix.State != nativeupdate.FixKept {
		t.Fatalf("keep: %+v %+v", slots, fix)
	}
	previous, err := c.RevertFix(testFix)
	if err != nil || previous != nativeupdate.ReleaseOf(testFix) || *restarts != 0 {
		t.Fatalf("revert a kept fix: %q %v restarts=%d", previous, err, *restarts)
	}
	slots, fix, _ = c.FixState()
	if slots.Next != previous || fix.Result != nativeupdate.FixResultReverted {
		t.Fatalf("revert: %+v %+v", slots, fix)
	}
	if _, err := c.RevertFix(previous); err == nil {
		t.Fatal("reverted a release")
	}
}

func TestStageFixRefusesAFixFromAnotherRelease(t *testing.T) {
	c, _, digest, _ := fixBox(t, true)
	if err := c.StageFix(context.Background(), "v0.133.0-fix.a1b2c3d4", digest, 30, func() error { return nil }, nil); err == nil || !strings.Contains(err.Error(), "built from v0.133.0") {
		t.Fatalf("other base: %v", err)
	}
}

// The fix must be built on the exact commit that runs, not only the same
// release tag, and a build that names no clean commit tries no fix.
func TestStageFixRefusesAFixBuiltOnAnotherCommit(t *testing.T) {
	for name, commit := range map[string]string{
		"another commit": strings.Repeat("4", 40),
		"no commit":      "",
	} {
		t.Run(name, func(t *testing.T) {
			c, _, digest, restarts := fixBox(t, true)
			c.cfg.CurrentCommit = commit
			copied := false
			c.cfg.FixSettings = func(string) error { copied = true; return nil }
			err := c.StageFix(context.Background(), testFix, digest, 30, func() error { return nil }, nil)
			if err == nil || !strings.Contains(err.Error(), "commit") {
				t.Fatalf("staged: %v", err)
			}
			slots, fix, _ := c.FixState()
			if slots.Next != "" || fix != nil || copied || *restarts != 0 {
				t.Fatalf("slots %+v fix %+v copied %v", slots, fix, copied)
			}
			if _, err := os.Stat(filepath.Join(c.cfg.NativeRoot, "releases", testFix)); !os.IsNotExist(err) {
				t.Fatalf("installed: %v", err)
			}
		})
	}
}

// The settings copy comes before staging; without it no trial starts.
func TestStageFixCopiesTheSettingsFirst(t *testing.T) {
	c, _, digest, _ := fixBox(t, true)
	var copied []string
	c.cfg.FixSettings = func(tag string) error { copied = append(copied, tag); return errors.New("disk full") }
	if err := c.StageFix(context.Background(), testFix, digest, 30, func() error { return nil }, nil); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("staged without a settings copy: %v", err)
	}
	slots, fix, _ := c.FixState()
	if slots.Next != "" || fix != nil || len(copied) != 1 || copied[0] != testFix {
		t.Fatalf("slots %+v fix %+v copied %v", slots, fix, copied)
	}
	c.cfg.FixSettings = func(string) error { return nil }
	if err := c.StageFix(context.Background(), testFix, digest, 30, func() error { return nil }, nil); err != nil {
		t.Fatal(err)
	}
}

// Keep answers yes once the slots say kept, even when old releases stay.
func TestKeepFixSucceedsWhenOnlyThePruneFails(t *testing.T) {
	c, manager, digest, _ := fixBox(t, true)
	if err := c.StageFix(context.Background(), testFix, digest, 30, func() error { return nil }, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := manager.Select(); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.BeginFix(testFix); err != nil {
		t.Fatal(err)
	}
	// A damaged previous release makes Prune refuse.
	base := nativeupdate.ReleaseOf(testFix)
	if err := os.Remove(filepath.Join(manager.Root, "releases", base, "web", "index.html")); err != nil {
		t.Fatal(err)
	}
	if err := c.KeepFix(testFix); err != nil {
		t.Fatalf("keep failed after it committed: %v", err)
	}
	if slots, fix, _ := c.FixState(); slots.Current != testFix || fix.State != nativeupdate.FixKept {
		t.Fatalf("keep: %+v %+v", slots, fix)
	}
}

// A kept fix whose record a later fix replaced still reverts.
func TestRevertAKeptFixWhoseRecordWasReplaced(t *testing.T) {
	c, manager, digest, _ := fixBox(t, true)
	if err := c.StageFix(context.Background(), testFix, digest, 30, func() error { return nil }, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := manager.Select(); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.BeginFix(testFix); err != nil {
		t.Fatal(err)
	}
	if err := c.KeepFix(testFix); err != nil {
		t.Fatal(err)
	}
	other := `{"tag":"v0.134.0-fix.zzzzzzzz","state":"ended","result":"not_started"}`
	if err := os.WriteFile(filepath.Join(manager.Root, "fix-trial.json"), []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	previous, err := c.RevertFix(testFix)
	if err != nil || previous != nativeupdate.ReleaseOf(testFix) {
		t.Fatalf("revert: %q %v", previous, err)
	}
}
