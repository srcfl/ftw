package nativeupdate

import (
	"bytes"
	"context"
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
)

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
	if err := m.PrepareFix(fixTag1, string(makeDigest('a')), 30); err != nil {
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
	if record.State != FixKept || record.Result != FixResultKept {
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
	if err := m.PrepareFix(fixTag1, string(makeDigest('b')), 30); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("digest mismatch: %v", err)
	}
	if err := m.PrepareFix(fixTag1, string(makeDigest('a')), 61); err == nil {
		t.Fatal("window over the limit")
	}
	receipt := `{"tag":"` + fixTag1 + `","arch":"` + runtime.GOARCH + `","archive_sha256":"` + string(makeDigest('a')) + `","state_schema":8}`
	if err := os.WriteFile(filepath.Join(root, "releases", fixTag1, receiptFile), []byte(receipt), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.PrepareFix(fixTag1, string(makeDigest('a')), 30); err == nil || !strings.Contains(err.Error(), "state schema") {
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

func TestDownloaderRefusesAFixWhosePublishedChecksumDiffers(t *testing.T) {
	root := t.TempDir()
	archive, checksum := writeArchive(t, root, fixTag1)
	archiveData, _ := os.ReadFile(archive)
	checksumData, _ := os.ReadFile(checksum)
	var requests []string
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.URL.Path)
		body := checksumData
		if strings.HasSuffix(r.URL.Path, ".tar.gz") {
			body = archiveData
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body))}, nil
	})}
	d := Downloader{Manager: Manager{Root: root}, ReleaseBaseURL: "https://test.invalid", HTTPClient: client}
	if err := d.InstallFix(context.Background(), fixTag1, string(makeDigest('b'))); err == nil || !strings.Contains(err.Error(), "requested SHA-256") {
		t.Fatalf("mismatch accepted: %v", err)
	}
	if len(requests) != 1 {
		t.Fatalf("archive fetched after a checksum mismatch: %v", requests)
	}
	if err := d.Install(context.Background(), fixTag1); err == nil {
		t.Fatal("Install accepted a fix tag")
	}
	want := strings.Fields(string(checksumData))[0]
	if err := d.InstallFix(context.Background(), fixTag1, want); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Manager.ReleaseDir(fixTag1); err != nil {
		t.Fatal(err)
	}
}
