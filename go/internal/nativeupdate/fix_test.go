package nativeupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	fixBase = "v0.131.0"
	fixTag1 = "v0.131.0-fix.a1b2c3d4"
	fixTag2 = "v0.131.0-fix.b1b2c3d4"
)

func testBuild(tag string) *FixBuild {
	return &FixBuild{Schema: 1, Tag: tag, ID: tag[len(fixBase)+len("-fix."):], BaseTag: fixBase,
		Files: []string{"go/internal/mpc/plan.go"}, PatchSHA256: string(makeDigest('c')),
		Bytes: map[string]int64{runtime.GOARCH: 1234}}
}

func TestFixTagGrammar(t *testing.T) {
	for _, tag := range []string{"v0.131.0-fix.a1b2c3d4", "v0.131.0-beta.2-fix.0123456789abcdef"} {
		if !ValidFixTag(tag) || ValidTag(tag) || !ValidSlotTag(tag) {
			t.Fatalf("%s: fix=%v release=%v slot=%v", tag, ValidFixTag(tag), ValidTag(tag), ValidSlotTag(tag))
		}
	}
	for _, tag := range []string{"v0.131.0-fix.ABCDEF", "v0.131.0-fix.abc", "v0.131.0-fix.a1b2c3d4/..", "v0.131.0-fix.", "fix.a1b2c3d4", "v0.131.0-rc.1-fix.a1b2c3d4"} {
		if ValidFixTag(tag) || ValidSlotTag(tag) {
			t.Fatalf("accepted %q", tag)
		}
	}
	if FixBase("v0.131.0-beta.2-fix.a1b2c3d4") != "v0.131.0-beta.2" || ReleaseOf(fixTag1) != fixBase || ReleaseOf(fixBase) != fixBase {
		t.Fatal("base release")
	}
}

// fixOnTrial installs the base and a fix, prepares the fix and lets the
// launcher start it, the way a trial request does.
func fixOnTrial(t *testing.T, clock *testClock, priorFailed string) Manager {
	t.Helper()
	root := t.TempDir()
	release(t, root, fixBase)
	release(t, root, fixTag1)
	m := Manager{Root: root, Now: clock.now}
	if err := m.Init(fixBase); err != nil {
		t.Fatal(err)
	}
	if priorFailed != "" {
		if err := m.change(func(s *Slots) error { s.LastFailed = priorFailed; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.PrepareFix(fixTag1, string(makeDigest('a')), 30, testBuild(fixTag1)); err != nil {
		t.Fatal(err)
	}
	if _, tag, trial, err := m.Select(); err != nil || tag != fixTag1 || !trial {
		t.Fatalf("launcher did not start the fix: %s %v %v", tag, trial, err)
	}
	return m
}

func TestFixTrialKeep(t *testing.T) {
	clock := &testClock{t: time.Unix(1_800_000_000, 0)}
	m := fixOnTrial(t, clock, "")
	fix, err := m.BeginFix(fixTag1)
	if err != nil || !fix.Until.Equal(clock.t.Add(30*time.Minute)) || fix.Base != fixBase {
		t.Fatalf("begin: %+v %v", fix, err)
	}
	if fix.ID != "a1b2c3d4" || len(fix.Files) != 1 || fix.PatchSHA256 != string(makeDigest('c')) || fix.ArchiveBytes != 1234 {
		t.Fatalf("the record does not say what the fix changes: %+v", fix)
	}
	if err := m.FixReady(fixTag1); err != nil {
		t.Fatal(err)
	}
	// Readiness never keeps a fix.
	if err := m.Commit(fixTag1); err == nil {
		t.Fatal("a fix on trial committed without the owner")
	}
	state, _ := m.Read()
	if state.Trial != fixTag1 || state.Current != fixBase {
		t.Fatalf("slots changed: %+v", state)
	}
	if err := m.KeepFix(fixTag1); err != nil {
		t.Fatal(err)
	}
	state, _ = m.Read()
	if state.Current != fixTag1 || state.Previous != fixBase || state.Trial != "" || state.Probation == nil {
		t.Fatalf("keep: %+v", state)
	}
	record, _ := m.ReadFix()
	if record.State != FixKept || record.Result != FixResultKept || record.KeptAt.IsZero() {
		t.Fatalf("record: %+v", record)
	}
	if got := startTag(t, m); got != fixTag1 {
		t.Fatalf("a kept fix did not start: %s", got)
	}
	if settled, err := m.ReconcileFix(); err != nil || settled.State != FixKept {
		t.Fatalf("reconcile moved a kept fix: %+v %v", settled, err)
	}
	if _, err := os.Stat(filepath.Join(m.Root, "releases", fixTag1)); err != nil {
		t.Fatal("kept fix files removed")
	}
}

func TestFixTrialWindowEndFallsBackAcrossRestart(t *testing.T) {
	clock := &testClock{t: time.Unix(1_800_000_000, 0)}
	m := fixOnTrial(t, clock, "v0.130.0")
	if _, err := m.BeginFix(fixTag1); err != nil {
		t.Fatal(err)
	}
	clock.t = clock.t.Add(30 * time.Minute)
	if err := m.EndFix(fixTag1, FixResultWindowEnded); err != nil {
		t.Fatal(err)
	}
	// The fix stops; the launcher starts again (a restart or a reboot).
	if got := startTag(t, m); got != fixBase {
		t.Fatalf("started %s after the window", got)
	}
	settled, err := m.ReconcileFix()
	if err != nil || settled.Result != FixResultWindowEnded || settled.State != FixEnded {
		t.Fatalf("reconcile: %+v %v", settled, err)
	}
	state, _ := m.Read()
	if state.Current != fixBase || state.LastFailed != "v0.130.0" || state.Probation != nil {
		t.Fatalf("slots after window: %+v", state)
	}
	if _, err := os.Stat(filepath.Join(m.Root, "releases", fixTag1)); !os.IsNotExist(err) {
		t.Fatalf("fix files left behind: %v", err)
	}
	// Every later start runs the base.
	if got := startTag(t, m); got != fixBase {
		t.Fatalf("second start ran %s", got)
	}
}

// A crash, a kill or a power cut during the trial leaves the fix in the
// trial slot. The launcher's next start falls back without help from the
// fix, and the base Core settles the record.
func TestFixTrialCrashFallsBack(t *testing.T) {
	clock := &testClock{t: time.Unix(1_800_000_000, 0)}
	m := fixOnTrial(t, clock, "")
	if _, err := m.BeginFix(fixTag1); err != nil {
		t.Fatal(err)
	}
	clock.t = clock.t.Add(5 * time.Minute)
	if got := startTag(t, m); got != fixBase {
		t.Fatalf("restart after a crash ran %s", got)
	}
	state, _ := m.Read()
	if state.LastFailed != fixTag1 {
		t.Fatalf("launcher fallback: %+v", state)
	}
	settled, err := m.ReconcileFix()
	if err != nil || settled.Result != FixResultStopped {
		t.Fatalf("reconcile: %+v %v", settled, err)
	}
	state, _ = m.Read()
	if state.LastFailed != "" || state.Current != fixBase {
		t.Fatalf("fix tag left in slots: %+v", state)
	}
	if err := m.KeepFix(fixTag1); err == nil {
		t.Fatal("kept a fix that no longer runs")
	}
}

func TestFixThatNeverStartedIsSettled(t *testing.T) {
	clock := &testClock{t: time.Unix(1_800_000_000, 0)}
	m := fixOnTrial(t, clock, "")
	// The fix's Core refused or died before BeginFix.
	if got := startTag(t, m); got != fixBase {
		t.Fatalf("ran %s", got)
	}
	if settled, err := m.ReconcileFix(); err != nil || settled.Result != FixResultNotStarted {
		t.Fatalf("reconcile: %+v %v", settled, err)
	}
}

func TestFixRevertedEndsTrial(t *testing.T) {
	clock := &testClock{t: time.Unix(1_800_000_000, 0)}
	m := fixOnTrial(t, clock, "")
	if _, err := m.BeginFix(fixTag1); err != nil {
		t.Fatal(err)
	}
	if err := m.EndFix(fixTag1, FixResultReverted); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(m.Root, cleanExitFile))
	if err != nil || strings.TrimSpace(string(data)) != fixBase {
		t.Fatalf("clean exit mark %q %v", data, err)
	}
	if got := startTag(t, m); got != fixBase {
		t.Fatalf("ran %s", got)
	}
	if settled, _ := m.ReconcileFix(); settled.Result != FixResultReverted {
		t.Fatalf("result %+v", settled)
	}
}

func TestPrepareFixRefusals(t *testing.T) {
	clock := &testClock{t: time.Unix(1_800_000_000, 0)}
	root := t.TempDir()
	release(t, root, fixBase)
	release(t, root, fixTag1)
	m := Manager{Root: root, Now: clock.now}
	if err := m.Init(fixBase); err != nil {
		t.Fatal(err)
	}
	if err := m.Prepare(fixTag1); err == nil {
		t.Fatal("Prepare accepted a fix")
	}
	if err := m.PrepareFix(fixTag1, string(makeDigest('b')), 30, nil); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("digest mismatch: %v", err)
	}
	if err := m.PrepareFix(fixTag1, string(makeDigest('a')), 61, nil); err == nil {
		t.Fatal("window over the limit")
	}
	receipt := `{"tag":"` + fixTag1 + `","arch":"` + runtime.GOARCH + `","archive_sha256":"` + string(makeDigest('a')) + `","state_schema":8}`
	if err := os.WriteFile(filepath.Join(root, "releases", fixTag1, receiptFile), []byte(receipt), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.PrepareFix(fixTag1, string(makeDigest('a')), 30, nil); err == nil || !strings.Contains(err.Error(), "state schema") {
		t.Fatalf("schema change: %v", err)
	}
	if record, _ := m.ReadFix(); record != nil {
		t.Fatalf("refused fix left a record: %+v", record)
	}
}

func TestKeptFixThatKeepsStoppingFallsBack(t *testing.T) {
	clock := &testClock{t: time.Unix(1_800_000_000, 0)}
	m := fixOnTrial(t, clock, "")
	if _, err := m.BeginFix(fixTag1); err != nil {
		t.Fatal(err)
	}
	if err := m.KeepFix(fixTag1); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < crashLimit; i++ {
		clock.t = clock.t.Add(time.Minute)
		if _, _, _, err := m.Select(); err != nil {
			t.Fatal(err)
		}
	}
	state, _ := m.Read()
	if state.Current != fixBase {
		t.Fatalf("probation did not fall back: %+v", state)
	}
	settled, err := m.ReconcileFix()
	if err != nil || settled.Result != FixResultFellBack {
		t.Fatalf("reconcile: %+v %v", settled, err)
	}
	if state, _ = m.Read(); state.LastFailed != "" {
		t.Fatalf("fix tag left in slots: %+v", state)
	}
}

// fixServer publishes a fix the way CI does, and its base release the way
// srcfl/ftw does. It records each request as METHOD path.
type fixServer struct {
	build     FixBuild
	archive   []byte
	checksum  []byte
	baseBytes int64
	requests  []string
}

func (f *fixServer) client() *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		f.requests = append(f.requests, r.Method+" "+r.URL.Host+r.URL.Path)
		var body []byte
		switch {
		case r.URL.Host == "base.invalid" && r.Method == http.MethodHead:
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), ContentLength: f.baseBytes}, nil
		case strings.HasSuffix(r.URL.Path, "/ftw-fix.json"):
			body, _ = json.Marshal(f.build)
		case strings.HasSuffix(r.URL.Path, ".sha256"):
			body = f.checksum
		case strings.HasSuffix(r.URL.Path, ".tar.gz"):
			body = f.archive
		default:
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(bytes.NewReader(nil))}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body))}, nil
	})}
}

func newFixServer(t *testing.T) (*fixServer, Downloader) {
	t.Helper()
	root := t.TempDir()
	release(t, root, fixBase)
	if err := (Manager{Root: root}).Init(fixBase); err != nil {
		t.Fatal(err)
	}
	archive, checksum := writeArchive(t, t.TempDir(), fixTag1)
	f := &fixServer{}
	f.archive, _ = os.ReadFile(archive)
	f.checksum, _ = os.ReadFile(checksum)
	digest := strings.Fields(string(f.checksum))[0]
	f.build = *testBuild(fixTag1)
	f.build.BaseCommit, f.build.FixCommit = strings.Repeat("1", 40), strings.Repeat("2", 40)
	f.build.SHA256 = map[string]string{runtime.GOARCH: digest}
	f.build.Bytes = map[string]int64{runtime.GOARCH: int64(len(f.archive))}
	f.baseBytes = int64(len(f.archive))
	return f, Downloader{Manager: Manager{Root: root}, ReleaseBaseURL: "https://fix.invalid",
		BaseReleaseURL: "https://base.invalid", BaseCommit: f.build.BaseCommit, HTTPClient: f.client()}
}

func TestDownloaderInstallsAFixItsBuildDescribes(t *testing.T) {
	f, d := newFixServer(t)
	digest := f.build.SHA256[runtime.GOARCH]
	build, err := d.InstallFix(context.Background(), fixTag1, digest)
	if err != nil {
		t.Fatal(err)
	}
	if build.ID != "a1b2c3d4" || build.Files[0] != "go/internal/mpc/plan.go" {
		t.Fatalf("build %+v", build)
	}
	if _, err := d.Manager.ReleaseDir(fixTag1); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(f.requests, ","), "HEAD base.invalid/"+fixBase+"/ftw-linux-"+runtime.GOARCH+".tar.gz") {
		t.Fatalf("the base archive's size was not read: %v", f.requests)
	}
	if err := d.Install(context.Background(), fixTag1); err == nil {
		t.Fatal("Install accepted a fix tag")
	}
}

func TestDownloaderRefusesAFixBeforeFetchingItsArchive(t *testing.T) {
	for name, mutate := range map[string]func(*fixServer) string{
		"another SHA-256": func(f *fixServer) string { return string(makeDigest('b')) },
		"published checksum differs": func(f *fixServer) string {
			want := f.build.SHA256[runtime.GOARCH]
			f.checksum = []byte(string(makeDigest('b')) + "  ftw-linux-" + runtime.GOARCH + ".tar.gz\n")
			return want
		},
		"build of another fix": func(f *fixServer) string { f.build.Tag = fixTag2; return f.build.SHA256[runtime.GOARCH] },
		"no file list":         func(f *fixServer) string { f.build.Files = nil; return f.build.SHA256[runtime.GOARCH] },
		"unsafe file":          func(f *fixServer) string { f.build.Files = []string{"../etc/x"}; return f.build.SHA256[runtime.GOARCH] },
		"more than twice the base": func(f *fixServer) string {
			f.baseBytes = f.build.Bytes[runtime.GOARCH]/FixArchiveGrowth - 1
			return f.build.SHA256[runtime.GOARCH]
		},
		"base size unknown": func(f *fixServer) string { f.baseBytes = 0; return f.build.SHA256[runtime.GOARCH] },
		// The same base tag on another commit, as from a moved tag.
		"another base commit": func(f *fixServer) string {
			f.build.BaseCommit = strings.Repeat("3", 40)
			return f.build.SHA256[runtime.GOARCH]
		},
		"no running commit": func(f *fixServer) string { return f.build.SHA256[runtime.GOARCH] },
	} {
		t.Run(name, func(t *testing.T) {
			f, d := newFixServer(t)
			digest := mutate(f)
			if name == "no running commit" {
				d.BaseCommit = ""
			}
			if _, err := d.InstallFix(context.Background(), fixTag1, digest); err == nil {
				t.Fatal("accepted")
			}
			for _, request := range f.requests {
				if strings.HasSuffix(request, ".tar.gz") && strings.HasPrefix(request, "GET") {
					t.Fatalf("archive fetched: %v", f.requests)
				}
			}
			if _, err := os.Stat(filepath.Join(d.Manager.Root, "releases", fixTag1)); !os.IsNotExist(err) {
				t.Fatalf("installed: %v", err)
			}
		})
	}
}

func TestFixSpaceGrowsWithTheArchive(t *testing.T) {
	for _, c := range []struct{ current, archive, base, want int64 }{
		{100, 30, 30, 30 + 100 + 100},
		{100, 20, 30, 20 + 100 + 100}, // never smaller than the current release
		{100, 60, 30, 60 + 200 + 100},
		{100, 45, 30, 45 + 150 + 100},
	} {
		if got := fixSpaceNeeded(c.current, c.archive, c.base); got != c.want {
			t.Fatalf("%+v: %d", c, got)
		}
	}
}

// KeepFix writes the slots before the record. A power cut between them
// leaves the fix current and the record running: the next start reads that
// as kept, so revert still works.
func TestFixKeptWhenItsRecordWriteWasLost(t *testing.T) {
	clock := &testClock{t: time.Unix(1_800_000_000, 0)}
	m := fixOnTrial(t, clock, "")
	if _, err := m.BeginFix(fixTag1); err != nil {
		t.Fatal(err)
	}
	if err := m.change(func(s *Slots) error { return m.commitLocked(s, fixTag1) }); err != nil {
		t.Fatal(err)
	}
	if !m.FixKept(fixTag1) {
		t.Fatal("slots say kept, FixKept says no")
	}
	if got := startTag(t, m); got != fixTag1 {
		t.Fatalf("started %s", got)
	}
	settled, err := m.ReconcileFix()
	if err != nil || settled.State != FixKept || settled.Result != FixResultKept || settled.KeptAt.IsZero() {
		t.Fatalf("reconcile: %+v %v", settled, err)
	}
	if err := m.MarkFixReverted(fixTag1); err != nil {
		t.Fatal(err)
	}
	if next, err := m.PrepareRollback(); err != nil || next != fixBase {
		t.Fatalf("rollback %q %v", next, err)
	}
}

// A newer fix's trial replaces the record. An older kept fix that is
// still previous must run again as a rollback and commit like a release.
func TestOlderKeptFixReturnsAfterANewerFix(t *testing.T) {
	clock := &testClock{t: time.Unix(1_800_000_000, 0)}
	m := fixOnTrial(t, clock, "")
	if _, err := m.BeginFix(fixTag1); err != nil {
		t.Fatal(err)
	}
	if err := m.KeepFix(fixTag1); err != nil {
		t.Fatal(err)
	}
	release(t, m.Root, fixTag2)
	if err := m.PrepareFix(fixTag2, string(makeDigest('a')), 30, testBuild(fixTag2)); err != nil {
		t.Fatal(err)
	}
	if _, tag, trial, err := m.Select(); err != nil || tag != fixTag2 || !trial {
		t.Fatalf("newer fix did not start: %s %v %v", tag, trial, err)
	}
	if _, err := m.BeginFix(fixTag2); err != nil {
		t.Fatal(err)
	}
	if err := m.KeepFix(fixTag2); err != nil {
		t.Fatal(err)
	}
	if next, err := m.PrepareRollback(); err != nil || next != fixTag1 {
		t.Fatalf("rollback %q %v", next, err)
	}
	if _, tag, trial, err := m.Select(); err != nil || tag != fixTag1 || !trial {
		t.Fatalf("older fix did not start: %s %v %v", tag, trial, err)
	}
	if onTrial, err := m.FixOnTrial(fixTag1); err != nil || onTrial {
		t.Fatalf("a returning kept fix read as a trial: %v %v", onTrial, err)
	}
	if _, err := m.BeginFix(fixTag1); err == nil {
		t.Fatal("a returning kept fix began a trial")
	}
	if err := m.Commit(fixTag1); err != nil {
		t.Fatal(err)
	}
	state, _ := m.Read()
	if state.Current != fixTag1 || state.Previous != fixTag2 {
		t.Fatalf("slots %+v", state)
	}
	if _, err := m.ReconcileFix(); err != nil {
		t.Fatal(err)
	}
	for _, tag := range []string{fixTag1, fixTag2} {
		if _, err := m.ReleaseDir(tag); err != nil {
			t.Fatalf("%s removed: %v", tag, err)
		}
	}
}

// A fix the owner said yes to does not start after a reboot or once the
// yes is a few minutes old.
func TestStalePreparedFixDoesNotStart(t *testing.T) {
	defer func(old func() string) { bootID = old }(bootID)
	for name, after := range map[string]func(*testClock){
		"too late": func(c *testClock) { c.t = c.t.Add(FixStartWindow + time.Second) },
		"rebooted": func(*testClock) { bootID = func() string { return "boot-2" } },
	} {
		t.Run(name, func(t *testing.T) {
			bootID = func() string { return "boot-1" }
			clock := &testClock{t: time.Unix(1_800_000_000, 0)}
			root := t.TempDir()
			release(t, root, fixBase)
			release(t, root, fixTag1)
			m := Manager{Root: root, Now: clock.now}
			if err := m.Init(fixBase); err != nil {
				t.Fatal(err)
			}
			if err := m.PrepareFix(fixTag1, string(makeDigest('a')), 30, nil); err != nil {
				t.Fatal(err)
			}
			if record, _ := m.ReadFix(); record.BootID != "boot-1" {
				t.Fatalf("boot not recorded: %+v", record)
			}
			after(clock)
			if got := startTag(t, m); got != fixBase {
				t.Fatalf("started %s", got)
			}
			state, _ := m.Read()
			if state.Next != "" || state.Trial != "" || state.LastFailed != "" {
				t.Fatalf("slots %+v", state)
			}
			if settled, err := m.ReconcileFix(); err != nil || settled.Result != FixResultNotStarted {
				t.Fatalf("reconcile %+v %v", settled, err)
			}
		})
	}
	// Within the window and the same boot it starts; BeginFix allows for
	// Core's start but not much more.
	bootID = func() string { return "boot-1" }
	clock := &testClock{t: time.Unix(1_800_000_000, 0)}
	m := fixOnTrial(t, clock, "")
	clock.t = clock.t.Add(FixStartWindow + 3*time.Minute)
	if _, err := m.BeginFix(fixTag1); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("a stale yes began a trial: %v", err)
	}
}
