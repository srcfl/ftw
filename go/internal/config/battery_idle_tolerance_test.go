package config

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// One range serves the owner's setting and a driver's declared default. Zero
// is not a tolerance: the config and the driver read it as "none set".
func TestValidBatteryIdleToleranceW(t *testing.T) {
	for _, tc := range []struct {
		w    float64
		want bool
	}{
		{100, true}, {150, true}, {500, true},
		{0, false}, {-1, false}, {99, false}, {99.9, false}, {500.1, false}, {501, false},
		{math.NaN(), false}, {math.Inf(1), false}, {math.Inf(-1), false},
	} {
		if got := ValidBatteryIdleToleranceW(tc.w); got != tc.want {
			t.Errorf("ValidBatteryIdleToleranceW(%v) = %v, want %v", tc.w, got, tc.want)
		}
	}
}

func TestBatteryIdleToleranceBounds(t *testing.T) {
	for _, tc := range []struct {
		name, line string
		want       *float64
		bad        bool
	}{
		{name: "unset", line: "soc_min: 0.1"},
		{name: "null", line: "idle_tolerance_w: null"},
		{name: "zero is the default", line: "idle_tolerance_w: 0", want: f64(0)},
		{name: "lowest", line: "idle_tolerance_w: 100", want: f64(100)},
		{name: "between", line: "idle_tolerance_w: 150", want: f64(150)},
		{name: "highest", line: "idle_tolerance_w: 500", want: f64(500)},
		{name: "negative", line: "idle_tolerance_w: -1", bad: true},
		{name: "under the default", line: "idle_tolerance_w: 50", bad: true},
		{name: "just under the default", line: "idle_tolerance_w: 99", bad: true},
		{name: "over the highest", line: "idle_tolerance_w: 501", bad: true},
		{name: "not a number", line: "idle_tolerance_w: .nan", bad: true},
		{name: "infinite", line: "idle_tolerance_w: .inf", bad: true},
		{name: "minus infinite", line: "idle_tolerance_w: -.inf", bad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := Parse([]byte(minimalYAML+"\nbatteries:\n  inverter:\n    "+tc.line+"\n"), t.TempDir())
			if tc.bad {
				if err == nil || !strings.Contains(err.Error(), "batteries.inverter.idle_tolerance_w must be 0 (default) or 100–500") {
					t.Fatalf("err = %v, want one that names the setting and its range", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := c.Batteries["inverter"].IdleToleranceW
			if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
				t.Fatalf("idle_tolerance_w = %v, want %v", got, tc.want)
			}
		})
	}
}

// Settings sends JSON and saves a cleared number as null.
func TestBatteryIdleToleranceRoundTrips(t *testing.T) {
	var cleared Battery
	if err := json.Unmarshal([]byte(`{"idle_tolerance_w":null}`), &cleared); err != nil || cleared.IdleToleranceW != nil {
		t.Fatalf("null loaded as %v, err %v; want unset", cleared.IdleToleranceW, err)
	}
	for _, format := range []struct {
		name      string
		marshal   func(any) ([]byte, error)
		unmarshal func([]byte, any) error
	}{
		{"json", json.Marshal, json.Unmarshal},
		{"yaml", yaml.Marshal, yaml.Unmarshal},
	} {
		t.Run(format.name, func(t *testing.T) {
			raw, err := format.marshal(Battery{IdleToleranceW: f64(150)})
			if err != nil {
				t.Fatal(err)
			}
			var got Battery
			if err := format.unmarshal(raw, &got); err != nil || got.IdleToleranceW == nil || *got.IdleToleranceW != 150 {
				t.Fatalf("%s came back as %+v, err %v", raw, got, err)
			}
			if raw, err = format.marshal(Battery{}); err != nil || strings.Contains(string(raw), "idle_tolerance_w") {
				t.Fatalf("an unset tolerance was written: %s, err %v", raw, err)
			}
		})
	}
}
