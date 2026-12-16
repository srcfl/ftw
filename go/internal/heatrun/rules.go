package heatrun

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/heatrules"
	"github.com/srcfl/ftw/go/internal/heattwin"
)

// The household's own rules (heatrules): they are asked as often as they would
// be if they were in charge, and what they say is shown and logged. Nothing is
// sent from here; rules_write.go sends the heat pump's when the owner asks.

const (
	rulesStateFile = "heat-rules.json"
	rulesLogFile   = "heat-rules.jsonl"
	rulesLogBytes  = 8 << 20
	rulesSaveEvery = 5 * time.Minute
	maxRoomAge     = 30 * time.Minute
)

// RulesNow is what the rules would do, and when each part was asked.
type RulesNow struct {
	PumpAt   *time.Time         `json:"pump_at,omitempty"`
	Pump     *heatrules.PumpOut `json:"pump,omitempty"`
	FloorsAt *time.Time         `json:"floors_at,omitempty"`
	Floors   []FloorNow         `json:"floors,omitempty"`
	// Writes is what was done with each of the pump's controls. Empty is
	// shadow.
	Writes []RuleWrite `json:"writes,omitempty"`
}

// FloorNow is one room's.
type FloorNow struct {
	Name string `json:"name"`
	heatrules.FloorOut
}

type rulesState struct {
	Pump   heatrules.PumpState   `json:"pump"`
	Floors heatrules.FloorsState `json:"floors"`
	Tank   heatrules.TankState   `json:"tank"`
}

type ruleRun struct {
	loaded bool
	state  rulesState
	now    *RulesNow
	saved  time.Time
	logged [2]string // the last pump and floors decision in the log
	door   map[string]time.Time
	held   map[string]held // by "driver/control": what the rules hold
}

func (s *Service) rulesLocked() {
	var cfg *config.Heat
	if s.in.Config != nil {
		cfg = s.in.Config()
	}
	if cfg == nil || cfg.Rules == nil || cfg.Validate() != nil {
		s.rules.now = nil
		return
	}
	r, now := &s.rules, s.in.Now()
	if !r.loaded {
		r.loaded = true
		r.door = map[string]time.Time{}
		if s.in.RulesDir != "" {
			if b, err := os.ReadFile(filepath.Join(s.in.RulesDir, rulesStateFile)); err == nil {
				if err := json.Unmarshal(b, &r.state); err != nil {
					slog.Warn("heat rules: the saved state cannot be read, starting anew", "err", err)
					r.state = rulesState{}
				}
			}
		}
	}
	p, f := cfg.Rules.Pump, cfg.Rules.Floors
	next := RulesNow{}
	if r.now != nil {
		next = *r.now
	}
	due := func(at *time.Time, every time.Duration) bool {
		return at == nil || !now.Truncate(every).Equal(at.Truncate(every))
	}
	askPump := p != nil && due(next.PumpAt, time.Duration(p.EveryMinutes)*time.Minute)
	askFloors := f != nil && due(next.FloorsAt, time.Minute)
	if p == nil {
		next.Pump, next.PumpAt = nil, nil
	}
	if f == nil {
		next.Floors, next.FloorsAt = nil, nil
	}
	if !askPump && !askFloors {
		r.now = &next
		return
	}
	slots, house := s.ruleSlots(now), s.house(now)
	changed := false
	if askPump {
		out := p.Decide(s.pumpIn(p, slots, house, now), &r.state.Pump, now.Location())
		next.Pump, next.PumpAt = &out, &now
		line := out
		line.Reasons, line.Windows = nil, nil
		changed = s.logRules(0, now, "pump", line, out) || changed
	}
	if askFloors {
		outs := f.Decide(s.floorsIn(p, f, slots, house, now), &r.state.Floors, now.Location())
		next.Floors, next.FloorsAt = make([]FloorNow, len(outs)), &now
		line := make([]*float64, len(outs))
		for i, o := range outs {
			next.Floors[i], line[i] = FloorNow{f.Rooms[i].Name, o}, o.SetC
		}
		changed = s.logRules(1, now, "floors", line, next.Floors) || changed
	}
	r.now = &next
	if s.in.RulesDir != "" && (changed || now.Sub(r.saved) >= rulesSaveEvery) {
		r.saved = now
		if err := saveRules(s.in.RulesDir, r.state); err != nil {
			slog.Warn("heat rules: the state was not saved", "err", err)
		}
	}
}

// saveRules replaces the state whole: a full disk leaves the old one.
func saveRules(dir string, st rulesState) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, rulesStateFile)
	if err := os.WriteFile(path+".tmp", b, 0o640); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// logRules appends a decision that is not the last one's, and says if it was.
func (s *Service) logRules(i int, now time.Time, what string, decision, all any) bool {
	d, err := json.Marshal(decision)
	if err != nil || string(d) == s.rules.logged[i] {
		return false
	}
	s.rules.logged[i] = string(d)
	if s.in.RulesDir == "" {
		return true
	}
	b, err := json.Marshal(map[string]any{"at": now, what: all})
	if err != nil {
		return true
	}
	path := filepath.Join(s.in.RulesDir, rulesLogFile)
	if fi, err := os.Stat(path); err == nil && fi.Size() > rulesLogBytes {
		_ = os.Rename(path, path+".1")
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	if err == nil {
		_, err = file.Write(append(bytes.TrimSpace(b), '\n'))
		if e := file.Close(); err == nil {
			err = e
		}
	}
	if err != nil {
		slog.Warn("heat rules: the log was not written", "err", err)
	}
	return true
}

// ruleSlots is the known prices by the quarter, from midnight or eight hours
// back.
func (s *Service) ruleSlots(now time.Time) []heatrules.Slot {
	if s.in.Prices == nil {
		return nil
	}
	from := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	if back := now.Add(-9 * time.Hour).Truncate(time.Hour); back.Before(from) {
		from = back
	}
	to := now.Add(48 * time.Hour)
	rows := s.in.Prices(from, to)
	var out []heatrules.Slot
	for t := from; t.Before(to); t = t.Add(slot) {
		if v, ok := priceAt(rows, t); ok {
			out = append(out, heatrules.Slot{Start: float64(t.Unix()), Len: slot.Seconds(), Price: v})
		}
	}
	return out
}

// fresh is a reading no older than age, or nil.
func (s *Service) fresh(key string, now time.Time, age time.Duration) *float64 {
	if key == "" || s.in.Latest == nil {
		return nil
	}
	driver, metric := splitKey(key)
	v, at, ok := s.in.Latest(driver, metric)
	if !ok || now.Sub(at) > age || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}

func (s *Service) pumpIn(p *heatrules.Pump, slots []heatrules.Slot, house []heattwin.Zone, now time.Time) heatrules.PumpIn {
	in := heatrules.PumpIn{Now: float64(now.Unix()), Slots: slots, Outdoor: map[int64]float64{},
		OutdoorC: s.fresh(p.Outdoor, now, maxReadingAge), HotWaterC: s.fresh(p.HotWaterTop, now, maxReadingAge)}
	if v := s.fresh(p.Offset, now, maxReadingAge); v != nil {
		in.CurveOffset = *v
	}
	if w := s.ruleWrite(); w != nil && w.HotWater != nil {
		in.HotWaterBusy = s.othersHold(w.HotWater.Control)
	}
	if s.in.Outdoor != nil {
		start := now.Truncate(time.Hour)
		for n := 48 * 4; n >= 12*4; n -= 12 * 4 {
			if o, ok := s.in.Outdoor(start, n); ok && len(o) == n {
				for h := 0; h < n/4; h++ {
					in.Outdoor[start.Add(time.Duration(h)*time.Hour).Unix()] = o[h*4]
				}
				break
			}
		}
	}
	byID, loops := map[string]heattwin.Variant{}, map[string]*float64{}
	for _, z := range house {
		byID[z.ID] = z.Challenger
		if z.Kind == heattwin.KindLoop {
			loops[z.Sensor] = z.Challenger.Off
		}
	}
	for _, c := range p.Rooms {
		r := heatrules.RoomIn{TempC: s.fresh(c.Sensor, now, 24*time.Hour), SetpointC: s.fresh(c.Setpoint, now, maxRoomAge), PausedC: loops[c.Sensor]}
		r.Fresh = s.fresh(c.Sensor, now, maxRoomAge) != nil
		in.Rooms = append(in.Rooms, r)
	}
	guess := func(id string) *heatrules.Guess {
		v := byID[id]
		if v.Status != "trusted" || v.Ahead == nil || v.Off == nil {
			return nil
		}
		return &heatrules.Guess{Ahead: *v.Ahead, Off: *v.Off}
	}
	hot := byID["hw3"]
	if byID["flow8"].Status == "trusted" && hot.Status == "trusted" && hot.Off != nil && guess("power8") != nil {
		in.Model = &heatrules.Model{Power3: guess("power3"), Power8: guess("power8"), HotWater: *hot.Off}
	}
	return in
}

func (s *Service) floorsIn(p *heatrules.Pump, f *heatrules.Floors, slots []heatrules.Slot, house []heattwin.Zone, now time.Time) heatrules.FloorsIn {
	in := heatrules.FloorsIn{Now: float64(now.Unix()), Slots: slots}
	if p != nil {
		if v := s.fresh(p.Offset, now, maxReadingAge); v != nil {
			in.PumpPreheating = *v >= 1
		}
	}
	on := func(key string) bool {
		v := s.fresh(key, now, maxReadingAge)
		return v != nil && *v > 0
	}
	for _, c := range f.Rooms {
		set := c.SetpointC
		r := heatrules.FloorIn{AirC: s.fresh(c.Air, now, maxReadingAge), FloorC: s.fresh(c.Floor, now, maxReadingAge),
			Limited: on(c.Limited), OnFloor: on(c.OnFloor), Heating: on(c.Heating), SetpointC: &set}
		if c.Door != "" {
			if on(c.Door) {
				s.rules.door[c.Name] = now
			}
			at, seen := s.rules.door[c.Name]
			r.DoorOpen = seen && now.Sub(at).Minutes() < c.DoorMinutes || on(c.Door)
		}
		for _, z := range house {
			if z.Sensor == c.Air && z.Kind == heattwin.KindAir && z.Response != nil && z.Challenger.Status == "trusted" {
				_, at := s.in.House()
				v := z.Response
				r.Response = &heatrules.Response{Now: v.Now, Off: v.Off, Full: v.Full, Keep: v.Keep, KW: v.KW, At: at.Unix()}
			}
		}
		in.Rooms = append(in.Rooms, r)
	}
	return in
}
