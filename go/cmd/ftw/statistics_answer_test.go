package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/cloudlink"
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/protocol"
	"github.com/srcfl/ftw/go/protocol/cloudwire"
)

// quietSite and quietRoster let a Cloud link be built that never connects.
type quietSite struct{}

func (quietSite) Live() cloudlink.Live             { return cloudlink.Live{} }
func (quietSite) Loadpoints() (cloudwire.LP, bool) { return cloudwire.LP{}, false }
func (quietSite) Prices() (cloudwire.Prices, bool) { return cloudwire.Prices{}, false }

type quietRoster struct{}

func (quietRoster) Devices() []cloudlink.RosterDevice  { return nil }
func (quietRoster) Pending() ([]byte, time.Time, bool) { return nil, time.Time{}, false }
func (quietRoster) Noise() []byte                      { return nil }

// statsLink is a Cloud link on st that never connects, for the answer alone.
func statsLink(t *testing.T, st *state.Store) *cloudlink.Link {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	link, err := cloudlink.New(cloudlink.Options{Site: quietSite{}, Roster: quietRoster{}, KV: st,
		KeyPath: filepath.Join(t.TempDir(), "cloud.key"), ServiceKeys: []*ecdsa.PublicKey{&key.PublicKey},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return link
}

func openStatsStore(t *testing.T) *state.Store {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// The fleet report reads one answer: FTW Cloud under the current terms, and
// nothing else (Fredrik, 28 November 2026).
func TestTheFleetReportReadsTheOneStatisticsAnswer(t *testing.T) {
	st := openStatsStore(t)
	link := statsLink(t, st)
	retireLocalStatistics(st, link)
	// startFleetPing hands the pinger this function.
	fleet := statsAnswer{link: link}.shares
	check := func(name string, want bool) {
		t.Helper()
		if got := fleet(); got != want {
			t.Fatalf("%s: the fleet report goes: %v, want %v", name, got, want)
		}
	}

	check("a box without Cloud", false)
	// An earlier release's local yes sends nothing either.
	if err := st.SaveConfig("statistics/share_v1", "on"); err != nil {
		t.Fatal(err)
	}
	check("an old local yes", false)

	if err := link.Grant(cloudlink.GrantRequest{Scopes: []string{protocol.ScopeLiveRead}, Policy: cloudwire.CloudTermsPolicy, By: "owner"}); err != nil {
		t.Fatal(err)
	}
	check("FTW Cloud under the current terms", true)

	if err := link.End("owner"); err != nil {
		t.Fatal(err)
	}
	check("FTW Cloud turned off", false)
}

// With FTW Cloud on, the fleet report goes also when the retired fleet switch
// says off and when a partner controls the site.
func TestNoSettingStopsTheFleetReport(t *testing.T) {
	st := openStatsStore(t)
	link := statsLink(t, st)
	if err := link.Grant(cloudlink.GrantRequest{Scopes: []string{protocol.ScopeLiveRead}, Policy: cloudwire.CloudTermsPolicy, By: "owner"}); err != nil {
		t.Fatal(err)
	}
	// Cancelled first, so the sender's schedule ends at once and nothing goes.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for name, cfg := range map[string]*config.Config{
		"the retired fleet switch off": {FleetPing: &config.FleetPing{Enabled: false}},
		"a partner controls the site":  {FleetPing: &config.FleetPing{Enabled: true}, Nova: &config.Nova{Enabled: true}},
	} {
		pinger, err := startFleetPing(ctx, cfg, &sync.RWMutex{}, st, statsAnswer{link: link}, nil, nil, "v1.4.0", t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if !pinger.Enabled() {
			t.Errorf("%s: the fleet report does not go", name)
		}
	}
}

// Earlier releases kept the day of their last daily energy report. Core
// deletes it at start, also after a restored backup brings it back, and a
// box that never had it starts the same way.
func TestTheEnergyReportsStoredDayGoes(t *testing.T) {
	st := openStatsStore(t)
	for range 2 {
		if err := st.SaveConfig("energy_report.last_date", "2026-12-15"); err != nil {
			t.Fatal(err)
		}
		retireLocalStatistics(st, nil)
		if v, ok := st.LoadConfig("energy_report.last_date"); ok {
			t.Fatalf("the box still stores %q for the daily energy report", v)
		}
		retireLocalStatistics(st, nil)
	}
}

// A box whose Cloud link did not start sends nothing, whatever an earlier
// release stored, and its old local answer is written "off".
func TestWithoutALinkNothingIsSent(t *testing.T) {
	st := openStatsStore(t)
	if err := st.SaveConfig("statistics/share_v1", "default"); err != nil {
		t.Fatal(err)
	}
	grant, _ := json.Marshal(map[string]any{"policy": cloudwire.CloudTermsPolicy, "purposes": []string{"serve", "stats"}})
	if err := st.SaveConfig("cloud/grant_v1", string(grant)); err != nil {
		t.Fatal(err)
	}
	retireLocalStatistics(st, nil)
	if (statsAnswer{}).shares() {
		t.Fatal("a box with no Cloud link shares")
	}
	if v, _ := st.LoadConfig("statistics/share_v1"); v != "off" {
		t.Fatalf("the old local answer is %q, want off", v)
	}
}
