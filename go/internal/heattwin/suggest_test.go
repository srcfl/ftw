package heattwin

import (
	"reflect"
	"strings"
	"testing"
)

func TestSuggestNamesWhatTheDriversReport(t *testing.T) {
	got := Suggest(map[string][]string{
		"HP":    {"hp_flow_temp_c", "hp_hw_top_temp_c", "hp_outdoor_temp_c", "hp_power_w", "house_heat_w"},
		"GW":    {"zone_2_temp_c", "zone_1_temp_c", "zone_1_actuators_open_pct", "zone_2_actuators_open_pct", "zone_1_setpoint_c"},
		"bath":  {"room_temp_c", "floor_temp_c", "hp_power_w"},
		"study": {"room_temp_c", "hp_power_w"},
		"METER": {"meter_l1_a"},
	}, map[string][]string{"meter": {"METER"}, "pv": {"PV"}, "battery": {"b1", "b2"}})
	want := Spec{Pump: "HP", Gateway: "GW", Loops: []Loop{{Zone: 1, Name: "Zone 1"}, {Zone: 2, Name: "Zone 2"}},
		Floors: []Floor{{Driver: "bath", Name: "bath"}},
		Rooms:  []Room{{ID: "study", Name: "study", Sensor: "study/room_temp_c", Power: "study/hp_power_w"}},
		Meter:  "METER/meter_w", PV: "PV/pv_w"}
	if got == nil || !reflect.DeepEqual(got.Spec, want) {
		t.Fatalf("%+v", got)
	}
	if err := got.Spec.validate(); err != nil {
		t.Error(err)
	}
	if len(got.Missing) != 1 || !strings.Contains(got.Missing[0], "battery") {
		t.Errorf("missing %q", got.Missing)
	}
}

// A heat pump that reports less gives a spec that names only what is there.
func TestSuggestSaysWhatAPumpLacks(t *testing.T) {
	got := Suggest(map[string][]string{"HP": {"hp_outdoor_temp_c", "hp_hw_top_temp_c"}}, nil)
	if got == nil {
		t.Fatal("nothing")
	}
	if err := got.Spec.validate(); err != nil {
		t.Error(err)
	}
	for name, want := range map[string]string{"out": "HP/hp_outdoor_temp_c", "hw": "HP/hp_hw_top_temp_c", "flow": "", "el": "", "vh": ""} {
		if s := got.Spec.signal(name); s != want {
			t.Errorf("%s: %q, want %q", name, s, want)
		}
	}
	if len(got.Missing) != 2 {
		t.Errorf("missing %q", got.Missing)
	}
	if newModel(got.Spec) == nil {
		t.Error("no model")
	}
}

func TestSuggestWithoutHeating(t *testing.T) {
	if got := Suggest(map[string][]string{"METER": {"meter_l1_a"}, "car": {"soc"}}, map[string][]string{"meter": {"METER"}}); got != nil {
		t.Fatalf("%+v", got)
	}
	for _, m := range []map[string][]string{
		{"a": {"hp_flow_temp_c"}, "b": {"hp_flow_temp_c"}},
		{"a": {"zone_1_temp_c"}, "b": {"zone_1_temp_c"}},
	} {
		got := Suggest(m, nil)
		if got == nil || got.Spec.validate() != nil || !strings.Contains(strings.Join(got.Missing, "\n"), "more than one") {
			t.Errorf("%+v", got)
		}
	}
}
