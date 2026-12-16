package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/srcfl/ftw/go/internal/state"
)

const forecastCurtailmentKey = "forecast/pv-curtailment-v1"

type forecastCurtailmentStore interface {
	LoadConfig(string) (string, bool)
	SaveConfig(string, string) error
	LookupDeviceByDriverName(string) *state.Device
	CachedDevices() []state.Device
}

type forecastCurtailmentState struct {
	Version   int      `json:"version"`
	DeviceIDs []string `json:"device_ids"`
	Intent    bool     `json:"intent"`
}

// forecastCurtailment only labels observations. It never sends an extra
// command, changes a payload or changes the sender's result. Active is safe
// under ctrlMu: it reads one atomic flag and never calls back into control.
//
// One background worker coalesces persistence.
// SQLite cannot extend a control command's deadline. There is a crash window
// before a queued transition reaches disk; this is not durable-before-command
// tracking. Close flushes the final state after dispatch has stopped.
type forecastCurtailment struct {
	sender    driverCommandSender
	lifts     func(string) bool
	store     forecastCurtailmentStore
	active    atomic.Bool
	mu        sync.Mutex
	intent    bool
	ids       map[string]bool
	unnamed   map[string]bool // limited drivers without a device row; not saved
	wake      chan struct{}
	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

// newForecastCurtailment takes lifts, which says whether a successful
// curtail_disable lifts the named driver's PV limit; see
// drivers.Registry.LiftsPVLimit.
func newForecastCurtailment(sender driverCommandSender, lifts func(string) bool, store forecastCurtailmentStore) *forecastCurtailment {
	f := &forecastCurtailment{sender: sender, lifts: lifts, store: store, ids: map[string]bool{}, unnamed: map[string]bool{}, wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
	if raw, ok := store.LoadConfig(forecastCurtailmentKey); ok && raw != "" {
		var saved forecastCurtailmentState
		if json.Unmarshal([]byte(raw), &saved) != nil || saved.Version != 1 {
			slog.Warn("stored PV curtailment state is not readable; starting with no limited inverter")
		} else {
			f.intent = saved.Intent
			for _, id := range saved.DeviceIDs {
				f.ids[id] = true
			}
		}
	}
	f.publishLocked()
	go f.run()
	return f
}

func (f *forecastCurtailment) Active() bool { return f != nil && f.active.Load() }

// PendingDrivers returns the running drivers that still owe a release. A
// stored hardware identity counts for the driver name its device row carries,
// so one release answers for every identity that inverter has had. The caller
// puts these names back into Core's normal curtailment state, which still
// decides whether fresh telemetry and current intent permit the release.
func (f *forecastCurtailment) PendingDrivers(running []string) []string {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	limited := make(map[string]bool)
	if len(f.ids) > 0 {
		for _, device := range f.store.CachedDevices() {
			if f.ids[device.DeviceID] {
				limited[device.DriverName] = true
			}
		}
	}
	for name := range f.unnamed {
		limited[name] = true
	}
	var pending []string
	for _, name := range running {
		if limited[name] {
			pending = append(pending, name)
		}
	}
	sort.Strings(pending)
	return pending
}

func (f *forecastCurtailment) publishLocked() {
	f.active.Store(f.intent || len(f.ids) > 0 || len(f.unnamed) > 0)
}

func (f *forecastCurtailment) notify() {
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// ObserveIntent covers active manual/planner holds, including zero targets
// for which Core may suppress a command. Clearing intent cannot clear an
// unacknowledged release.
func (f *forecastCurtailment) ObserveIntent(active bool) {
	if f == nil {
		return
	}
	f.mu.Lock()
	changed := f.intent != active
	f.intent = active
	f.publishLocked()
	f.mu.Unlock()
	if changed {
		f.notify()
	}
}

// record files a sent limit or a successful release. The identity lookups read
// memory; only the worker waits for SQLite.
func (f *forecastCurtailment) record(name string, limited bool) {
	f.mu.Lock()
	delete(f.unnamed, name)
	if !limited {
		for _, device := range f.store.CachedDevices() {
			if device.DriverName == name {
				delete(f.ids, device.DeviceID)
			}
		}
	} else if device := f.store.LookupDeviceByDriverName(name); device != nil {
		f.ids[device.DeviceID] = true
	} else {
		f.unnamed[name] = true
	}
	f.publishLocked()
	f.mu.Unlock()
	f.notify()
}

func (f *forecastCurtailment) Send(ctx context.Context, name string, payload []byte) error {
	var command struct {
		Action string `json:"action"`
	}
	_ = json.Unmarshal(payload, &command)
	if command.Action == "curtail" {
		f.record(name, true)
	}
	err := f.sender.Send(ctx, name, payload)
	if command.Action == "curtail_disable" && err == nil && f.lifts(name) {
		f.record(name, false)
	}
	return err
}

func (f *forecastCurtailment) run() {
	defer close(f.done)
	for {
		select {
		case <-f.wake:
			f.persist()
		case <-f.stop:
			f.persist()
			return
		}
	}
}

func (f *forecastCurtailment) persist() {
	f.mu.Lock()
	// A driver limited before its device row existed has one now, or waits.
	for name := range f.unnamed {
		if device := f.store.LookupDeviceByDriverName(name); device != nil {
			f.ids[device.DeviceID] = true
			delete(f.unnamed, name)
		}
	}
	saved := forecastCurtailmentState{Version: 1, Intent: f.intent}
	for id := range f.ids {
		saved.DeviceIDs = append(saved.DeviceIDs, id)
	}
	f.mu.Unlock()
	sort.Strings(saved.DeviceIDs)
	encoded, err := json.Marshal(saved)
	if err == nil {
		err = f.store.SaveConfig(forecastCurtailmentKey, string(encoded))
	}
	if err != nil {
		slog.Warn("PV forecast curtailment state not persisted", "err", err)
	}
}

func (f *forecastCurtailment) Close() {
	if f == nil {
		return
	}
	f.closeOnce.Do(func() { close(f.stop) })
	<-f.done
}
