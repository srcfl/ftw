package main

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
)

type curtailStore struct {
	mu         sync.Mutex
	value      string
	identities map[string]string
	block      chan struct{}
}

func (s *curtailStore) LoadConfig(string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value, s.value != ""
}
func (s *curtailStore) SaveConfig(_ string, value string) error {
	if s.block != nil {
		<-s.block
	}
	s.mu.Lock()
	s.value = value
	s.mu.Unlock()
	return nil
}
func (s *curtailStore) LookupDeviceByDriverName(name string) *state.Device {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.identities[name]
	if id == "" {
		return nil
	}
	return &state.Device{DeviceID: id}
}

func (s *curtailStore) CachedDevices() []state.Device {
	s.mu.Lock()
	defer s.mu.Unlock()
	var devices []state.Device
	for name, id := range s.identities {
		devices = append(devices, state.Device{DeviceID: id, DriverName: name})
	}
	return devices
}

func waitCurtailment(t *testing.T, f *forecastCurtailment, want bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for f.Active() != want && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if f.Active() != want {
		t.Fatalf("Active=%v want %v", f.Active(), want)
	}
}

func TestForecastCurtailmentFailedReleaseStaysCensored(t *testing.T) {
	store := &curtailStore{identities: map[string]string{"pv": "hardware-1"}}
	fail := false
	sender := &stubSender{handler: func(context.Context, string) error {
		if fail {
			return errors.New("release failed")
		}
		return nil
	}}
	f := newTestForecastCurtailment(sender, store)
	defer f.Close()
	if err := f.Send(context.Background(), "pv", []byte(`{"action":"curtail","power_w":2000}`)); err != nil {
		t.Fatal(err)
	}
	if !f.Active() {
		t.Fatal("commanded curtailment not censored before acknowledgement")
	}
	fail = true
	if err := f.Send(context.Background(), "pv", []byte(`{"action":"curtail_disable"}`)); err == nil {
		t.Fatal("underlying error changed")
	}
	f.ObserveIntent(false)
	if !f.Active() {
		t.Fatal("failed release lost censorship")
	}
	fail = false
	f.Send(context.Background(), "pv", []byte(`{"action":"curtail_disable"}`))
	waitCurtailment(t, f, false)
	if len(sender.recorded()) != 3 {
		t.Fatal("wrapper sent extra commands")
	}
}

func TestForecastCurtailmentRestartAndRenameUseHardwareIdentity(t *testing.T) {
	store := &curtailStore{identities: map[string]string{"old-pv-name": "hardware-1", "second-pv": "hardware-2"}}
	fail := false
	sender := &stubSender{handler: func(context.Context, string) error {
		if fail {
			return errors.New("release failed")
		}
		return nil
	}}
	f := newTestForecastCurtailment(sender, store)
	f.Send(context.Background(), "old-pv-name", []byte(`{"action":"curtail","power_w":0}`))
	f.Send(context.Background(), "second-pv", []byte(`{"action":"curtail","power_w":2000}`))
	f.Close()
	stored, _ := store.LoadConfig(forecastCurtailmentKey)
	if strings.Contains(stored, "old-pv-name") || !strings.Contains(stored, "hardware-1") {
		t.Fatalf("not stable identity keyed: %s", stored)
	}
	store.mu.Lock()
	store.identities["new-pv-name"] = "hardware-1"
	delete(store.identities, "old-pv-name")
	store.mu.Unlock()
	restarted := newTestForecastCurtailment(sender, store)
	defer restarted.Close()
	if !restarted.Active() {
		t.Fatal("restart lost pending curtailment")
	}
	release := []byte(`{"action":"curtail_disable"}`)
	restarted.Send(context.Background(), "new-pv-name", release)
	if !restarted.Active() {
		t.Fatal("one release cleared two devices")
	}
	fail = true
	restarted.Send(context.Background(), "second-pv", release)
	if !restarted.Active() {
		t.Fatal("failed release cleared censorship")
	}
	fail = false
	restarted.Send(context.Background(), "second-pv", release)
	waitCurtailment(t, restarted, false)
}

// A limit sent before the inverter has a device row is saved under the row it
// gets later, so a restart still owes that inverter its release.
func TestForecastCurtailmentLimitBeforeRegistrationSurvivesRestart(t *testing.T) {
	store := &curtailStore{identities: map[string]string{}}
	sender := &stubSender{}
	lifts := func(string) bool { return true }
	f := newForecastCurtailment(sender, lifts, store)
	if err := f.Send(context.Background(), "pv", []byte(`{"action":"curtail"}`)); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	store.identities["pv"] = "hardware-1"
	store.mu.Unlock()
	f.Close()

	f = newForecastCurtailment(sender, lifts, store)
	defer f.Close()
	if got := f.PendingDrivers([]string{"pv"}); !reflect.DeepEqual(got, []string{"pv"}) {
		t.Fatalf("after restart %v owe a release, want pv", got)
	}
}

func TestForecastCurtailmentManualHoldNeedsNoCommand(t *testing.T) {
	store := &curtailStore{identities: map[string]string{}}
	f := newTestForecastCurtailment(&stubSender{}, store)
	defer f.Close()
	f.ObserveIntent(true)
	if !f.Active() {
		t.Fatal("manual zero hold must censor without a command")
	}
	f.ObserveIntent(false)
	if f.Active() {
		t.Fatal("cleared command-free intent retained false curtailment")
	}
}

func TestForecastCurtailmentPersistenceCannotBlockDispatch(t *testing.T) {
	store := &curtailStore{identities: map[string]string{"pv": "hardware-1"}, block: make(chan struct{})}
	f := newTestForecastCurtailment(&stubSender{}, store)
	defer f.Close()
	defer close(store.block)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f.Send(ctx, "pv", []byte(`{"action":"curtail","power_w":2000}`)) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("persistence blocked command return")
	}
	if !f.Active() {
		t.Fatal("slow persistence delayed live censoring")
	}
}

func TestForecastCurtailmentPendingDriversRecoverAndRetry(t *testing.T) {
	store := &curtailStore{identities: map[string]string{"renamed": "hardware-1", "unrelated": "hardware-2"}, value: `{"version":1,"device_ids":["hardware-1","absent-hardware"]}`}
	fail := true
	sender := &stubSender{handler: func(context.Context, string) error {
		if fail {
			return errors.New("release failed")
		}
		return nil
	}}
	f := newTestForecastCurtailment(sender, store)
	defer f.Close()
	names := []string{"unrelated", "renamed", "missing"}
	if got := f.PendingDrivers(names); !reflect.DeepEqual(got, []string{"renamed"}) {
		t.Fatalf("restart identity mapping: %v", got)
	}
	f.Send(context.Background(), "renamed", []byte(`{"action":"curtail_disable"}`))
	if got := f.PendingDrivers(names); !reflect.DeepEqual(got, []string{"renamed"}) {
		t.Fatalf("failed release must remain eligible for Core retry: %v", got)
	}
	fail = false
	f.Send(context.Background(), "renamed", []byte(`{"action":"curtail_disable"}`))
	if got := f.PendingDrivers(names); len(got) != 0 {
		t.Fatalf("acknowledged release still pending: %v", got)
	}
	if !f.Active() {
		t.Fatal("release of one known device cleared an absent one")
	}
	if len(sender.recorded()) != 2 {
		t.Fatal("identity recovery sent commands")
	}
}

func newTestForecastCurtailment(sender driverCommandSender, store forecastCurtailmentStore) *forecastCurtailment {
	return newForecastCurtailment(sender, func(string) bool { return true }, store)
}
