package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/battery"
	"github.com/srcfl/ftw/go/internal/state"
)

func closeControlWrites(w *state.ControlWrites, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := w.Close(ctx); err != nil {
		slog.Error("pending control state could not be committed before shutdown", "state", name, "err", err)
	}
}

// batteryModelSaveInterval is how much of what it learned about the batteries
// a crash may take from Core. A model changes a little in each tick, so a
// shorter time wears the SD card for little.
const batteryModelSaveInterval = time.Hour

// batteryModelFirstSave is when Core first stores the models after a start,
// so a Core that crashes again and again still keeps what it learns.
const batteryModelFirstSave = 2 * time.Minute

func newBatteryModelSaves(writes *state.ControlWrites, mu *sync.Mutex, models map[string]*battery.Model,
	identity func(string) (string, bool), start time.Time) *batteryModelSaves {
	return &batteryModelSaves{writes: writes, mu: mu, models: models, identity: identity,
		last: start.Add(batteryModelFirstSave - batteryModelSaveInterval)}
}

// batteryModelSaves stores the battery models once in a while, at a stop, and
// when an owner's calibration has ended.
type batteryModelSaves struct {
	writes     *state.ControlWrites
	mu         *sync.Mutex
	models     map[string]*battery.Model // guarded by mu
	identity   func(name string) (string, bool)
	last       time.Time
	calibrated map[string]int64
}

// close stores the models and commits them; it is what a stop runs.
func (b *batteryModelSaves) close() {
	b.save()
	closeControlWrites(b.writes, "battery models")
}

func (b *batteryModelSaves) tick(now time.Time) {
	if now.Sub(b.last) >= batteryModelSaveInterval || b.newCalibration() {
		b.last = now
		b.save()
	}
}

func (b *batteryModelSaves) newCalibration() (found bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	first := b.calibrated == nil
	if first {
		b.calibrated = map[string]int64{}
	}
	for name, m := range b.models {
		if m.LastCalibrated != nil && b.calibrated[name] != *m.LastCalibrated {
			b.calibrated[name] = *m.LastCalibrated
			found = !first // the ones from the last run are stored
		}
	}
	return found
}

func (b *batteryModelSaves) save() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for name, m := range b.models {
		data, err := json.Marshal(m)
		if err != nil {
			slog.Warn("failed to persist battery model", "battery", name, "err", err)
			continue
		}
		key := name
		if id, ok := b.identity(name); ok {
			key = id
		}
		if err := b.writes.SaveConfig(key, string(data)); err != nil && !errors.Is(err, state.ErrWritePending) {
			slog.Warn("failed to persist battery model", "battery", name, "err", err)
		}
	}
}
