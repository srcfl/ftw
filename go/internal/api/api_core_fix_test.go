package api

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
	"sync/atomic"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/nativeupdate"
	"github.com/srcfl/ftw/go/internal/selfupdate"
	"github.com/srcfl/ftw/go/protocol"
)

const (
	apiFixBase = "v0.140.0"
	apiFixTag  = "v0.140.0-fix.a1b2c3d4"
)

func apiFixArchive(t *testing.T, version string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, data := range map[string]string{
		"ftw": "binary", "web/index.html": "web", "drivers/BUNDLED_SOURCE.json": "{}",
		"optimizer/native/bundle/manifest.json": "{}",
		"release-version.json":                  fmt.Sprintf(`{"version":%q,"arch":%q,"state_schema":7}`, version, runtime.GOARCH),
	} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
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

type fixRig struct {
	srv      *Server
	root     string
	digest   string
	restarts *atomic.Int32
}

// newFixRig is a native box on apiFixBase with a server that publishes
// apiFixTag. running names the Core that answers.
func newFixRig(t *testing.T, running string, fixTrials bool) fixRig {
	t.Helper()
	root := t.TempDir()
	manager := nativeupdate.Manager{Root: root}
	name := "ftw-linux-" + runtime.GOARCH + ".tar.gz"
	install := func(tag string) string {
		archive, digest := apiFixArchive(t, tag)
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, name), archive, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name+".sha256"), []byte(digest+"  "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := manager.InstallArchive(context.Background(), tag, filepath.Join(dir, name), filepath.Join(dir, name+".sha256")); err != nil {
			t.Fatal(err)
		}
		return digest
	}
	install(apiFixBase)
	if err := manager.Init(apiFixBase); err != nil {
		t.Fatal(err)
	}
	base, _ := apiFixArchive(t, apiFixBase)
	fix, digest := apiFixArchive(t, apiFixTag)
	build, _ := json.Marshal(nativeupdate.FixBuild{Schema: 1, Tag: apiFixTag, ID: "a1b2c3d4", BaseTag: apiFixBase,
		BaseCommit: strings.Repeat("1", 40), FixCommit: strings.Repeat("2", 40),
		Files: []string{"go/internal/mpc/plan.go"}, PatchSHA256: strings.Repeat("c", 64),
		SHA256: map[string]string{runtime.GOARCH: digest}, Bytes: map[string]int64{runtime.GOARCH: int64(len(fix))}})
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fix/" + apiFixTag + "/" + name:
			_, _ = w.Write(fix)
		case "/fix/" + apiFixTag + "/" + name + ".sha256":
			_, _ = fmt.Fprintf(w, "%s  %s\n", digest, name)
		case "/fix/" + apiFixTag + "/ftw-fix.json":
			_, _ = w.Write(build)
		case "/release/" + apiFixBase + "/" + name:
			_, _ = w.Write(base)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(files.Close)
	restarts := &atomic.Int32{}
	checker := selfupdate.New(selfupdate.Config{CurrentVersion: running, CurrentCommit: strings.Repeat("1", 40),
		NativeRoot: root, FixTrials: fixTrials, FixReleaseURL: files.URL + "/fix", NativeReleaseURL: files.URL + "/release", StatusPath: filepath.Join(root, "update-status.json"),
		NativeRestart: func() error { restarts.Add(1); return nil }}, nil)
	return fixRig{srv: New(&Deps{SelfUpdate: checker, Version: running}), root: root, digest: digest, restarts: restarts}
}

func coreFixCall(t *testing.T, s *Server, body map[string]any, guard func() error, scopes ...string) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(scopes) == 0 {
		scopes = []string{protocol.ScopeSetupWrite}
	}
	w := httptest.NewRecorder()
	s.ServeAgentSetup(w, agentReadRequest("/api/setup/draft", scopes...), protocol.MsgSetupEdit, protocol.SetupCall{CoreFix: raw}, guard)
	var result map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err, w.Body.String())
	}
	return w.Code, result
}

func allow() error { return nil }

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCoreFixTrialStagesAndRestarts(t *testing.T) {
	rig := newFixRig(t, apiFixBase, true)
	code, result := coreFixCall(t, rig.srv, map[string]any{"action": "trial", "tag": apiFixTag, "sha256": rig.digest, "confirmed": true}, allow)
	if code != http.StatusOK || result["accepted"] != true || result["minutes"] != float64(30) {
		t.Fatalf("%d %v", code, result)
	}
	waitFor(t, "the restart", func() bool { return rig.restarts.Load() == 1 })
	slots, err := (nativeupdate.Manager{Root: rig.root}).Read()
	if err != nil || slots.Next != apiFixTag {
		t.Fatalf("slots %+v %v", slots, err)
	}
	_, status := coreFixCall(t, rig.srv, map[string]any{"action": "status"}, allow)
	if status["supported"] != true || status["fix"].(map[string]any)["state"] != nativeupdate.FixPrepared ||
		status["job"].(map[string]any)["phase"] != "restarting" {
		t.Fatalf("status %v", status)
	}
	// The owner reads what the fix changes before keeping it.
	if record := status["fix"].(map[string]any); record["patch_sha256"] != strings.Repeat("c", 64) ||
		fmt.Sprint(record["files"]) != "[go/internal/mpc/plan.go]" || record["id"] != "a1b2c3d4" {
		t.Fatalf("fix record %v", record)
	}
}

func TestCoreFixTrialRefusals(t *testing.T) {
	rig := newFixRig(t, apiFixBase, true)
	trial := map[string]any{"action": "trial", "tag": apiFixTag, "sha256": rig.digest, "confirmed": true}
	if code, _ := coreFixCall(t, rig.srv, trial, allow, protocol.ScopeDiagRun); code != http.StatusForbidden {
		t.Fatalf("without setup scope: %d", code)
	}
	unconfirmed := map[string]any{"action": "trial", "tag": apiFixTag, "sha256": rig.digest}
	if code, result := coreFixCall(t, rig.srv, unconfirmed, allow); code != http.StatusBadRequest || result["error"] == nil {
		t.Fatalf("unconfirmed: %d %v", code, result)
	}
	revoked := func() error { return errors.New("revoked") }
	if code, _ := coreFixCall(t, rig.srv, trial, revoked); code != http.StatusForbidden {
		t.Fatalf("revoked grant: %d", code)
	}
	other := map[string]any{"action": "trial", "tag": "v0.139.0-fix.a1b2c3d4", "sha256": rig.digest, "confirmed": true}
	if code, result := coreFixCall(t, rig.srv, other, allow); code != http.StatusConflict || result["code"] != "base_mismatch" {
		t.Fatalf("other base: %d %v", code, result)
	}
	long := map[string]any{"action": "trial", "tag": apiFixTag, "sha256": rig.digest, "minutes": 61, "confirmed": true}
	if code, _ := coreFixCall(t, rig.srv, long, allow); code != http.StatusBadRequest {
		t.Fatalf("long window: %d", code)
	}
	if rig.restarts.Load() != 0 {
		t.Fatal("a refused trial restarted Core")
	}
}

// A grant revoked while the fix downloads stops it before it is staged.
func TestCoreFixTrialRechecksTheGrantBeforeStaging(t *testing.T) {
	rig := newFixRig(t, apiFixBase, true)
	var checks atomic.Int32
	code, _ := coreFixCall(t, rig.srv, map[string]any{"action": "trial", "tag": apiFixTag, "sha256": rig.digest, "confirmed": true}, func() error {
		// The checks during the request pass; the one after the download fails.
		if checks.Add(1) <= 2 {
			return nil
		}
		return errors.New("revoked")
	})
	if code != http.StatusOK {
		t.Fatalf("trial: %d", code)
	}
	waitFor(t, "the job to end", func() bool {
		rig.srv.coreFix.mu.Lock()
		defer rig.srv.coreFix.mu.Unlock()
		return rig.srv.coreFix.job != nil && rig.srv.coreFix.job.Phase == "failed"
	})
	slots, _ := (nativeupdate.Manager{Root: rig.root}).Read()
	if slots.Next != "" || rig.restarts.Load() != 0 {
		t.Fatalf("staged after the grant ended: %+v restarts=%d", slots, rig.restarts.Load())
	}
}

func TestCoreFixRefusedOffANativeInstall(t *testing.T) {
	for name, srv := range map[string]*Server{
		"no self-update":         New(&Deps{Version: apiFixBase}),
		"old launcher or Docker": newFixRig(t, apiFixBase, false).srv,
	} {
		t.Run(name, func(t *testing.T) {
			code, result := coreFixCall(t, srv, map[string]any{"action": "trial", "tag": apiFixTag, "sha256": string(bytes.Repeat([]byte("a"), 64)), "confirmed": true}, allow)
			if code != http.StatusConflict || result["code"] != "unsupported" {
				t.Fatalf("%d %v", code, result)
			}
			_, status := coreFixCall(t, srv, map[string]any{"action": "status"}, allow)
			if status["supported"] != false || status["unsupported"] == "" {
				t.Fatalf("status %v", status)
			}
		})
	}
}

// fixRunning puts the rig's box in the state the fix's own Core sees.
func fixRunning(t *testing.T, root string, ready bool) {
	t.Helper()
	m := nativeupdate.Manager{Root: root}
	archive, digest := apiFixArchive(t, apiFixTag)
	dir := t.TempDir()
	name := "ftw-linux-" + runtime.GOARCH + ".tar.gz"
	_ = os.WriteFile(filepath.Join(dir, name), archive, 0o644)
	_ = os.WriteFile(filepath.Join(dir, name+".sha256"), []byte(digest+"  "+name+"\n"), 0o644)
	if err := m.InstallArchive(context.Background(), apiFixTag, filepath.Join(dir, name), filepath.Join(dir, name+".sha256")); err != nil {
		t.Fatal(err)
	}
	if err := m.PrepareFix(apiFixTag, digest, 30, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m.Select(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.BeginFix(apiFixTag); err != nil {
		t.Fatal(err)
	}
	if ready {
		if err := m.FixReady(apiFixTag); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCoreFixKeep(t *testing.T) {
	rig := newFixRig(t, apiFixTag, true)
	fixRunning(t, rig.root, false)
	keep := map[string]any{"action": "keep", "tag": apiFixTag, "confirmed": true}
	if code, _ := coreFixCall(t, rig.srv, map[string]any{"action": "keep", "tag": apiFixTag}, allow); code != http.StatusBadRequest {
		t.Fatalf("unconfirmed keep: %d", code)
	}
	if code, result := coreFixCall(t, rig.srv, keep, allow); code != http.StatusConflict || result["code"] != "not_ready" {
		t.Fatalf("keep before readiness: %d %v", code, result)
	}
	if err := (nativeupdate.Manager{Root: rig.root}).FixReady(apiFixTag); err != nil {
		t.Fatal(err)
	}
	if code, _ := coreFixCall(t, rig.srv, keep, func() error { return errors.New("revoked") }); code != http.StatusForbidden {
		t.Fatalf("keep without the grant: %d", code)
	}
	if code, result := coreFixCall(t, rig.srv, keep, allow); code != http.StatusOK || result["kept"] != true || result["previous"] != apiFixBase {
		t.Fatalf("keep: %d %v", code, result)
	}
	slots, _ := (nativeupdate.Manager{Root: rig.root}).Read()
	if slots.Current != apiFixTag || slots.Previous != apiFixBase {
		t.Fatalf("slots %+v", slots)
	}
}

func TestCoreFixRevertFromTheOwnerRoute(t *testing.T) {
	rig := newFixRig(t, apiFixTag, true)
	fixRunning(t, rig.root, true)
	w := httptest.NewRecorder()
	rig.srv.handleVersionFixRevert(w, httptest.NewRequest(http.MethodPost, "/api/version/fix/revert", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("revert: %d %s", w.Code, w.Body.String())
	}
	waitFor(t, "the restart", func() bool { return rig.restarts.Load() == 1 })
	slots, _ := (nativeupdate.Manager{Root: rig.root}).Read()
	record, _ := (nativeupdate.Manager{Root: rig.root}).ReadFix()
	if slots.Trial != "" || slots.Current != apiFixBase || record.Result != nativeupdate.FixResultReverted {
		t.Fatalf("slots %+v record %+v", slots, record)
	}
	w = httptest.NewRecorder()
	rig.srv.handleVersionFix(w, httptest.NewRequest(http.MethodGet, "/api/version/fix", nil))
	var view coreFixView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || view.Running != apiFixTag || view.Release != apiFixBase || view.Fix == nil {
		t.Fatalf("view %s %v", w.Body.String(), err)
	}
}
