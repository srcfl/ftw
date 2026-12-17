package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/cloudlink"
)

// resetTestCloud is the FTW Cloud link as a reset sees it: linked, and
// gone a moment after it is asked to end, or never.
type resetTestCloud struct {
	mu      sync.Mutex
	link    string
	ended   []string
	forgets bool
	endErr  error
}

func (c *resetTestCloud) Status() cloudlink.Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return cloudlink.Status{Link: c.link}
}

func (c *resetTestCloud) End(by string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ended = append(c.ended, by)
	if c.endErr != nil {
		return c.endErr
	}
	c.link = "ending"
	if c.forgets {
		go func() {
			time.Sleep(20 * time.Millisecond)
			c.mu.Lock()
			c.link = "off"
			c.mu.Unlock()
		}()
	}
	return nil
}

// home fills dir as a box that has run for a while.
func home(t *testing.T, dir string) {
	t.Helper()
	for name, body := range map[string]string{
		"config.yaml": "site: {}\n", "state.db": "db", "state.db-wal": "wal", "applink.json": "{}",
		"cloud.key": "key", "nova.key": "key", claimLinkFile: "on\n",
		"drivers/mine.lua": "-- a driver", "driver-repository/active/a.lua": "-- one more",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func names(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func TestFactoryResetAsksCloudToForgetThenIsCertain(t *testing.T) {
	dir := t.TempDir()
	home(t, dir)
	cloud := &resetTestCloud{link: "on", forgets: true}
	restarted := 0
	reset := factoryReset{dir: dir, native: true, cloud: cloud, restart: func() { restarted++ }, wait: 2 * time.Second}
	restart, err := reset.request(context.Background(), "a test")
	if err != nil {
		t.Fatal(err)
	}
	if len(cloud.ended) != 1 || cloud.Status().Link != "off" {
		t.Fatalf("FTW Cloud: asked %v, link %s", cloud.ended, cloud.Status().Link)
	}
	// Certain, and nothing gone yet: the home goes at the next start.
	if got := names(t, dir); !strings.Contains(got, factoryResetMarker) || !strings.Contains(got, "state.db") {
		t.Fatalf("after the ask: %s", got)
	}
	if restarted != 0 {
		t.Fatal("the run ended by itself")
	}
	restart()
	if restarted != 1 {
		t.Fatalf("restarted %d times", restarted)
	}

	// The next start: everything goes but the installer's answer.
	wiped, err := finishFactoryReset(dir)
	if err != nil || !wiped {
		t.Fatalf("wiped %v, %v", wiped, err)
	}
	if got := names(t, dir); got != claimLinkFile {
		t.Fatalf("left in the data directory: %s", got)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, claimLinkFile)); string(raw) != "on\n" {
		t.Fatalf("the installer's answer reads %q", raw)
	}
	// And the start after that is an ordinary one.
	if wiped, err := finishFactoryReset(dir); err != nil || wiped {
		t.Fatalf("a second start: wiped %v, %v", wiped, err)
	}
}

func TestFactoryResetGoesAheadWithoutCloud(t *testing.T) {
	for name, cloud := range map[string]*resetTestCloud{
		"FTW Cloud never answers":  {link: "on"},
		"the link will not end":    {link: "on", endErr: errors.New("disk full")},
		"the box was never linked": {link: "off"},
	} {
		dir := t.TempDir()
		home(t, dir)
		reset := factoryReset{dir: dir, native: true, cloud: cloud, restart: func() {}, wait: 50 * time.Millisecond}
		if _, err := reset.request(context.Background(), "a test"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(dir, factoryResetMarker)); err != nil {
			t.Fatalf("%s: no marker: %v", name, err)
		}
		if cloud.link == "off" && len(cloud.ended) != 0 {
			t.Fatalf("%s: asked FTW Cloud to end a link there is not", name)
		}
	}
	// No FTW Cloud at all.
	dir := t.TempDir()
	if _, err := (factoryReset{dir: dir, native: true, restart: func() {}}).request(context.Background(), "a test"); err != nil {
		t.Fatal(err)
	}
}

func TestFactoryResetIsRefusedWhereTheDirectoryIsNotTheBoxsOwn(t *testing.T) {
	dir := t.TempDir()
	home(t, dir)
	ctx := context.Background()
	// Not installed with release slots: a developer's run, or an old layout.
	if _, err := (factoryReset{dir: dir, restart: func() {}}).request(ctx, "a test"); !errors.Is(err, errNoFactoryReset) {
		t.Fatalf("without release slots: %v", err)
	}
	// A run nobody can restart.
	if _, err := (factoryReset{dir: dir, native: true}).request(ctx, "a test"); !errors.Is(err, errNoFactoryReset) {
		t.Fatalf("without a restart: %v", err)
	}
	// A source checkout, a relative path and the root.
	checkout := t.TempDir()
	home(t, checkout)
	if err := os.WriteFile(filepath.Join(checkout, "go.mod"), []byte("module x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{checkout, ".", "data", "/"} {
		if _, err := (factoryReset{dir: bad, native: true, restart: func() {}}).request(ctx, "a test"); err == nil {
			t.Fatalf("%q: a reset was taken", bad)
		}
	}
	for _, d := range []string{dir, checkout} {
		if _, err := os.Stat(filepath.Join(d, factoryResetMarker)); err == nil {
			t.Fatalf("%s: a refused reset left its marker", d)
		}
	}

	// A marker someone put in a checkout empties nothing, and is said once.
	if err := os.WriteFile(filepath.Join(checkout, factoryResetMarker), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if wiped, err := finishFactoryReset(checkout); err == nil || wiped {
		t.Fatalf("a checkout: wiped %v, %v", wiped, err)
	}
	if got := names(t, checkout); !strings.Contains(got, "state.db") || strings.Contains(got, factoryResetMarker) {
		t.Fatalf("the checkout now holds: %s", got)
	}
}

func TestFactoryResetFinishesAfterAPowerCut(t *testing.T) {
	// The marker is on the disk and the wipe was cut short: some of the
	// home is gone already. The next start finishes.
	dir := t.TempDir()
	home(t, dir)
	if err := writeFactoryResetMarker(dir, "a test"); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"state.db", "applink.json", "drivers"} {
		if err := os.RemoveAll(filepath.Join(dir, gone)); err != nil {
			t.Fatal(err)
		}
	}
	if wiped, err := finishFactoryReset(dir); err != nil || !wiped {
		t.Fatalf("wiped %v, %v", wiped, err)
	}
	if got := names(t, dir); got != claimLinkFile {
		t.Fatalf("left: %s", got)
	}

	// On the box itself: an empty file of the marker's name, then a
	// restart, is a factory reset too. Without the installer's answer
	// nothing at all is left.
	bare := t.TempDir()
	home(t, bare)
	_ = os.Remove(filepath.Join(bare, claimLinkFile))
	if err := os.WriteFile(filepath.Join(bare, factoryResetMarker), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if wiped, err := finishFactoryReset(bare); err != nil || !wiped {
		t.Fatalf("wiped %v, %v", wiped, err)
	}
	if got := names(t, bare); got != "" {
		t.Fatalf("left: %s", got)
	}
	// No marker, no reset: an ordinary start touches nothing.
	plain := t.TempDir()
	home(t, plain)
	before := names(t, plain)
	if wiped, err := finishFactoryReset(plain); err != nil || wiped || names(t, plain) != before {
		t.Fatalf("an ordinary start: wiped %v, %v", wiped, err)
	}
}
