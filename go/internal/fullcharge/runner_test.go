package fullcharge

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

func openState(t *testing.T) *state.Store {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// Turning the setting on reads stored history first, so a battery that was
// full lately is not charged again at once.
func TestRunnerFindsTheLastFullChargeInHistory(t *testing.T) {
	st := openState(t)
	now := time.Now().Truncate(time.Hour)
	fullUntil := now.Add(-5 * 24 * time.Hour)
	var samples []state.Sample
	for at := now.Add(-8 * 24 * time.Hour); at.Before(now); at = at.Add(10 * time.Minute) {
		soc := 0.6
		if at.After(fullUntil.Add(-4*time.Hour)) && at.Before(fullUntil) {
			soc = 1
		}
		samples = append(samples, state.Sample{Driver: "full", Metric: "battery_soc", TsMs: at.UnixMilli(), Value: soc},
			state.Sample{Driver: "never", Metric: "battery_soc", TsMs: at.UnixMilli(), Value: 0.6})
	}
	if err := st.RecordSamples(samples); err != nil {
		t.Fatal(err)
	}
	r := NewRunner(context.Background(), st, nil)
	batteries := []Battery{{Driver: "full", Days: 14, Ready: true, SoC: .5, Full: 1}, {Driver: "never", Days: 14, Ready: true, SoC: .5, Full: 1}}
	r.Tick(now, batteries, true)
	r.work.Wait()
	r.Tick(now, batteries, true)
	rows := r.Status(now, true)
	if len(rows) != 2 || rows[0].LastFullMs == nil || rows[1].LastFullMs != nil {
		t.Fatalf("rows %+v", rows)
	}
	if off := time.UnixMilli(*rows[0].LastFullMs).Sub(fullUntil).Abs(); off > 2*time.Hour {
		t.Fatalf("last full %s from when it was", off)
	}
	if rows[0].State != StateNotDue || rows[1].State == StateNotDue {
		t.Fatalf("states %s and %s, want only the second one due", rows[0].State, rows[1].State)
	}

	// The next start knows both without reading history again.
	raw, _ := st.LoadConfig(stateKey)
	var kept stored
	if err := json.Unmarshal([]byte(raw), &kept); err != nil || len(kept.Batteries) != 2 {
		t.Fatalf("stored %s (%v)", raw, err)
	}
	if out := NewRunner(context.Background(), st, nil).Step(now, Input{Batteries: batteries}); len(out.Unknown) != 0 {
		t.Fatalf("unknown after a restart: %+v", out.Unknown)
	}
}

// History is read a month at a time, latest first: a full charge months back
// is found, and so is one across two of the parts.
func TestRunnerFindsAFullChargeMonthsBack(t *testing.T) {
	now := time.Now().Truncate(time.Hour)
	for name, until := range map[string]time.Time{
		"in the fourth part": now.Add(-100 * 24 * time.Hour),
		"across two parts":   now.Add(-historyPart + time.Hour),
	} {
		t.Run(name, func(t *testing.T) {
			st := openState(t)
			var samples []state.Sample
			for at := until.Add(-24 * time.Hour); at.Before(now); at = at.Add(30 * time.Minute) {
				soc := 0.6
				if at.After(until.Add(-3*time.Hour)) && at.Before(until) {
					soc = 1
				}
				samples = append(samples, state.Sample{Driver: "inv", Metric: "battery_soc", TsMs: at.UnixMilli(), Value: soc})
			}
			if err := st.RecordSamples(samples); err != nil {
				t.Fatal(err)
			}
			last, err := NewRunner(context.Background(), st, nil).lastFull("inv", now)
			if err != nil || last.Sub(until).Abs() > 2*time.Hour {
				t.Fatalf("found %s (%v), want about %s", last, err, until)
			}
		})
	}
}

// A history read that fails says nothing about the battery. It stays unknown,
// is not charged for it, and is looked up again later.
func TestRunnerTriesHistoryAgainAfterAFailedRead(t *testing.T) {
	st := openState(t)
	now := time.Now()
	r := NewRunner(context.Background(), st, nil)
	batteries := []Battery{{Driver: "inv", Days: 14, Ready: true, SoC: .5, Full: 1}}
	good := r.ctx
	broken, cancel := context.WithCancel(good)
	cancel()
	r.ctx = broken
	r.Tick(now, batteries, true)
	r.work.Wait()
	if len(r.records) != 0 {
		t.Fatalf("records %+v from history that was not read", r.records)
	}
	if raw, _ := st.LoadConfig(stateKey); raw != "" {
		t.Fatalf("stored %s", raw)
	}
	r.ctx = good
	r.Tick(now.Add(time.Minute), batteries, true)
	r.work.Wait()
	if len(r.records) != 0 {
		t.Fatal("history read again within the minute")
	}
	r.Tick(now.Add(searchAgain+time.Second), batteries, true)
	r.work.Wait()
	if _, ok := r.records["inv"]; !ok {
		t.Fatal("history not read again")
	}
	r.Close()
	if r.ctx.Err() == nil {
		t.Fatal("Close left the work running")
	}
}

func TestReadBattery(t *testing.T) {
	tel := telemetry.NewStore()
	now := time.Now()
	if b := ReadBattery(tel, "inv", 14, 0, now); b.Ready {
		t.Fatal("ready without a reading")
	}
	soc := 0.97
	tel.Update("inv", telemetry.DerBattery, 300, &soc, json.RawMessage(`{"max_soc_fract":0.98}`))
	tel.RecordDriverSuccess("inv")
	b := ReadBattery(tel, "inv", 14, 500, time.Now())
	if !b.Ready || b.SoC != soc || b.Full != 0.98 || b.OrderedW != 500 || b.ActualW != 300 || b.Days != 14 {
		t.Fatalf("battery %+v", b)
	}
	if b.TakesNoCharge {
		t.Fatal("takes no charge without the driver saying so")
	}
	tel.Update("inv", telemetry.DerBattery, 0, &soc, json.RawMessage(`{"charge_capable":false}`))
	if !ReadBattery(tel, "inv", 14, 500, time.Now()).TakesNoCharge {
		t.Fatal("charge_capable false not read")
	}
	if b := ReadBattery(tel, "inv", 14, 500, time.Now().Add(telemetry.BatterySoCMaxAge+time.Minute)); b.Ready {
		t.Fatal("ready on an old charge level")
	}
}

// A window planned before a restart goes back to the planner.
func TestRunnerGivesTheWindowBackToThePlanner(t *testing.T) {
	st := openState(t)
	now := time.Now()
	w := mpc.FullChargeWindow{Drivers: []string{"inv"}, FromMs: now.Add(time.Hour).UnixMilli(), UntilMs: now.Add(4 * time.Hour).UnixMilli()}
	first := NewRunner(context.Background(), st, nil)
	first.Seed("inv", now.Add(-30*24*time.Hour))
	batteries := []Battery{{Driver: "inv", Days: 14, Ready: true, SoC: .5, Full: 1}}
	first.Step(now, Input{Batteries: batteries, CanPlan: true, PricesUntil: now.Add(30 * time.Hour)})
	if !first.Found(&w, false, now) {
		t.Fatal("window not taken")
	}
	first.save()
	second := NewRunner(context.Background(), st, mpc.New(st, nil, "SE3", mpc.Params{Mode: mpc.ModeArbitrage}))
	got := second.Window()
	if got == nil || got.FromMs != w.FromMs || got.UntilMs != w.UntilMs {
		t.Fatalf("window %+v after a restart, want %+v", got, w)
	}
	if held := second.Holds(now); len(held) != 0 {
		t.Fatalf("lifted %v before a battery has been read", held)
	}
	second.Step(now, Input{Batteries: batteries, CanPlan: true})
	if held, ok := second.Holds(now)["inv"]; !ok || held {
		t.Fatalf("holds %v, want the ceiling lifted and no hold before the window", second.Holds(now))
	}
}
