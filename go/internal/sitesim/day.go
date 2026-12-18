package sitesim

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Day is one household day to run closed loop: what the house used and the
// panels gave each quarter, the prices, the battery and the grid limits. A
// day directory holds one Day per file, as JSON or gzipped JSON
// (*.json, *.json.gz). Signs: LoadW and PVW are both positive magnitudes.
//
// Series may run past Slots into the next day. The runner scores the first
// Slots; the rest is what a planner could see beyond midnight: the next
// day's prices from NextDayPricesAtSlot, and its load and PV for a perfect
// forecast.
type Day struct {
	ID       string    `json:"id"`             // any stable name; no household facts
	Kind     string    `json:"kind,omitempty"` // free-form tags, such as "winter pv"
	Timezone string    `json:"timezone"`       // IANA zone of the site
	Start    time.Time `json:"start"`          // local midnight
	SlotMin  int       `json:"slot_min"`       // 15
	Slots    int       `json:"slots"`          // slots scored, 96 on most days

	LoadW   []float64 `json:"load_w"`   // house load without battery or EV, W
	PVW     []float64 `json:"pv_w"`     // available PV, W
	BuyOre  []float64 `json:"buy_ore"`  // import price, öre/kWh, all in
	SellOre []float64 `json:"sell_ore"` // export price, öre/kWh; may be negative
	// NextDayPricesAtSlot is the slot at which prices past Slots become
	// known, as day-ahead prices are published around 13:00. Zero: known
	// from the start.
	NextDayPricesAtSlot int `json:"next_day_prices_at_slot,omitempty"`

	Battery    DayBattery `json:"battery"`
	FuseA      float64    `json:"fuse_a"`                 // main fuse per phase, three phases
	MaxImportW float64    `json:"max_import_w,omitempty"` // 0: the fuse
	MaxExportW float64    `json:"max_export_w,omitempty"` // 0: the fuse
	// Mode is the planner's mode: arbitrage, passive_arbitrage or
	// self_consumption. Empty is passive_arbitrage.
	Mode string `json:"mode,omitempty"`

	// Forecasts are the box's own forecasts, each issued at FromSlot and
	// covering the slots from there. A runner that plans on the box's
	// forecast uses the latest issued at or before the slot it plans in.
	Forecasts []DayForecast `json:"forecasts,omitempty"`
}

// DayBattery is the battery as the planner was told it.
type DayBattery struct {
	CapacityWh    float64 `json:"capacity_wh"`
	SoC           float64 `json:"soc"` // at Start, 0..1
	MinSoC        float64 `json:"min_soc"`
	MaxSoC        float64 `json:"max_soc"`
	MaxChargeW    float64 `json:"max_charge_w"`
	MaxDischargeW float64 `json:"max_discharge_w"`
	ChargeEff     float64 `json:"charge_efficiency,omitempty"`    // 0: 0.95
	DischargeEff  float64 `json:"discharge_efficiency,omitempty"` // 0: 0.95
}

// DayForecast is one forecast snapshot: LoadW[0] and PVW[0] are for slot
// FromSlot.
type DayForecast struct {
	FromSlot int       `json:"from_slot"`
	LoadW    []float64 `json:"load_w"`
	PVW      []float64 `json:"pv_w"`
}

// SlotLen is the length of one slot.
func (d *Day) SlotLen() time.Duration { return time.Duration(d.SlotMin) * time.Minute }

// Location is the day's zone.
func (d *Day) Location() (*time.Location, error) { return time.LoadLocation(d.Timezone) }

// Validate reports the first thing that makes the day unusable.
func (d *Day) Validate() error {
	switch {
	case d.ID == "":
		return errors.New("no id")
	case d.SlotMin <= 0 || 24*60%d.SlotMin != 0:
		return fmt.Errorf("slot of %d min", d.SlotMin)
	case d.Slots <= 0:
		return errors.New("no slots")
	case d.Start.IsZero():
		return errors.New("no start")
	case !(d.FuseA > 0):
		return errors.New("no fuse")
	case !(d.Battery.CapacityWh >= 0) || d.Battery.SoC < 0 || d.Battery.SoC > 1:
		return errors.New("battery out of range")
	case d.Battery.MinSoC < 0 || d.Battery.MaxSoC > 1 || d.Battery.MinSoC >= d.Battery.MaxSoC:
		return fmt.Errorf("SoC window %.2f-%.2f", d.Battery.MinSoC, d.Battery.MaxSoC)
	}
	if _, err := d.Location(); err != nil {
		return err
	}
	for name, s := range map[string][]float64{"load_w": d.LoadW, "pv_w": d.PVW, "buy_ore": d.BuyOre, "sell_ore": d.SellOre} {
		if len(s) < d.Slots {
			return fmt.Errorf("%s has %d slots, want at least %d", name, len(s), d.Slots)
		}
		for i, v := range s {
			if math.IsNaN(v) || math.IsInf(v, 0) || (v < 0 && (name == "load_w" || name == "pv_w")) {
				return fmt.Errorf("%s[%d] = %v", name, i, v)
			}
		}
	}
	if len(d.BuyOre) != len(d.SellOre) {
		return errors.New("buy_ore and sell_ore differ in length")
	}
	for i, f := range d.Forecasts {
		if f.FromSlot < 0 || f.FromSlot >= d.Slots || len(f.LoadW) == 0 || len(f.LoadW) != len(f.PVW) {
			return fmt.Errorf("forecast %d is malformed", i)
		}
		if i > 0 && f.FromSlot <= d.Forecasts[i-1].FromSlot {
			return fmt.Errorf("forecast %d is out of order", i)
		}
	}
	return nil
}

// ForecastAt is the forecast load and PV for slot, as the box's latest
// forecast issued at or before the slot at known saw it. Past a snapshot's
// end it repeats the snapshot a day earlier. ok is false without one.
func (d *Day) ForecastAt(known, slot int) (loadW, pvW float64, ok bool) {
	i := -1
	for j, f := range d.Forecasts {
		if f.FromSlot <= known {
			i = j
		}
	}
	if i < 0 {
		if len(d.Forecasts) == 0 {
			return 0, 0, false
		}
		i = 0 // the box's first of the day, before it was issued
	}
	f := d.Forecasts[i]
	k := slot - f.FromSlot
	day := 24 * 60 / d.SlotMin
	for k >= len(f.LoadW) && k >= day {
		k -= day
	}
	if k < 0 || k >= len(f.LoadW) {
		k = min(max(k, 0), len(f.LoadW)-1)
	}
	return f.LoadW[k], f.PVW[k], true
}

// ActualAt is the true load and PV for slot; past the series it repeats the
// day before.
func (d *Day) ActualAt(slot int) (loadW, pvW float64) {
	day := 24 * 60 / d.SlotMin
	for slot >= len(d.LoadW) && slot >= day {
		slot -= day
	}
	slot = min(max(slot, 0), len(d.LoadW)-1)
	return d.LoadW[slot], d.PVW[min(slot, len(d.PVW)-1)]
}

// NoBatteryCostOre is what the day's first Slots cost with neither battery
// nor control: the house takes what the panels do not give, export is
// capped at MaxExportW (or the fuse) and the rest curtailed.
func (d *Day) NoBatteryCostOre() (costOre, importWh, exportWh float64) {
	h := d.SlotLen().Hours()
	maxExport := d.MaxExportW
	if maxExport <= 0 {
		maxExport = d.FuseA * 230 * 3
	}
	for i := range d.Slots {
		net := d.LoadW[i] - d.PVW[i]
		imp, exp := math.Max(0, net)*h, math.Min(math.Max(0, -net), maxExport)*h
		importWh += imp
		exportWh += exp
		costOre += (imp*d.BuyOre[i] - exp*d.SellOre[i]) / 1000
	}
	return costOre, importWh, exportWh
}

// LoadDay reads one day file, gzipped when it ends in .gz.
func LoadDay(path string) (*Day, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		defer gz.Close()
		r = gz
	}
	var d Day
	if err := json.NewDecoder(r).Decode(&d); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := d.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &d, nil
}

// DayFiles lists the day files under dir, sorted.
func DayFiles(dir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !e.IsDir() && (strings.HasSuffix(path, ".json") || strings.HasSuffix(path, ".json.gz")) {
			out = append(out, path)
		}
		return nil
	})
	slices.Sort(out)
	return out, err
}
