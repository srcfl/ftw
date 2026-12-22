package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeGitHub struct {
	master   string
	pulls    []pull
	files    map[int][]string
	contexts map[string]map[string]bool
}

func (f fakeGitHub) MasterSHA() (string, error)     { return f.master, nil }
func (f fakeGitHub) Pulls() ([]pull, error)         { return f.pulls, nil }
func (f fakeGitHub) Files(pr int) ([]string, error) { return f.files[pr], nil }
func (f fakeGitHub) Contexts(sha string) (map[string]bool, error) {
	return f.contexts[sha], nil
}
func (f fakeGitHub) SetStatus(sha, context, state, description string) error { return nil }

func pr(n int, sha, repo string, draft bool) pull {
	p := pull{Number: n, Draft: draft}
	p.Head.SHA, p.Head.Repo.FullName = sha, repo
	return p
}

func TestPlanRunsWhatIsDue(t *testing.T) {
	gh := fakeGitHub{
		master: "m1",
		pulls: []pull{
			pr(1, "a1", "srcfl/ftw", false),   // control code: a fast run
			pr(2, "b1", "srcfl/ftw", false),   // docs only: nothing
			pr(3, "c1", "someone/ftw", false), // a fork: never by default
			pr(4, "d1", "srcfl/ftw", false),   // already has its status
		},
		files: map[int][]string{
			1: {"go/internal/control/dispatch.go"}, 2: {"docs/x.md"},
			3: {"go/internal/ocpp/handlers.go"}, 4: {"go/internal/loadpoint/x.go"},
		},
		contexts: map[string]map[string]bool{"d1": {ctxFast: true}},
	}
	cfg := config{Repo: "srcfl/ftw", Drafts: true, RandomAt: 2, RandomSeeds: 10}
	night := time.Date(2026, 10, 23, 3, 0, 0, 0, time.Local)
	jobs, err := plan(gh, cfg, night, "")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, j := range jobs {
		got = append(got, j.String()+" "+j.Set)
	}
	want := []string{"siterig/full on master m1 full", "siterig/fast on #1 a1 full", "siterig/random on master m1 random:"}
	if len(got) != len(want) {
		t.Fatalf("jobs %v, want %v", got, want)
	}
	for i := range want {
		if !strings.HasPrefix(got[i], want[i]) {
			t.Fatalf("job %d: %q, want %q", i, got[i], want[i])
		}
		// Only a pull request runs on the fast clock; a release rests on
		// master's run in real time.
		if fast := jobs[i].Speed != 0; fast != (jobs[i].PR != 0) {
			t.Errorf("%s: speed %d", got[i], jobs[i].Speed)
		}
	}

	// Master already tested, random already run today, before the hour.
	gh.contexts["m1"] = map[string]bool{ctxFull: true}
	jobs, _ = plan(gh, cfg, night, "2026-10-23")
	if len(jobs) != 1 || jobs[0].PR != 1 {
		t.Fatalf("second look: %v", jobs)
	}

	// The second runner leaves master alone, also while its status is due.
	gh.contexts["m1"] = nil
	cfg.PullsOnly = true
	jobs, _ = plan(gh, cfg, night, "")
	if len(jobs) != 1 || jobs[0].PR != 1 {
		t.Fatalf("pulls only: %v", jobs)
	}
	gh.contexts["m1"], cfg.PullsOnly = map[string]bool{ctxFull: true}, false

	cfg.AllowForks = true
	jobs, _ = plan(gh, cfg, night.Add(-2*time.Hour), "")
	if len(jobs) != 2 || jobs[1].PR != 3 {
		t.Fatalf("with forks allowed, before the random hour: %v", jobs)
	}
}

func TestTouchesWatched(t *testing.T) {
	for _, tc := range []struct {
		file string
		want bool
	}{
		{"go/cmd/ftw/main.go", true},
		{"go/internal/control/dispatch.go", true},
		{"go/internal/loadpoint/loadpoint.go", true},
		{"go/internal/ocpp/handlers.go", true},
		{"go/internal/telemetry/store.go", true},
		{"go/internal/drivers/lua.go", true},
		{"go/internal/mpc/mpc.go", true},
		{"go/internal/optimizercontract/contract.go", true},
		{"go/internal/config/config.go", true},
		{"go/internal/configreload/apply.go", true},
		{"go/internal/cars/cars.go", true},
		{"go/internal/sitepower/sitepower.go", true},
		{"go/internal/units/charge_steps.go", true},
		{"go/internal/gridcost/gridcost.go", true},
		{"go/internal/state/store.go", true},
		{"go/internal/events/bus.go", true},
		{"drivers/sungrow.lua", true},
		{"drivers/BUNDLED_SOURCE.json", true},
		{"optimizer/native/bundle/manifest.json", true},
		{"go/test/site/rig_test.go", true},
		{"go/test/site/runner/runner.go", true},
		{"docs/architecture.md", false},
		{"web/components/theme.css", false},
		{"go/internal/api/api.go", false},
		{"go/internal/driverrepo/repo.go", false}, // shares a prefix with drivers/, not a path
		{"go/internal/configx/x.go", false},       // shares a prefix with config/
		{"optimizer/native/src/main.rs", false},   // only the bundle ships
		{"go/cmd/ftwctl/main.go", false},          // shares a prefix with cmd/ftw/
		{"web/drivers/list.js", false},            // drivers/ only at the root
		{".changeset/a.md", false},
	} {
		if got := touchesWatched([]string{tc.file}); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.file, got, tc.want)
		}
	}
	if touchesWatched(nil) {
		t.Error("no files: watched")
	}
	if !touchesWatched([]string{"README.md", "go/internal/mpc/plan.go"}) {
		t.Error("one watched file among others: not watched")
	}
}

// TestWatchedPathsCoverImports fails when a control package starts to
// import an internal package that is not watched, so a change there would
// skip the rig.
func TestWatchedPathsCoverImports(t *testing.T) {
	const module = "github.com/srcfl/ftw/go/internal/"
	args := []string{"list", "-deps"}
	for _, p := range controlPackages {
		if !touchesWatched([]string{"go/internal/" + p + "/x.go"}) {
			t.Errorf("control package %s is not watched", p)
		}
		args = append(args, module+p)
	}
	out, err := exec.Command("go", args...).Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	for _, dep := range strings.Fields(string(out)) {
		rest, ok := strings.CutPrefix(dep, module)
		if !ok {
			continue
		}
		if !touchesWatched([]string{"go/internal/" + rest + "/x.go"}) {
			t.Errorf("%s imports %s, which is not watched", strings.Join(controlPackages, ", "), rest)
		}
	}
}

func TestDescribe(t *testing.T) {
	state, desc := describe([]byte(`[{"name":"s1-25","verdict":"pass"},{"name":"s2-16","verdict":"known"},{"name":"s9-25","verdict":"fail"}]`), 24*time.Minute)
	if state != "failure" || desc != "1 pass, 1 known, 1 fail of 3 in 24m0s: s9-25" {
		t.Fatalf("%s %q", state, desc)
	}
	state, _ = describe([]byte(`[{"name":"s1-25","verdict":"pass"},{"name":"s2-16","verdict":"known"}]`), time.Minute)
	if state != "success" {
		t.Fatalf("known only: %s", state)
	}
	if state, _ := describe(nil, time.Minute); state != "error" {
		t.Fatalf("no summary: %s", state)
	}
	long := `[` + strings.Repeat(`{"name":"a-very-long-scenario-name","verdict":"fail"},`, 9) + `{"name":"x","verdict":"fail"}]`
	if _, desc := describe([]byte(long), time.Minute); len(desc) > 140 {
		t.Fatalf("%d characters", len(desc))
	}
}

func TestPlanTakesRecentPullFirstAndNextSkipsWhatRan(t *testing.T) {
	watched := []string{"go/internal/control/dispatch.go"}
	gh := fakeGitHub{
		master:   "m1",
		pulls:    []pull{pr(3, "c3", "srcfl/ftw", false), pr(9, "c9", "srcfl/ftw", false)},
		files:    map[int][]string{9: watched, 3: watched},
		contexts: map[string]map[string]bool{"m1": {ctxFull: true}},
	}
	gh.pulls[0].UpdatedAt, gh.pulls[1].UpdatedAt = "2026-10-01T08:00:00Z", "2026-10-27T21:00:00Z"
	jobs, err := plan(gh, config{Repo: "srcfl/ftw", Drafts: true, RandomAt: -1}, time.Now(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 || jobs[0].PR != 9 || jobs[1].PR != 3 {
		t.Fatalf("jobs %v, want #9 (updated last) then #3", jobs)
	}
	ran := map[string]bool{}
	j, ok := next(jobs, ran)
	if !ok || j.PR != 9 {
		t.Fatalf("first: %v %v", j, ok)
	}
	// #9's status failed to post, so the next plan lists it again.
	ran[j.Context+" "+j.SHA] = true
	if j, ok = next(jobs, ran); !ok || j.PR != 3 {
		t.Fatalf("second: %v %v", j, ok)
	}
	ran[j.Context+" "+j.SHA] = true
	if _, ok = next(jobs, ran); ok {
		t.Fatal("a third job after both ran")
	}
}

// A pull request is tested as it would land: its head with the latest
// master in it, or not at all when the two conflict.
func TestMergeMaster(t *testing.T) {
	// From the pre-commit hook git would act on the repository being
	// committed to, not on the one below, and leave it bare.
	for _, v := range os.Environ() {
		if name, _, _ := strings.Cut(v, "="); strings.HasPrefix(name, "GIT_") {
			t.Setenv(name, "") // restores it after the test
			os.Unsetenv(name)
		}
	}
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if err := run(dir, "git", append([]string{"-c", "user.name=t", "-c", "user.email=t@localhost"}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(name, text string) {
		t.Helper()
		write(name, text)
		git("add", name)
		git("commit", "--quiet", "-m", name)
	}
	git("init", "--quiet")
	commit("rig", "old\n")
	git("branch", "clean")
	git("branch", "conflict")
	commit("rig", "new\n")
	git("update-ref", "refs/remotes/origin/master", "HEAD")

	git("checkout", "--quiet", "--detach", "clean")
	commit("change", "x\n")
	with, err := mergeMaster(dir)
	if err != nil || !strings.HasPrefix(with, ", with master ") {
		t.Fatalf("%q %v", with, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "rig")); string(b) != "new\n" {
		t.Errorf("the rig is %q, want master's", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "change")); err != nil {
		t.Errorf("the pull request's change is gone: %v", err)
	}

	git("checkout", "--quiet", "--detach", "conflict")
	commit("rig", "other\n")
	if with, err := mergeMaster(dir); err == nil {
		t.Errorf("a conflict merged: %q", with)
	}
}
