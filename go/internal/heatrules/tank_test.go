package heatrules

import (
	"strings"
	"testing"
	"time"
)

func TestTankLimits(t *testing.T) {
	start := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	type step struct {
		min  int
		c    float64 // 0 is no reading
		held bool    // its heat may be held back
	}
	for name, c := range map[string]struct {
		tank  *Tank
		steps []step
	}{
		"a dip of under two hours":       {nil, []step{{0, 55, true}, {10, 49, true}, {129, 46, true}, {130, 50, true}, {140, 49, true}, {259, 49, true}}},
		"two hours under the floor":      {nil, []step{{0, 49, true}, {119, 48, true}, {120, 48, false}, {150, 49.9, false}, {160, 50, true}}},
		"under the minimum":              {nil, []step{{0, 55, true}, {5, 44.9, false}, {10, 47, false}, {15, 50, true}}},
		"no reading stops the holding":   {nil, []step{{0, 55, true}, {5, 0, false}, {10, 55, true}}},
		"the timer runs on while unread": {nil, []step{{0, 49, true}, {60, 0, false}, {120, 49, false}}},
		"the owner's own limits":         {&Tank{FloorC: 45, MinC: 40, MaxUnderMins: 30}, []step{{0, 45, true}, {1, 41, true}, {30, 41, true}, {31, 41, false}}},
		"no time under the floor":        {&Tank{FloorC: 50, MinC: 45}, []step{{0, 50, true}, {1, 49.9, false}}},
	} {
		var st TankState
		for _, s := range c.steps {
			var top *float64
			if s.c != 0 {
				v := s.c
				top = &v
			}
			if why := c.tank.Check(&st, top, start.Add(time.Duration(s.min)*time.Minute)); (why == "") != s.held {
				t.Errorf("%s: at %d min and %.1f °C: %q", name, s.min, s.c, why)
			}
		}
	}
}

// A clock that jumps back must not start a timer that never ends.
func TestTankTimerAfterTheClockJumpsBack(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	ahead, c := now.Add(24*time.Hour), 49.0
	st := TankState{UnderSince: &ahead}
	var tank *Tank
	tank.Check(&st, &c, now)
	if why := tank.Check(&st, &c, now.Add(2*time.Hour)); why == "" {
		t.Fatal("still held back two hours later")
	}
}

func TestWriteIsRefusedWhenUnclear(t *testing.T) {
	pump := &Pump{HotWaterTop: "hp/hw"}
	pause := &PauseControl{Control: "hp/sg", Value: 3}
	for name, c := range map[string]struct {
		w    *Write
		p    *Pump
		want string
	}{
		"fine":         {&Write{Pause: pause, Curve: "hp/curve", HotWater: &HotWaterControl{"hp/dhw", 0, 2}}, pump, ""},
		"only a curve": {&Write{Curve: "hp/curve"}, &Pump{}, ""},
		"no pump":      {&Write{Curve: "hp/curve"}, nil, "there are none"},
		"nothing":      {&Write{}, pump, "at least one"},
		"not a key":    {&Write{Curve: "curve"}, pump, "must be"},
		"twice":        {&Write{Pause: pause, Curve: "hp/sg"}, pump, "twice"},
		"one mode":     {&Write{HotWater: &HotWaterControl{"hp/dhw", 1, 1}}, pump, "must differ"},
		"blind pause":  {&Write{Pause: pause}, &Pump{}, "hot_water_top"},
		"tank":         {&Write{Pause: pause, Tank: &Tank{FloorC: 45, MinC: 50}}, pump, "min_c"},
	} {
		err := c.w.validate(c.p)
		if (err == nil) != (c.want == "") || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}
