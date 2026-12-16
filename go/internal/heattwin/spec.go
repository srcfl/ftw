package heattwin

import (
	"fmt"
	"strings"
)

// Spec names where the house's signals are, each "<driver>/<metric>".
type Spec struct {
	// Pump is a heat pump's driver. It stands for every signal in pumpSignals
	// that Signals does not name.
	Pump string `json:"pump,omitempty"`
	// Signals names single readings, for a house whose heat comes from
	// something else or whose sensors are on other drivers: "out" outdoor °C,
	// "flow" supply water °C, "hw" hot water °C, "el" the heater's electricity
	// W and "vh" its heat to the house W. An empty name removes one the pump
	// would have given. Without "out" the weather forecast is used.
	Signals map[string]string `json:"signals,omitempty"`
	Gateway string            `json:"gateway,omitempty"` // driver of the loops
	Loops   []Loop            `json:"loops,omitempty"`
	Floors  []Floor           `json:"floors,omitempty"`
	Rooms   []Room            `json:"rooms,omitempty"`
	Meter   string            `json:"meter,omitempty"`
	PV      string            `json:"pv,omitempty"`
	Battery string            `json:"battery,omitempty"`
	EV      string            `json:"ev,omitempty"`
	Door    string            `json:"door,omitempty"`
	// Stove is a temperature, °C, in a room with a stove that is not among
	// Loops because the stove warms it. It only tells when there is a fire.
	Stove string `json:"stove,omitempty"`
}

// Loop is a room heated by the supply water: a floor loop or a radiator.
type Loop struct {
	Zone int    `json:"zone"`
	Name string `json:"name"`
	// Sensor and Open are the room's temperature and how open its valve is, in
	// per cent. Left out, they are the gateway's zone_<zone>_temp_c and
	// zone_<zone>_actuators_open_pct.
	Sensor string `json:"sensor,omitempty"`
	Open   string `json:"open,omitempty"`
}

// Floor is a room with an electric floor. Its driver reports the room, the
// floor and the power.
type Floor struct {
	Driver string  `json:"driver"`
	Name   string  `json:"name"`
	KW     float64 `json:"kw,omitempty"`     // the floor at full power
	Shower bool    `json:"shower,omitempty"` // a shower warms it
	Door   bool    `json:"door,omitempty"`   // the outer door cools it
}

// Room is a room with a heater of its own and no floor sensor: an electric
// radiator, an air-to-air heat pump.
type Room struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Sensor string  `json:"sensor"`       // °C
	Power  string  `json:"power"`        // W, the heater's
	KW     float64 `json:"kw,omitempty"` // Power at full output
	Shower bool    `json:"shower,omitempty"`
	Door   bool    `json:"door,omitempty"`
}

// pumpSignals are the metrics a heat pump's driver reports, by signal.
var pumpSignals = map[string]string{
	"out": "hp_outdoor_temp_c", "flow": "hp_flow_temp_c", "hw": "hp_hw_top_temp_c", "el": "hp_power_w", "vh": "house_heat_w",
}

// signal is where one reading is, empty when the house has none.
func (s Spec) signal(name string) string {
	if key, ok := s.Signals[name]; ok {
		return key
	}
	if s.Pump == "" {
		return ""
	}
	return s.Pump + "/" + pumpSignals[name]
}

func (s Spec) loopKeys(z Loop) (sensor, open string) {
	sensor, open = z.Sensor, z.Open
	if sensor == "" {
		sensor = fmt.Sprintf("%s/zone_%d_temp_c", s.Gateway, z.Zone)
	}
	if open == "" && s.Gateway != "" {
		open = fmt.Sprintf("%s/zone_%d_actuators_open_pct", s.Gateway, z.Zone)
	}
	return sensor, open
}

// heated is a room with a heater of its own, however it was declared.
type heated struct {
	id, name           string
	room, floor, power string // floor is empty without a floor sensor
	kw                 float64
	shower, door       bool
}

func (s Spec) heated() []heated {
	var out []heated
	for _, f := range s.Floors {
		out = append(out, heated{f.Driver, f.Name, f.Driver + "/room_temp_c", f.Driver + "/floor_temp_c", f.Driver + "/hp_power_w", f.KW, f.Shower, f.Door})
	}
	for _, r := range s.Rooms {
		out = append(out, heated{r.ID, r.Name, r.Sensor, "", r.Power, r.KW, r.Shower, r.Door})
	}
	return out
}

// validate refuses a spec that cannot be read one way.
func (s Spec) validate() error {
	key := func(what, v string, must bool) error {
		if v == "" && !must {
			return nil
		}
		if d, m, ok := strings.Cut(v, "/"); !ok || d == "" || m == "" {
			return fmt.Errorf("%s: %q is not \"<driver>/<metric>\"", what, v)
		}
		return nil
	}
	for name, v := range s.Signals {
		if _, ok := pumpSignals[name]; !ok {
			return fmt.Errorf("signals: %q is not a signal", name)
		}
		if err := key("signals."+name, v, false); err != nil {
			return err
		}
	}
	for what, v := range map[string]string{"meter": s.Meter, "pv": s.PV, "battery": s.Battery, "ev": s.EV, "door": s.Door, "stove": s.Stove} {
		if err := key(what, v, false); err != nil {
			return err
		}
	}
	zones := map[int]bool{}
	for _, z := range s.Loops {
		if zones[z.Zone] {
			return fmt.Errorf("loops: zone %d is listed twice", z.Zone)
		}
		zones[z.Zone] = true
		sensor, open := s.loopKeys(z)
		if err := key(fmt.Sprintf("loops: zone %d sensor", z.Zone), sensor, true); err != nil {
			return err
		}
		if err := key(fmt.Sprintf("loops: zone %d open", z.Zone), open, false); err != nil {
			return err
		}
	}
	ids := map[string]bool{}
	for _, f := range s.heated() {
		if f.id == "" || f.id == "fire" || ids[f.id] {
			return fmt.Errorf("floors and rooms: %q is empty, reserved or listed twice", f.id)
		}
		ids[f.id] = true
		if err := key(f.id+" sensor", f.room, true); err != nil {
			return err
		}
		if err := key(f.id+" power", f.power, true); err != nil {
			return err
		}
	}
	return nil
}
