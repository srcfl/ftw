package socfloor

import (
	"math"
	"testing"
)

func p(v float64) *float64 { return &v }

// The fixtures are arbitrary levels; none is a value the package could
// have built in.
func TestResolve(t *testing.T) {
	for _, tc := range []struct {
		name         string
		device, conf *float64
		want         Source
		fract        float64
		mismatch     bool
	}{
		{"inverter alone", p(0.25), nil, SourceInverter, 0.25, false},
		{"inverter overrides a config that differs", p(0.41), p(0.15), SourceInverter, 0.41, true},
		{"inverter overrides a lower config the same way", p(0.05), p(0.30), SourceInverter, 0.05, true},
		{"inverter and config agree", p(0.12), p(0.12), SourceInverter, 0.12, false},
		{"within float noise is the same", p(0.12), p(0.12 + MismatchTolerance/2), SourceInverter, 0.12, false},
		{"one percent apart is a mismatch", p(0.12), p(0.13), SourceInverter, 0.12, true},
		{"config when the inverter says nothing", nil, p(0.18), SourceConfig, 0.18, false},
		{"nothing at all", nil, nil, SourceUnknown, 0, false},
		{"zero from the inverter is a number", p(0), p(0.2), SourceInverter, 0, true},
	} {
		got := Resolve(tc.device, tc.conf)
		if got.Source != tc.want || got.Mismatch != tc.mismatch || (got.Known() && got.Fract != tc.fract) {
			t.Errorf("%s: got %+v; want source %s fract %v mismatch %v", tc.name, got, tc.want, tc.fract, tc.mismatch)
		}
		if (tc.conf == nil) != (got.Config == nil) {
			t.Errorf("%s: config not carried: %+v", tc.name, got)
		}
	}
	if Resolve(nil, nil).Known() {
		t.Error("unknown reports as known")
	}
}

func TestBackupEnergy(t *testing.T) {
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
	b := BackupEnergy([]Battery{
		{CapacityWh: 10000, SoC: 0.60, OffGrid: Resolve(p(0.08), nil)},
		{CapacityWh: 5000, SoC: 0.50, OffGrid: Resolve(nil, p(0.2))},
	})
	if !b.Complete || !near(b.UsableWh, 0.52*10000+0.30*5000) {
		t.Errorf("both known: %+v", b)
	}
	// A battery under its minimum adds nothing, and never subtracts.
	b = BackupEnergy([]Battery{
		{CapacityWh: 10000, SoC: 0.60, OffGrid: Resolve(p(0.08), nil)},
		{CapacityWh: 5000, SoC: 0.04, OffGrid: Resolve(p(0.10), nil)},
	})
	if !b.Complete || !near(b.UsableWh, 0.52*10000) {
		t.Errorf("one below its minimum: %+v", b)
	}
	// An unknown minimum makes the figure partial: no invented level.
	b = BackupEnergy([]Battery{
		{CapacityWh: 10000, SoC: 0.60, OffGrid: Resolve(p(0.08), nil)},
		{CapacityWh: 5000, SoC: 0.50, OffGrid: Resolve(nil, nil)},
	})
	if b.Complete || !near(b.UsableWh, 0.52*10000) {
		t.Errorf("one unknown: %+v", b)
	}
	if b := BackupEnergy(nil); b.Complete || b.UsableWh != 0 {
		t.Errorf("no batteries: %+v", b)
	}
}
