package heattwin

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
)

// Suggestion is a spec made from what the drivers report, for the owner to
// look through, name the rooms in and save as heat-twin.json.
type Suggestion struct {
	Spec Spec `json:"spec"`
	// Missing says what the house lacks or the owner must choose.
	Missing []string `json:"missing,omitempty"`
}

var zoneTemp = regexp.MustCompile(`^zone_(\d{1,3})_temp_c$`)

// missingSignal is what is not learned without a heat pump's reading.
var missingSignal = []struct{ name, what string }{
	{"flow", "supply water temperature, so the water-heated rooms and the supply water are not learned"},
	{"hw", "hot water temperature, so the hot water is not learned"},
	{"el", "electricity use, so the pump's power is not learned"},
}

// Suggest reads metrics, each driver's metric names, and power, the drivers
// that report each kind of power ("meter", "pv", "battery", "ev"). It names
// only readings it was given. Nil when no heating is among them.
func Suggest(metrics, power map[string][]string) *Suggestion {
	var out Suggestion
	s := &out.Spec
	miss := func(format string, a ...any) { out.Missing = append(out.Missing, fmt.Sprintf(format, a...)) }
	var pumps, gateways []string
	zones := map[string][]int{}
	for _, d := range slices.Sorted(maps.Keys(metrics)) {
		has := func(m string) bool { return slices.Contains(metrics[d], m) }
		for _, m := range metrics[d] {
			if z := zoneTemp.FindStringSubmatch(m); z != nil {
				n, _ := strconv.Atoi(z[1])
				zones[d] = append(zones[d], n)
			}
		}
		switch {
		case len(zones[d]) > 0:
			gateways = append(gateways, d)
		case has("room_temp_c") && has("floor_temp_c") && has("hp_power_w"):
			s.Floors = append(s.Floors, Floor{Driver: d, Name: d})
		case has("room_temp_c") && has("hp_power_w"):
			s.Rooms = append(s.Rooms, Room{ID: d, Name: d, Sensor: d + "/room_temp_c", Power: d + "/hp_power_w"})
		case has("hp_flow_temp_c") || has("hp_hw_top_temp_c") || has("hp_outdoor_temp_c"):
			pumps = append(pumps, d)
		}
	}
	if len(pumps)+len(gateways)+len(s.Floors)+len(s.Rooms) == 0 {
		return nil
	}
	if len(pumps) > 0 {
		s.Pump = pumps[0]
		for name, m := range pumpSignals {
			if !slices.Contains(metrics[s.Pump], m) {
				if s.Signals == nil {
					s.Signals = map[string]string{}
				}
				s.Signals[name] = ""
			}
		}
		for _, m := range missingSignal {
			if _, gone := s.Signals[m.name]; gone {
				miss("%s does not report %s; name another driver's reading as signals.%s if there is one", s.Pump, m.what, m.name)
			}
		}
	}
	if len(pumps) > 1 {
		miss("more than one heat pump reports (%v); only one can be learned", pumps)
	}
	if len(gateways) > 0 {
		s.Gateway = gateways[0]
		slices.Sort(zones[s.Gateway])
		for _, n := range zones[s.Gateway] {
			z := Loop{Zone: n, Name: fmt.Sprintf("Zone %d", n)}
			s.Loops = append(s.Loops, z)
			if _, open := s.loopKeys(z); !slices.Contains(metrics[s.Gateway], open[len(s.Gateway)+1:]) {
				miss("%s does not report how open zone %d's valve is", s.Gateway, n)
			}
		}
		if len(pumps) == 0 {
			miss("no supply water temperature; name it as signals.flow, or the water-heated rooms are not learned")
		}
	}
	if len(gateways) > 1 {
		miss("more than one driver reports zones (%v); add the others' rooms by hand with sensor and open", gateways)
	}
	for _, k := range []struct {
		kind string
		to   *string
	}{{"meter", &s.Meter}, {"pv", &s.PV}, {"battery", &s.Battery}, {"ev", &s.EV}} {
		switch ds := power[k.kind]; {
		case len(ds) == 1:
			*k.to = ds[0] + "/" + k.kind + "_w"
		case len(ds) > 1:
			miss("more than one driver reports %s (%v); choose one", k.kind, ds)
		}
	}
	return &out
}
