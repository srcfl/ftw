package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/prices"
)

// The last step of the app's first setup: "Turn on the plan".
//
// A home set up from the phone starts in measurement mode: it has a meter
// and devices, and Core writes to none of them. What is missing is what no
// device can say: the price area, the main fuse and how much the battery
// holds. The owner gives the three, says yes once, and this saves them and
// then ends measurement mode through the same gates as any other way out of
// it (validateSetup and SetupControlReady).
//
// It takes two saves. SetupControlReady wants the site meter configured
// exactly as it is being measured, and the meter is often the hybrid
// inverter whose battery size was just given. So the values are saved first,
// measuring on; when the meter has answered again, control is turned on and
// Core restarts. The box does the waiting, so a phone that goes away in the
// middle changes nothing, and a box that stops in the middle still only
// measures.

// The states GET /api/setup/plan answers.
const (
	planSetupOff     = "off"     // measuring only; devices says what a plan could control
	planSetupWorking = "working" // saved, waiting for the meter, then the restart
	planSetupFailed  = "failed"  // still measuring only; error says why
	planSetupOn      = "on"      // control is on
)

// Why a try failed, in words the app has its own sentences for.
const (
	planSetupErrMeter = "meter" // the site meter did not answer in time
	planSetupErrSave  = "save"  // the settings could not be saved, or changed meanwhile
)

// planPatience is how long the meter gets to answer after the values were
// saved; its driver starts again when the battery's size changed. Two polls
// of a slow meter, and a reconnect.
const planPatience = 90 * time.Second

// planSettled is how long an identity the meter did not have before must
// hold. A driver that has just started answers for its address until it has
// read the serial number. The owner's yes is bound to the identity, so a
// passing one would block control for good after the restart.
const planSettled = 10 * time.Second

type planSetupJob struct {
	mu    sync.Mutex
	state string // "", planSetupWorking or planSetupFailed
	code  string
	err   string
}

// planDevice is one battery a plan would control.
type planDevice struct {
	Driver       string  `json:"driver"`
	Name         string  `json:"name"`
	Manufacturer string  `json:"manufacturer,omitempty"`
	CapacityWh   float64 `json:"capacity_wh"`
}

type planSetupReply struct {
	State string `json:"state"`
	Code  string `json:"code,omitempty"`
	Error string `json:"error,omitempty"`
	// Devices are the batteries FTW can control. Empty: nothing for a plan
	// to run, and the app does not offer one.
	Devices []planDevice `json:"devices"`
	// SiteMeter is false while no device measures the whole home. Control
	// needs one.
	SiteMeter bool    `json:"site_meter"`
	PriceZone string  `json:"price_zone"`
	FuseA     float64 `json:"fuse_a"`
	Phases    int     `json:"phases"`
}

type planSetupRequest struct {
	// PriceZone is a code from GET /api/prices/zones. Empty: the home's area
	// is not among them, and FTW plans without prices.
	PriceZone string  `json:"price_zone"`
	FuseA     float64 `json:"fuse_a"`
	Phases    int     `json:"phases"`
	// Batteries is each device's usable size, by driver.
	Batteries map[string]float64 `json:"batteries"`
	Confirmed bool               `json:"confirmed"`
}

// GET /api/setup/plan says what a plan could control and how the last try
// to turn it on went.
func (s *Server) handlePlanSetup(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.planSetupNow())
}

func (s *Server) planSetupNow() planSetupReply {
	reply := planSetupReply{State: planSetupOn, Devices: []planDevice{}}
	if s.deps.Cfg == nil {
		return reply
	}
	s.deps.CfgMu.RLock()
	cfg := *s.deps.Cfg
	cfg.Drivers = append([]config.Driver(nil), s.deps.Cfg.Drivers...)
	s.deps.CfgMu.RUnlock()

	reply.Devices = s.plannableBatteries(&cfg)
	reply.SiteMeter = cfg.SiteMeterDriver() != ""
	reply.FuseA, reply.Phases = cfg.Fuse.MaxAmps, cfg.Fuse.Phases
	if cfg.Price != nil {
		reply.PriceZone = cfg.Price.Zone
	}
	// The running process is what writes to devices: until it has started
	// with control on, it is not on.
	measuring := cfg.MeasurementOnly()
	if s.deps.SetupRuntimeMeasurementOnly != nil {
		measuring = s.deps.SetupRuntimeMeasurementOnly()
	}
	if !measuring {
		return reply
	}
	reply.State = planSetupOff
	job := &s.planSetup
	job.mu.Lock()
	defer job.mu.Unlock()
	if job.state != "" {
		reply.State, reply.Code, reply.Error = job.state, job.code, job.err
	}
	return reply
}

// plannableBatteries are the configured batteries whose driver accepts
// commands. A driver that only reads, or one the owner keeps for its
// readings, has nothing for a plan to do.
func (s *Server) plannableBatteries(cfg *config.Config) []planDevice {
	out := []planDevice{}
	catalog, _ := s.driverCatalogEntries()
	portable := config.Config{Drivers: append([]config.Driver(nil), cfg.Drivers...)}
	portable.UnresolveDriverPaths(filepath.Dir(s.deps.ConfigPath))
	for _, d := range portable.Drivers {
		if d.Disabled || d.ObserveOnly || d.BatteryTelemetryOnly || cfg.HasLoadpoint(d.Name) {
			continue
		}
		entry, ok := catalogEntryByPath(catalog, d.Lua)
		if !ok {
			entry, ok = catalogEntryByFilename(catalog, filepath.Base(d.Lua))
		}
		if !ok || entry.ReadOnly || !hasString(entry.Capabilities, "battery") || drivers.IsEVOrVehicleDriver(catalog, entry.Path) {
			continue
		}
		out = append(out, planDevice{Driver: d.Name, Name: entry.Name, Manufacturer: entry.Manufacturer, CapacityWh: d.BatteryCapacityWh})
	}
	return out
}

// POST /api/setup/plan saves the owner's three answers and turns control on
// when the meter has answered with them. It answers at once; GET says how it
// goes. The owner's yes is in the request, under a fresh Face ID.
func (s *Server) handlePlanSetupStart(w http.ResponseWriter, r *http.Request) {
	var req planSetupRequest
	if !setupJSON(w, r, &req) {
		return
	}
	if !req.Confirmed {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "ask the owner first: FTW will control the battery"})
		return
	}
	if s.deps.SetupControlReady == nil || s.deps.SetupMeterIdentity == nil || s.deps.State == nil || s.deps.Restart == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "control cannot be turned on here"})
		return
	}
	now := s.planSetupNow()
	switch {
	case now.State == planSetupOn:
		writeJSON(w, http.StatusConflict, map[string]string{"error": "control is already on"})
		return
	case !now.SiteMeter:
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "no device measures the whole home"})
		return
	case len(now.Devices) == 0:
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "no battery that FTW can control"})
		return
	}
	price, err := checkPlanSetup(req, now.Devices)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	job := &s.planSetup
	job.mu.Lock()
	if job.state == planSetupWorking {
		job.mu.Unlock()
		writeJSON(w, http.StatusAccepted, s.planSetupNow())
		return
	}
	job.state, job.code, job.err = planSetupWorking, "", ""
	job.mu.Unlock()

	meter := s.siteMeterIdentity()
	if err := s.editSettings(r, func(doc map[string]any) { answerPlanSetup(doc, req, price) }); err != nil {
		slog.Warn("turn on the plan: the answers were not saved", "err", err)
		job.fail(planSetupErrSave, err)
		writeJSON(w, http.StatusConflict, s.planSetupNow())
		return
	}
	// The phone may go away now; the box goes on.
	go s.finishPlanSetup(r.Clone(context.WithoutCancel(r.Context())), meter)
	writeJSON(w, http.StatusAccepted, s.planSetupNow())
}

func (j *planSetupJob) fail(code string, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.state, j.code, j.err = planSetupFailed, code, err.Error()
}

// checkPlanSetup holds the answers to what a home can have, and gives the
// price settings for the area.
func checkPlanSetup(req planSetupRequest, batteries []planDevice) (*config.Price, error) {
	if math.IsNaN(req.FuseA) || req.FuseA < 1 || req.FuseA > 100 {
		return nil, errors.New("the main fuse is 1 to 100 A")
	}
	if req.Phases != 1 && req.Phases != 3 {
		return nil, errors.New("the home has 1 or 3 phases")
	}
	known := map[string]bool{}
	for _, b := range batteries {
		known[b.Driver] = true
		wh, ok := req.Batteries[b.Driver]
		if !ok || math.IsNaN(wh) || wh < 500 || wh > 1_000_000 {
			return nil, fmt.Errorf("how much %s holds: 0.5 to 1000 kWh", b.Name)
		}
	}
	names := make([]string, 0, len(req.Batteries))
	for name := range req.Batteries {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if !known[name] {
			return nil, fmt.Errorf("%q is not a battery FTW can control", name)
		}
	}
	if req.PriceZone == "" {
		return nil, nil
	}
	for _, z := range prices.Zones() {
		if z.Code == req.PriceZone {
			return &config.Price{Provider: "sourceful", Zone: z.Code, Currency: z.Currency}, nil
		}
	}
	return nil, fmt.Errorf("no price area %q", req.PriceZone)
}

// answerPlanSetup writes the answers into the settings, control still off.
// The planner starts as the setup page starts it: on, and not selling from
// the battery until the owner allows it.
func answerPlanSetup(doc map[string]any, req planSetupRequest, price *config.Price) {
	fuse, _ := doc["fuse"].(map[string]any)
	if fuse == nil {
		fuse = map[string]any{}
	}
	fuse["max_amps"], fuse["phases"], fuse["voltage"] = req.FuseA, req.Phases, 230
	doc["fuse"] = fuse
	if price != nil {
		// What the owner has set for the price already, such as a grid fee,
		// stays.
		have, _ := doc["price"].(map[string]any)
		if have == nil {
			have = map[string]any{}
		}
		have["provider"], have["zone"], have["currency"] = price.Provider, price.Zone, price.Currency
		doc["price"] = have
	}
	planner, _ := doc["planner"].(map[string]any)
	if planner == nil {
		planner = map[string]any{"battery_export": string(config.BatteryExportNotAllowed)}
	}
	planner["enabled"] = true
	doc["planner"] = planner
	list, _ := doc["drivers"].([]any)
	for _, item := range list {
		if d, ok := item.(map[string]any); ok {
			if name, _ := d["name"].(string); req.Batteries[name] > 0 {
				d["battery_capacity_wh"] = req.Batteries[name]
			}
		}
	}
}

// siteMeterIdentity is which device the running site meter says it is, or "".
func (s *Server) siteMeterIdentity() string {
	s.deps.CfgMu.RLock()
	meter := s.deps.Cfg.SiteMeterDriver()
	s.deps.CfgMu.RUnlock()
	id, _ := s.deps.SetupMeterIdentity(meter)
	return id
}

// finishPlanSetup waits for the meter, turns control on and restarts Core.
// before is the meter's identity when the owner said yes.
func (s *Server) finishPlanSetup(r *http.Request, before string) {
	job := &s.planSetup
	patience, settled, pause := planPatience, planSettled, time.Second
	if s.planSetupPatience > 0 {
		patience, settled, pause = s.planSetupPatience, s.planSetupPatience/4, s.planSetupPatience/40
	}
	deadline := time.Now().Add(patience)
	var candidate *config.Config
	held, since := "", time.Now()
	for {
		live, err := s.setupLive()
		if err == nil {
			candidate, err = s.planSetupCandidate(live)
		}
		if err == nil {
			id := candidate.Setup.MeterIdentity
			if id != held {
				held, since = id, time.Now()
			}
			if id == before || time.Since(since) >= settled {
				break
			}
			err = errors.New("the meter is still saying which device it is")
		} else {
			held = ""
		}
		if time.Now().After(deadline) {
			slog.Warn("turn on the plan: the meter did not answer in time; the box goes on measuring only", "err", err)
			job.fail(planSetupErrMeter, err)
			return
		}
		time.Sleep(pause)
	}
	setup, err := json.Marshal(candidate.Setup)
	if err == nil {
		var block map[string]any
		if err = json.Unmarshal(setup, &block); err == nil {
			err = s.editSettings(r, func(doc map[string]any) { doc["setup"] = block })
		}
	}
	if err != nil {
		slog.Warn("turn on the plan: control was not turned on", "err", err)
		job.fail(planSetupErrSave, err)
		return
	}
	// The plan drives from the start, as on a box set up on its own page.
	// Stored before the restart that reads it.
	export := config.BatteryExportNotAllowed
	if v, _ := s.deps.State.LoadConfig(config.StateKeyBatteryExport); v == string(config.BatteryExportAllowed) {
		export = config.BatteryExportAllowed
	}
	if err := s.deps.State.SaveConfigValues(map[string]string{
		"mode":                       export.PlannerModeKey(),
		config.StateKeyBatteryExport: string(export),
	}); err != nil {
		// Control is on in the settings. Without the mode the box keeps its
		// own use level and waits for "Use the plan": safe, and said.
		slog.Error("turn on the plan: the mode was not saved", "err", err)
	}
	slog.Info("audit: the owner turned on the plan from the app; restarting with control on")
	s.queueRestart(nil, func(err error) {
		if err != nil {
			job.fail(planSetupErrSave, err)
		}
	})
}

// planSetupCandidate is the live settings with control on and the owner's
// yes bound to this connection and to the meter that answers now, checked by
// the gates every way out of measurement mode passes.
func (s *Server) planSetupCandidate(live *config.Config) (*config.Config, error) {
	candidate := *live
	setup := config.Setup{}
	if live.Setup != nil {
		setup = *live.Setup
	}
	meter := live.SiteMeterDriver()
	id, ok := s.deps.SetupMeterIdentity(meter)
	if !ok || strings.TrimSpace(id) == "" {
		return nil, fmt.Errorf("%s has not said which device it is", meter)
	}
	setup.MeasurementOnly = false
	setup.ConnectionConfirmed, setup.EquipmentReviewed = true, true
	setup.GoalsReviewed, setup.PriceReviewed = true, true
	setup.ConnectionDigest, setup.MeterIdentity = live.SetupConnectionDigest(), id
	candidate.Setup = &setup
	checked := candidate
	checked.Drivers = append([]config.Driver(nil), candidate.Drivers...)
	checked.ResolveDriverPaths(filepath.Dir(s.deps.ConfigPath))
	if err := s.deps.SetupControlReady(&checked); err != nil {
		return nil, err
	}
	return &candidate, nil
}

// editSettings changes the settings as the setup page does: it reads them as
// GET /api/config gives them, secrets masked, and saves them through the
// same path as POST /api/config at the revision it read.
func (s *Server) editSettings(r *http.Request, change func(doc map[string]any)) error {
	read := httptest.NewRecorder()
	s.handleGetConfig(read, r)
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(read.Body.Bytes()))
	dec.UseNumber()
	if read.Code != http.StatusOK || dec.Decode(&doc) != nil {
		return errors.New("could not read the box's settings")
	}
	change(doc)
	body, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	save := r.Clone(r.Context())
	save.Method = http.MethodPost
	save.Body = io.NopCloser(bytes.NewReader(body))
	save.ContentLength = int64(len(body))
	save.Header.Set("Content-Type", "application/json")
	save.Header.Set("If-Match", read.Header().Get("ETag"))
	answer := httptest.NewRecorder()
	saved := false
	s.handlePostConfigWith(answer, save, false, s.deps.SaveConfig, func(*config.Config, []string) { saved = true })
	if saved {
		return nil
	}
	var refused struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(answer.Body.Bytes(), &refused) == nil && refused.Error != "" {
		return errors.New(refused.Error)
	}
	return fmt.Errorf("the settings were not saved (%d)", answer.Code)
}
