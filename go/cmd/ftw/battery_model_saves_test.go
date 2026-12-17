package main

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/battery"
	"github.com/srcfl/ftw/go/internal/state"
)

// A day of control ticks used to store the models every twelfth one: 1,440
// times at five seconds and 3,600 at two, each with a sync of state.db.
func TestBatteryModelsAreStoredOnceAnHourAndAtStop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := st.RegisterDevice(state.Device{DriverName: "battery", Make: "maker", Serial: "1"})
	if err != nil {
		t.Fatal(err)
	}
	writes := st.NewBatteryModelWrites()
	model := battery.New("battery")
	now := time.Now()
	saves := &batteryModelSaves{writes: writes, mu: &sync.Mutex{}, models: map[string]*battery.Model{"battery": model},
		identity: func(string) (string, bool) { return id, true }, last: now}
	stored := func() string {
		t.Helper()
		if err := writes.Flush(context.Background()); err != nil {
			t.Fatal(err)
		}
		value, _, _ := writes.CommittedConfig(id)
		return value
	}
	count, before := 0, stored()
	for range 24 * 3600 / 2 {
		now = now.Add(2 * time.Second)
		model.NSamples++
		saves.tick(now)
		if after := stored(); after != before {
			count, before = count+1, after
		}
	}
	if count != 24 {
		t.Errorf("stored %d times in a day, want 24", count)
	}

	calibrated := now.UnixMilli()
	model.LastCalibrated = &calibrated
	saves.tick(now.Add(2 * time.Second))
	if !strings.Contains(stored(), "last_calibrated_ts_ms") {
		t.Error("an owner's calibration waits for the hour")
	}

	model.NSamples = 123456
	saves.save()
	closeControlWrites(writes, "battery models")
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if st, err = state.Open(path); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	all, err := st.LoadAllBatteryModels()
	if err != nil || !strings.Contains(all["battery"], `"n_samples":123456`) {
		t.Errorf("a stop lost the newest model: %v %v", all, err)
	}
}
