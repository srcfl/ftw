package heatrun

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/heatrules"
	"github.com/srcfl/ftw/go/internal/thermal"
)

// RuleWrite is what was done with one control.
type RuleWrite struct {
	Control string   `json:"control"`
	Value   *float64 `json:"value,omitempty"` // nil when the device runs itself
	Held    bool     `json:"held"`
	Did     string   `json:"did"`
}

// ruleWant is what the rules want of one control. Nil leaves it to the device.
type ruleWant struct {
	key    string
	value  *float64
	asset  thermal.AssetKind
	chills bool // it holds back the tank's heat
	urgent bool // the tank is cold: no waiting for min_interval_s
	blind  bool // the room's own reading is missing
	asked  *time.Time
	every  time.Duration // how often that rule is asked
}

// ruleWrite is where the rules are to be written, or nil in shadow.
func (s *Service) ruleWrite() *heatrules.Write {
	if s.in.Writer == nil || s.in.Config == nil {
		return nil
	}
	var cfg *config.Heat = s.in.Config()
	if cfg == nil || !cfg.Write || cfg.Rules == nil || cfg.Validate() != nil {
		return nil
	}
	return cfg.Rules.Write
}

// othersHold is whether someone other than the rules holds the control.
func (s *Service) othersHold(key string) bool {
	exp, ok := s.in.Writer.Active(splitKey(key))
	ours, mine := s.rules.held[key]
	return ok && (!mine || exp != ours.expiresMs)
}

func (s *Service) ruleWants(w *heatrules.Write, rules *heatrules.Config, r *RulesNow, now time.Time) []ruleWant {
	var wants []ruleWant
	if rules.Pump != nil && r.Pump != nil {
		wants = pumpWants(w, r.Pump)
		for i := range wants {
			wants[i].asked, wants[i].every = r.PumpAt, time.Duration(rules.Pump.EveryMinutes)*time.Minute
		}
	}
	if rules.Floors == nil || len(r.Floors) != len(rules.Floors.Rooms) {
		return wants
	}
	for i, room := range rules.Floors.Rooms {
		key, ok := w.Floors[room.Name]
		if !ok || r.Floors[i].Name != room.Name {
			continue
		}
		want := ruleWant{key: key, asset: thermal.AssetSpaceHeat, asked: r.FloorsAt, every: time.Minute,
			blind: s.fresh(room.Air, now, maxReadingAge) == nil}
		if v := r.Floors[i].SetC; v != nil && *v != room.SetpointC {
			want.value = v
		}
		wants = append(wants, want)
	}
	return wants
}

func pumpWants(w *heatrules.Write, out *heatrules.PumpOut) []ruleWant {
	var wants []ruleWant
	if c := w.Pause; c != nil {
		want := ruleWant{key: c.Control, asset: thermal.AssetSpaceHeat}
		if out.Pause {
			want.value, want.chills = &c.Value, true
		}
		wants = append(wants, want)
	}
	if w.Curve != "" {
		want := ruleWant{key: w.Curve, asset: thermal.AssetSpaceHeat}
		if out.CurveOffset != 0 {
			want.value = &out.CurveOffset
		}
		wants = append(wants, want)
	}
	if c := w.HotWater; c != nil {
		want := ruleWant{key: c.Control, asset: thermal.AssetDHW}
		switch out.HotWater {
		case heatrules.HotWaterEconomy:
			want.value, want.chills = &c.Economy, true
		case heatrules.HotWaterComfort:
			want.value = &c.Comfort
		}
		wants = append(wants, want)
	}
	return wants
}

// writeRulesLocked sends the devices what the rules last said. It runs at
// every refresh, not only when the rules are asked, so a tank that reaches
// its limit, a stale meter or a switched-off setting hands a device back
// within half a minute.
func (s *Service) writeRulesLocked(ctx context.Context) {
	r := &s.rules
	if r.held == nil {
		r.held = map[string]held{}
	}
	w := s.ruleWrite()
	if w == nil || r.now == nil {
		for key := range r.held {
			s.releaseFrom(ctx, r.held, key)
		}
		if r.now != nil {
			r.now.Writes = nil
		}
		return
	}
	now, rules := s.in.Now(), s.in.Config().Rules
	tank, cold := r.state.Tank, ""
	if rules.Pump != nil {
		cold = w.Tank.Check(&r.state.Tank, s.fresh(rules.Pump.HotWaterTop, now, maxReadingAge), now)
	}
	if (tank.UnderSince == nil) != (r.state.Tank.UnderSince == nil) || tank.Reheat != r.state.Tank.Reheat {
		if s.in.RulesDir != "" {
			if err := saveRules(s.in.RulesDir, r.state); err != nil {
				slog.Warn("heat rules: the state was not saved", "err", err)
			}
		}
	}
	stop := ""
	if s.in.SiteFresh == nil || !s.in.SiteFresh() {
		stop = "site meter is stale"
	}
	wants := s.ruleWants(w, rules, r.now, now)
	wanted := map[string]bool{}
	writes := make([]RuleWrite, len(wants))
	for i, want := range wants {
		wanted[want.key] = true
		writes[i] = RuleWrite{Control: want.key}
		why := stop
		switch {
		case why != "":
		case want.asked == nil || now.Sub(*want.asked) > 2*want.every:
			why = "the rules have not been asked lately"
		case want.blind:
			why = "the room's temperature is not read"
		case want.chills:
			why = cold
		}
		if want.value == nil {
			why = "the rules leave it alone"
		}
		if why == "" {
			want.urgent = cold != "" && want.asset == thermal.AssetDHW
			did, err := s.holdRule(ctx, want, now)
			writes[i].Did = did
			if err == nil {
				h := r.held[want.key]
				writes[i].Held, writes[i].Value = true, &h.value
				continue
			}
			why = err.Error()
		}
		s.releaseFrom(ctx, r.held, want.key)
		writes[i].Did = "device runs itself: " + why
	}
	for key := range r.held {
		if !wanted[key] {
			s.releaseFrom(ctx, r.held, key)
		}
	}
	// A new value, so a snapshot already handed out does not change.
	next := *r.now
	next.Writes = writes
	r.now = &next
}

// ruleWritable is Core's check against the control's own declaration. The
// rules move a device far from its default, so it must take itself back
// if FTW dies, and must be able to hand back each control alone.
func ruleWritable(c drivers.CatalogControl, want ruleWant) error {
	if c.Thermal == nil || c.Thermal.Asset != want.asset {
		return fmt.Errorf("the driver does not declare the control as %s", want.asset)
	}
	if c.Thermal.DeviceHoldMaxS == nil || !c.ReleaseAlone {
		return errors.New("the driver must declare device_hold_max_s and release_alone on the control")
	}
	in := c.Input
	if in.Min == nil || in.Max == nil || *want.value < *in.Min || *want.value > *in.Max {
		return errors.New("the value is outside the declared range")
	}
	return nil
}

// holdRule holds one control at the value wanted and says what it did. On an
// error the caller gives the control back if it is the rules'.
func (s *Service) holdRule(ctx context.Context, want ruleWant, now time.Time) (string, error) {
	driver, control := splitKey(want.key)
	if s.in.Control == nil {
		return "", errors.New("the control's declaration is not known")
	}
	decl, ok := s.in.Control(driver, control)
	if !ok {
		return "", errors.New("the control is not declared")
	}
	if err := ruleWritable(decl, want); err != nil {
		return "", err
	}
	if s.othersHold(want.key) || len(s.in.Writer.Displaces(driver, control)) > 0 {
		return "", errors.New("held by someone else")
	}
	value := *want.value
	ours, mine := s.rules.held[want.key]
	if mine {
		_, mine = s.in.Writer.Active(driver, control)
	}
	same := mine && !ours.releasing && ours.value == value
	if m := decl.Thermal.MinIntervalS; mine && !same && !ours.releasing && !want.urgent && m != nil && now.Sub(ours.changedAt) < time.Duration(*m)*time.Second {
		value, same = ours.value, true
	}
	if same && time.UnixMilli(ours.expiresMs).Sub(now) > 3*refreshEvery {
		return fmt.Sprintf("holding %g", value), nil
	}
	hold := min(defaultHold, time.Duration(*decl.Thermal.DeviceHoldMaxS)*time.Second)
	exp, err := s.in.Writer.Hold(ctx, driver, control, value, hold)
	if err != nil {
		// The driver has been put on its default.
		delete(s.rules.held, want.key)
		slog.Warn("heat rules: write failed", "control", want.key, "err", err)
		return "", fmt.Errorf("write failed: %w", err)
	}
	changed := now
	if same {
		changed = ours.changedAt
	}
	s.rules.held[want.key] = held{value: value, expiresMs: exp, changedAt: changed, hold: hold}
	if same {
		return fmt.Sprintf("holding %g", value), nil
	}
	return fmt.Sprintf("wrote %g", value), nil
}
