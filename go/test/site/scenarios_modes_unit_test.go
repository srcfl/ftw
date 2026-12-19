package site

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// m4Plan is one plan before the peak: discharge kW per quarter from the
// peak, then per quarter after the four peak hours.
func m4Plan(t *testing.T, peak float64, inPeak []float64, after []float64) c0Poll {
	t.Helper()
	p := c0Poll{T: peak - 60}
	at := int64(peak * 1000)
	for _, kw := range append(append([]float64{}, inPeak...), after...) {
		p.Actions = append(p.Actions, c0Action{SlotStartMs: at, SlotLenMin: 15, BatteryW: -kw * 1000})
		at += 15 * 60 * 1000
	}
	return p
}

func repeatKW(kw float64, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = kw
	}
	return out
}

func judgeM4Plan(t *testing.T, p c0Poll) bool {
	t.Helper()
	dir := t.TempDir()
	b, _ := json.Marshal(p)
	if err := os.WriteFile(filepath.Join(dir, "plan.jsonl"), append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	peak := p.T + 60
	d := &runData{dir: dir, marks: map[string]float64{"end": peak + 360}, meta: map[string]any{"peak": peak}}
	_, crits := judgeM4(d)
	for _, c := range crits {
		if c.Name == "every plan before the peak uses most of the battery in it" {
			return c.OK
		}
	}
	t.Fatal("criterion missing")
	return false
}

// The plan siterig/fast saw on 19 December (20261219-175415-88a148a3):
// 9 quarters at 5 kW in the peak, the rest of the peak and the evening on
// the house. It keeps 9 kWh for the house after the peak, which beats
// selling at the peak, and sells all the rest: 13.8 of the usable 24 kWh.
func TestM4APlanThatKeepsTheHouseLoadSellsMostOfTheRest(t *testing.T) {
	peak := 1_800_000_000.0
	in := append(repeatKW(5, 9), repeatKW(1.4, 7)...)
	after := repeatKW(3, 12) // 9 kWh
	if !judgeM4Plan(t, m4Plan(t, peak, in, after)) {
		t.Fatal("a plan that covers the house after the peak and sells the rest fails")
	}
}

// A plan that holds the battery through the peak still fails.
func TestM4APlanThatHoldsTheBatteryFails(t *testing.T) {
	peak := 1_800_000_000.0
	in := repeatKW(1.4, 16) // 5.6 kWh: the house only
	after := repeatKW(0.5, 12)
	if judgeM4Plan(t, m4Plan(t, peak, in, after)) {
		t.Fatal("a plan that keeps the battery through the peak passes")
	}
}
