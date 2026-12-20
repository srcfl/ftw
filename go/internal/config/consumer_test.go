package config

import (
	"reflect"
	"strings"
	"testing"

	"github.com/srcfl/ftw/go/internal/consumers"
)

func consumerConfig(c *Consumer, siteMeter bool) *Config {
	http := Capabilities{HTTP: &HTTPCapability{AllowedHosts: []string{"shelly.local"}}}
	cfg := &Config{
		Site: Site{ControlIntervalS: 5, GridToleranceW: 42, WatchdogTimeoutS: 60, SmoothingAlpha: 0.3},
		Fuse: Fuse{MaxAmps: 16, Phases: 3, Voltage: 230},
		Drivers: []Driver{
			{Name: "meter", Lua: "drivers/pixii.lua", IsSiteMeter: !siteMeter, Capabilities: http},
			{Name: "bastu", Lua: "drivers/shelly.lua", IsSiteMeter: siteMeter, Consumer: c, Capabilities: http},
		},
	}
	return cfg
}

func TestConsumerValidates(t *testing.T) {
	if err := consumerConfig(&Consumer{Kind: "sauna", RunMinutes: 90, OnW: 500}, false).Validate(); err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
		c         *Consumer
		siteMeter bool
		want      string
	}{
		"kind":        {&Consumer{Kind: "jacuzzi"}, false, "kind"},
		"run":         {&Consumer{RunMinutes: 2000}, false, "run_minutes"},
		"negative on": {&Consumer{OnW: -1}, false, "on_w"},
		"site meter":  {&Consumer{Kind: "other"}, true, "site meter"},
		"phase 4":     {&Consumer{Phases: []int{4}}, false, "phases"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := consumerConfig(tc.c, tc.siteMeter).Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestConsumerCannotBeCountedApart(t *testing.T) {
	battery := consumerConfig(&Consumer{Kind: "other"}, false)
	battery.Drivers[len(battery.Drivers)-1].BatteryCapacityWh = 10_000
	if err := battery.Validate(); err == nil || !strings.Contains(err.Error(), "battery cannot be a consumer") {
		t.Fatalf("battery: err = %v", err)
	}
	charger := consumerConfig(&Consumer{Kind: "ev_charger"}, false)
	charger.Loadpoints = []Loadpoint{{ID: "garage", DriverName: charger.Drivers[len(charger.Drivers)-1].Name}}
	if err := charger.Validate(); err == nil || !strings.Contains(err.Error(), "cannot be a consumer") {
		t.Fatalf("loadpoint: err = %v", err)
	}
}

func TestConsumerMeters(t *testing.T) {
	cfg := consumerConfig(&Consumer{Kind: "sauna", RunMinutes: 90, OnW: 500, Phases: []int{1}}, false)
	cfg.Drivers = append(cfg.Drivers,
		Driver{Name: "nibe", Consumer: &Consumer{Kind: "heat_pump", PowerMetric: " hp_power_w "}},
		Driver{Name: "off", Disabled: true, Consumer: &Consumer{}},
	)
	got := cfg.ConsumerMeters()
	want := []consumers.Config{
		{Name: "bastu", Kind: consumers.KindSauna, RunMinutes: 90, OnW: 500, Phases: []int{1}},
		{Name: "nibe", Kind: consumers.KindHeatPump, PowerMetric: "hp_power_w"},
		// A disabled driver's part stays, so its learning is kept.
		{Name: "off", Kind: consumers.KindOther},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("meters = %+v", got)
	}
}

func TestConsumerYAML(t *testing.T) {
	cfg, err := Parse([]byte(`
fuse: { max_amps: 16, phases: 3, voltage: 230 }
drivers:
  - name: meter
    lua: drivers/pixii.lua
    is_site_meter: true
    capabilities: { http: { allowed_hosts: [meter.local] } }
  - name: bastu
    lua: drivers/shelly.lua
    capabilities: { http: { allowed_hosts: [shelly.local] } }
    consumer: { kind: sauna, run_minutes: 90, on_w: 500, phases: [2] }
`), ".")
	if err != nil {
		t.Fatal(err)
	}
	if c := cfg.Drivers[1].Consumer; c == nil || c.Kind != "sauna" || c.RunMinutes != 90 || c.OnW != 500 || len(c.Phases) != 1 || c.Phases[0] != 2 {
		t.Fatalf("consumer = %+v", c)
	}
}
