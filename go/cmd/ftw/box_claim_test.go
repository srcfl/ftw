package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/api"
	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/appenroll"
	"github.com/srcfl/ftw/go/internal/appproto"
	"github.com/srcfl/ftw/go/internal/appuplink"
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/protocol"
)

// The box image's file gives the code; install.sh's answer, when it gave
// one, says whether a new box starts at once to wait for its owner.
func TestTheBoxFileAndTheInstallAnswerDecideTheFirstStart(t *testing.T) {
	dir := t.TempDir()
	boxFile := filepath.Join(dir, "ftw-box.json")
	if got := readBoxClaim(boxFile); got != "" {
		t.Fatalf("no file: %q", got)
	}
	if claimLinkAtFirstStart(boxFile, dir) {
		t.Fatal("a box with no code and no answer started")
	}
	if err := os.WriteFile(boxFile, []byte(`{"name":"ftw-1","claim":"7k2pq-9xm4d"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readBoxClaim(boxFile); got != "7k2pq-9xm4d" {
		t.Fatalf("code %q", got)
	}
	if !claimLinkAtFirstStart(boxFile, dir) {
		t.Fatal("a box from the image did not start to wait")
	}
	answer := filepath.Join(dir, claimLinkFile)
	for _, c := range []struct {
		text string
		want bool
	}{{"off\n", false}, {"on\n", true}, {"maybe", true}} {
		if err := os.WriteFile(answer, []byte(c.text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := claimLinkAtFirstStart(boxFile, dir); got != c.want {
			t.Errorf("answer %q with a code: %v", c.text, got)
		}
	}
	if err := os.WriteFile(boxFile, []byte(`{"claim":"too short"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(answer, []byte("on"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !claimLinkAtFirstStart(boxFile, dir) {
		t.Fatal("install.sh said yes")
	}
	if err := os.WriteFile(boxFile, []byte(`not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readBoxClaim(boxFile); got != "" {
		t.Fatalf("bad file: %q", got)
	}
}

// A new box that waits for its owner starts empty, with control off and no
// house password, as one set up with an assistant does; once.
func TestANewBoxThatWaitsStartsEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := startEmptyForClaim(path); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.API.LANAuth || cfg.LANPasswordHash != "" || len(cfg.Drivers) != 0 || !cfg.AppLink.On() {
		t.Fatalf("settings %+v", cfg)
	}
	if err := startEmptyForClaim(path); err == nil {
		t.Fatal("saved over settings")
	}
}

// The page's reset ends every agent, then shows the new code.
func TestTheClaimResetEndsEveryAgent(t *testing.T) {
	enroll, err := appenroll.LoadOrCreate(filepath.Join(t.TempDir(), "box.key"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(1_792_000_000_000)
	clock := func() (time.Time, bool) { return now, true }
	enroll.SetClock(clock)
	if err := enroll.SetUpClaim(appenroll.ClaimSource{HousePassword: func() bool { return false }}); err != nil {
		t.Fatal(err)
	}
	p := &agentPorts{access: &appuplink.AgentAccess{Enroll: enroll, Clock: clock}, state: appproto.NewAgentState()}
	c := claimForAPI(enroll, p, nil)
	first := c.Claim()
	if first.Code == "" || first.Owner != "" || first.Reachable || first.Waiting {
		t.Fatalf("before: %+v", first)
	}
	if _, err := (boxPageAgents{p}).AddAgent("box", protocol.AgentAdd{
		Key: bytes.Repeat([]byte{7}, 32), Role: apiauth.RoleAgent, Scopes: []string{protocol.ScopeLiveRead},
		ExpiresAtMs: now.UnixMilli() + time.Hour.Milliseconds()}); err != nil {
		t.Fatal(err)
	}
	// The API leaves the code out for a caller who may not read it.
	if got := c.Claim(); got.Code != first.Code || got.Owner != appenroll.ClaimOwnerDevice || !c.MatchClaimCode(first.Code) {
		t.Fatalf("an owned box: %+v", got)
	}
	// Without proof the owned box ends nothing.
	if _, err := c.ResetClaim("lan:192.168.1.66", false); !errors.Is(err, api.ErrClaimOwned) || len(enroll.Agents()) != 1 {
		t.Fatalf("unproved reset: %v, %d agents", err, len(enroll.Agents()))
	}
	if _, err := c.SetClaimLink("lan:192.168.1.66", true, false); !errors.Is(err, api.ErrClaimOwned) {
		t.Fatalf("unproved link on: %v", err)
	}
	after, err := c.ResetClaim("box", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(enroll.Agents()) != 0 || after.Owner != "" || after.Code == "" || after.Code == first.Code ||
		c.MatchClaimCode(first.Code) || !c.MatchClaimCode(after.Code) {
		t.Fatalf("after: %+v, %d agents", after, len(enroll.Agents()))
	}
}
