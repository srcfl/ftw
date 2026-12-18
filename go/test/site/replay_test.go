//go:build unix

package site

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---- real households' days, replayed in the house ----
//
// A replay scenario runs one day a household shared for research (schema
// contract/research-episode-v1.schema.json): its load and solar each
// quarter drive the house, its prices go through the price server, and its
// battery and fuse size the house. The days are private. They are read where they lie and
// never copied: a run keeps only what its verdict needs, in its
// own run directory, and names a day by its kind, not its household or date.
//
// FTW_RESEARCH_DATA is the shared copy of the days, one directory per
// household and a JSON file per day (<research_id>/YYYY-MM-DD.json; .json.gz
// is read too). Unset, it is ~/.local/share/ftw-research/episodes where that
// exists; without either the replays skip.

// replayKinds are the kinds of day the sample takes, one day each.
var replayKinds = []string{"winter", "summer", "snow", "highload", "gaps"}

// quartersPerDay is a day's slots.
const quartersPerDay = 96

// replayLeadQ is the quarters FTW runs before the day: its start, and a
// plan before midnight. A fast clock stretches a start, about 30 s at 20x.
const replayLeadQ = 2

// replayEpisode is the part of a research episode a replay reads.
type replayEpisode struct {
	EpisodeID string `json:"episode_id"`
	Regime    string `json:"regime"`
	Coverage  struct {
		Load  float64 `json:"load"`
		Price float64 `json:"price"`
	} `json:"coverage"`
	LoadW    []*float64 `json:"actual_load_w"`
	PVW      []*float64 `json:"actual_pv_w"`
	BuyOre   []*float64 `json:"price_buy_ore"`
	SellOre  []*float64 `json:"price_sell_ore"`
	Measured struct {
		GridW []*float64 `json:"grid_w"`
		EVW   []*float64 `json:"ev_w"`
		SoC   []*float64 `json:"battery_soc"`
	} `json:"measured"`
	Site struct {
		MaxImportW float64 `json:"max_import_w"`
		Battery    struct {
			CapacityWh float64 `json:"capacity_wh"`
			InitialSoC float64 `json:"initial_soc"`
			MinSoC     float64 `json:"min_soc"`
		} `json:"battery"`
		Meta struct {
			Zone  string `json:"zone"`
			Month int    `json:"month"`
		} `json:"meta"`
	} `json:"site"`
}

func readEpisode(path string) (*replayEpisode, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var rd io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		z, err := gzip.NewReader(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		rd = z
	}
	var ep replayEpisode
	if err := json.NewDecoder(rd).Decode(&ep); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	if len(ep.LoadW) != quartersPerDay || len(ep.PVW) != quartersPerDay || len(ep.BuyOre) != quartersPerDay || len(ep.SellOre) != quartersPerDay {
		return nil, fmt.Errorf("%s: not 96 quarters", filepath.Base(path))
	}
	return &ep, nil
}

// replayDay is a day's summary, for the sample.
type replayDay struct {
	path      string
	household string // the directory: one household
	key       string // the order the sample takes days in
	month     int
	loadKWh   float64
	pvKWh     float64
	loadCover float64
}

func sumKWh(ws []*float64) float64 {
	s := 0.0
	for _, w := range ws {
		if w != nil {
			s += *w / 4 / 1000
		}
	}
	return s
}

// replayable is whether a day can drive the house and price the run: a
// battery, every price and at least half the load.
func replayable(ep *replayEpisode) bool {
	if ep.Site.Battery.CapacityWh <= 0 || ep.Coverage.Load < 0.5 {
		return false
	}
	for i := 0; i < quartersPerDay; i++ {
		if ep.BuyOre[i] == nil || ep.SellOre[i] == nil {
			return false
		}
	}
	return true
}

// replayDays reads every day under dir that can be replayed.
func replayDays(dir string) ([]replayDay, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*", "*.json"))
	if err != nil {
		return nil, err
	}
	gz, _ := filepath.Glob(filepath.Join(dir, "*", "*.json.gz"))
	files = append(files, gz...)
	sort.Strings(files)
	var out []replayDay
	for _, f := range files {
		ep, err := readEpisode(f)
		if err != nil || !replayable(ep) {
			continue
		}
		h := sha256.Sum256([]byte("ftw-site-replay/1 " + ep.EpisodeID))
		out = append(out, replayDay{path: f, household: filepath.Base(filepath.Dir(f)), key: hex.EncodeToString(h[:]),
			month: ep.Site.Meta.Month, loadKWh: sumKWh(ep.LoadW), pvKWh: sumKWh(ep.PVW), loadCover: ep.Coverage.Load})
	}
	return out, nil
}

// pickReplayDays takes one day of each kind: the first in a fixed order
// that is not taken yet, from a household not taken yet where one is left.
// The same days give the same sample.
func pickReplayDays(days []replayDay) map[string]replayDay {
	sorted := append([]replayDay(nil), days...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].key < sorted[j].key })
	// The best day for solar each household had in each month.
	bestPV := map[string]float64{}
	var loads []float64
	for _, d := range sorted {
		k := fmt.Sprintf("%s/%d", d.household, d.month)
		bestPV[k] = math.Max(bestPV[k], d.pvKWh)
		loads = append(loads, d.loadKWh)
	}
	sort.Float64s(loads)
	highLoad := math.Inf(1)
	if len(loads) > 0 {
		highLoad = loads[len(loads)*95/100]
	}
	in := func(m int, ms ...int) bool {
		for _, x := range ms {
			if m == x {
				return true
			}
		}
		return false
	}
	is := map[string]func(d replayDay) bool{
		"winter": func(d replayDay) bool { return in(d.month, 12, 1, 2) && d.loadCover == 1 },
		"summer": func(d replayDay) bool { return in(d.month, 5, 6, 7, 8) && d.loadCover == 1 && d.pvKWh >= 5 },
		// Panels that make power on other days of the month, under snow.
		"snow": func(d replayDay) bool {
			return in(d.month, 11, 12, 1, 2, 3) && d.pvKWh < 0.2 && bestPV[fmt.Sprintf("%s/%d", d.household, d.month)] >= 2
		},
		"highload": func(d replayDay) bool { return d.loadKWh >= highLoad },
		"gaps":     func(d replayDay) bool { return d.loadCover < 0.95 },
	}
	out := map[string]replayDay{}
	takenDay, takenHouse := map[string]bool{}, map[string]bool{}
	for _, kind := range replayKinds {
		for _, freshHouse := range []bool{true, false} {
			for _, d := range sorted {
				if !is[kind](d) || takenDay[d.path] || (freshHouse && takenHouse[d.household]) {
					continue
				}
				out[kind] = d
				takenDay[d.path], takenHouse[d.household] = true, true
				break
			}
			if _, ok := out[kind]; ok {
				break
			}
		}
	}
	return out
}

// replaySet parses FTW_SITE=replay (every kind) or replay:<kind>,<kind>.
// Without the research data each is skipped.
func replaySet(which string) ([]scenario, bool) {
	var kinds []string
	switch {
	case which == "replay":
		kinds = replayKinds
	case strings.HasPrefix(which, "replay:"):
		kinds = strings.Split(strings.TrimPrefix(which, "replay:"), ",")
	default:
		return nil, false
	}
	dir := researchDataDir()
	var picked map[string]replayDay
	skip := ""
	if dir == "" {
		skip = "FTW_RESEARCH_DATA is not set: the households' days are private and not in the repository"
	} else if days, err := replayDays(dir); err != nil || len(days) == 0 {
		skip = fmt.Sprintf("no replayable day in FTW_RESEARCH_DATA (%v)", err)
	} else {
		picked = pickReplayDays(days)
	}
	var out []scenario
	for _, kind := range kinds {
		kind := strings.TrimSpace(kind)
		sc := scenario{name: "replay-" + kind, dir: "replay-" + kind, minutes: 75, judge: judgeReplay}
		day, ok := picked[kind]
		switch {
		case skip != "":
			sc.skip = skip
		case !ok:
			sc.skip = fmt.Sprintf("no day of kind %q in the sample", kind)
		default:
			sc.run = func(c *runCtx) (map[string]any, error) { return runReplay(c, kind, day.path) }
		}
		out = append(out, sc)
	}
	return out, true
}

// researchDataDir is FTW_RESEARCH_DATA, else the default copy if it
// exists, else "".
func researchDataDir() string {
	if d := os.Getenv("FTW_RESEARCH_DATA"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	d := filepath.Join(home, ".local", "share", "ftw-research", "episodes")
	if st, err := os.Stat(d); err == nil && st.IsDir() {
		return d
	}
	return ""
}

// recordedReplay is each replay recorded in dir, for TestJudge: the verdict
// reads only the run directory.
func recordedReplay(dir string) []scenario {
	files, _ := filepath.Glob(filepath.Join(dir, "replay-*", "meta.json"))
	sort.Strings(files)
	var out []scenario
	for _, f := range files {
		name := filepath.Base(filepath.Dir(f))
		out = append(out, scenario{name: name, dir: name, judge: judgeReplay})
	}
	return out
}

// nextDayPath is the household's next day's file, if it shared it:
// YYYY-MM-DD.json, or the older ftw-<id>-dYYYYMMDD.json.gz.
func nextDayPath(path string) string {
	base := filepath.Base(path)
	var next string
	if day, err := time.Parse("2006-01-02.json", base); err == nil {
		next = day.AddDate(0, 0, 1).Format("2006-01-02.json")
	} else if i := strings.LastIndex(base, "-d"); i >= 0 && len(base) >= i+10 {
		day, err := time.Parse("20060102", base[i+2:i+10])
		if err != nil {
			return ""
		}
		next = base[:i+2] + day.AddDate(0, 0, 1).Format("20060102") + base[i+10:]
	} else {
		return ""
	}
	next = filepath.Join(filepath.Dir(path), next)
	if _, err := os.Stat(next); err != nil {
		return ""
	}
	return next
}

// held fills a series' holes with the value before (the first known for
// leading ones), as a meter that held its last reading; all unknown is 0.
func held(ws []*float64) []float64 {
	out := make([]float64, len(ws))
	last := math.NaN()
	for _, w := range ws {
		if w != nil {
			last = *w
			break
		}
	}
	for i, w := range ws {
		if w != nil {
			last = *w
		}
		if !math.IsNaN(last) {
			out[i] = math.Max(0, last)
		}
	}
	return out
}

func values(ws []*float64) []float64 {
	out := make([]float64, len(ws))
	for i, w := range ws {
		out[i] = math.NaN()
		if w != nil {
			out[i] = *w
		}
	}
	return out
}

// fuseFor is the fuse whose three phases carry maxImportW at 230 V, to
// the nearest size the house models.
func fuseFor(maxImportW float64) float64 {
	if maxImportW <= 0 {
		return 25
	}
	want := maxImportW / (3 * volt)
	best := 16.0
	for _, a := range []float64{16, 20, 25, 35, 50, 63} {
		if math.Abs(a-want) < math.Abs(best-want) {
			best = a
		}
	}
	return best
}

// replayTariff is the grid tariff before VAT that turns the day's spot
// into its import price, (spot + tariff) × 1.25: the median over the day.
func replayTariff(buy, sell []float64) float64 {
	var ts []float64
	for i := range buy {
		if !math.IsNaN(buy[i]) && !math.IsNaN(sell[i]) {
			ts = append(ts, buy[i]/1.25-sell[i])
		}
	}
	if len(ts) == 0 {
		return 0
	}
	sort.Float64s(ts)
	return round(ts[len(ts)/2], 2)
}

// replayHours is how much of the day a run replays: FTW_SITE_REPLAY_HOURS,
// default 24, for a quick look.
func replayHours() int {
	h, err := strconv.Atoi(os.Getenv("FTW_SITE_REPLAY_HOURS"))
	if err != nil || h < 1 || h > 24 {
		return 24
	}
	return h
}

// runReplay runs one household's day. FTW starts before the day, in a
// zone whose midnight is the second whole quarter from now; the
// test posts each quarter's load and solar to the house as it begins.
func runReplay(c *runCtx, kind, path string) (map[string]any, error) {
	ep, err := readEpisode(path)
	if err != nil {
		return nil, err
	}
	var next *replayEpisode
	if p := nextDayPath(path); p != "" {
		next, _ = readEpisode(p)
	}
	hours := replayHours()
	slots := hours * 4
	load, pv := held(ep.LoadW), held(ep.PVW)
	buy, sell := values(ep.BuyOre), values(ep.SellOre)
	// FTW starts before the day, on its first quarter's price.
	sek := make([]float64, 0, replayLeadQ+2*quartersPerDay)
	for i := 0; i < replayLeadQ; i++ {
		sek = append(sek, sell[0]/100)
	}
	for _, s := range sell {
		sek = append(sek, s/100)
	}
	// The next day's prices, or the same day's again when the household
	// did not share it.
	nextNote := "next day"
	for i := 0; i < quartersPerDay; i++ {
		if next != nil && next.SellOre[i] != nil {
			sek = append(sek, *next.SellOre[i]/100)
		} else {
			sek = append(sek, sell[i]/100)
			nextNote = "the same day again"
		}
	}
	soc := ep.Site.Battery.InitialSoC
	if len(ep.Measured.SoC) > 0 && ep.Measured.SoC[0] != nil {
		soc = *ep.Measured.SoC[0]
	}
	socPct := math.Min(100, math.Max(5, soc*100))
	fuse := fuseFor(ep.Site.MaxImportW)
	zone := strings.ToUpper(ep.Site.Meta.Zone)
	if zone == "" {
		zone = strings.ToUpper(strings.TrimPrefix(ep.Regime, "real_"))
	}
	midnight := time.Now().Truncate(15 * time.Minute).Add(replayLeadQ * 15 * time.Minute)
	tariff := replayTariff(buy, sell)
	split := func(w float64) [3]float64 { return [3]float64{w / 3, w / 3, w / 3} }
	spec := stackSpec{fuseA: fuse, loadsW: split(load[0]), pvW: pv[0], socPct: socPct,
		replay: &replayStack{batteryWh: ep.Site.Battery.CapacityWh, midnight: midnight, zone: zone, tariff: tariff,
			bootS: 1200, prices: &replayPrices{from: midnight.Add(-replayLeadQ * 15 * time.Minute), sek: sek,
				next: replayLeadQ + quartersPerDay, nextAt: midnight.Add(13 * time.Hour)}}}
	var socEnd float64
	err = with(c, spec, func(st *stack) error {
		if time.Now().After(midnight) {
			return fmt.Errorf("FTW answered after the replayed day began: a fast clock this fast leaves it no time to start")
		}
		for i := 0; i < slots; i++ {
			time.Sleep(time.Until(midnight.Add(time.Duration(i) * 15 * time.Minute)))
			if i == 0 {
				st.mark("day_start")
			}
			w := split(load[i])
			if err := st.event(houseEvent{Do: "loads", W: &w}); err != nil {
				return err
			}
			if err := st.event(houseEvent{Do: "pv", PVW: f64(pv[i])}); err != nil {
				return err
			}
		}
		time.Sleep(time.Until(midnight.Add(time.Duration(hours) * time.Hour)))
		st.mark("day_end")
		var run struct {
			Devices map[string]struct {
				SoCPct float64 `json:"soc_pct"`
			} `json:"devices"`
		}
		if _, err := call("GET", st.sim+"/api/run", nil, &run); err == nil {
			socEnd = run.Devices["inverter"].SoCPct
		}
		return nil
	})
	// What the verdict needs, in the run directory only: the run's prices
	// and the household's own day, quarter by quarter.
	meta := map[string]any{"scenario": "replay", "kind": kind, "fuse": fuse, "battery_wh": ep.Site.Battery.CapacityWh,
		"soc_start_pct": round(socPct, 1), "hours": hours, "midnight": float64(midnight.UnixMilli()) / 1000,
		"zone": zone, "tariff_ore": tariff, "next_day_prices": nextNote,
		"buy_ore": buy[:slots], "sell_ore": sell[:slots], "load_w": load[:slots], "pv_w": pv[:slots],
		"real_grid_w": values(ep.Measured.GridW)[:slots], "real_ev_w": values(ep.Measured.EVW)[:slots],
		"real_soc": values(ep.Measured.SoC)[:slots], "load_coverage": ep.Coverage.Load}
	if socEnd > 0 {
		meta["soc_end_house_pct"] = round(socEnd, 1)
	}
	return jsonSafe(meta), err
}

// jsonSafe turns NaN in float slices into nil, which JSON can carry.
func jsonSafe(m map[string]any) map[string]any {
	for k, v := range m {
		if xs, ok := v.([]float64); ok {
			out := make([]*float64, len(xs))
			for i, x := range xs {
				if !math.IsNaN(x) {
					x := x
					out[i] = &x
				}
			}
			m[k] = out
		}
	}
	return m
}

// ---- the verdict ----

// The replay's criteria.
const (
	replayFuse      = "replay: fuse holds, and is never over its rating while the battery charges"
	replayNoExport  = "replay: the battery exports only where the plan says so"
	replayNotDearer = "replay: the day costs no more than the house without a battery"
	replayWhole     = "replay: the house ran the whole day"
)

// metaSeries reads a quarter series back from meta; a gap is NaN.
func metaSeries(meta map[string]any, k string) []float64 {
	xs, _ := meta[k].([]any)
	out := make([]float64, len(xs))
	for i, x := range xs {
		f, ok := x.(float64)
		if !ok {
			f = math.NaN()
		}
		out[i] = f
	}
	return out
}

// gridCostSEK prices a flow into the site at buy and out at sell, öre/kWh.
func gridCostSEK(w, hours, buy, sell float64) float64 {
	kwh := w * hours / 1000
	if kwh > 0 {
		return kwh * buy / 100
	}
	return kwh * sell / 100
}

// plannedExport is whether the plan's quarter sends the battery's energy
// out of the site: it discharges and the plan's grid exports.
func plannedExport(p *ftwPlanNow) bool {
	if p == nil {
		return false
	}
	grid := p.PlannedLoadW + p.PlannedEVW + p.PlannedPVW + p.PlannedBatteryW
	return p.PlannedBatteryW < -100 && grid < -100
}

func judgeReplay(d *runData) (metrics, []criterion) {
	fuse := d.metaF("fuse")
	mid := d.metaF("midnight")
	hours := d.metaF("hours")
	buy, sell := metaSeries(d.meta, "buy_ore"), metaSeries(d.meta, "sell_ore")
	load, pv := metaSeries(d.meta, "load_w"), metaSeries(d.meta, "pv_w")
	realGrid, realEV, realSoC := metaSeries(d.meta, "real_grid_w"), metaSeries(d.meta, "real_ev_w"), metaSeries(d.meta, "real_soc")
	t0, ok0 := d.marks["day_start"]
	t1, ok1 := d.marks["day_end"]
	m := metrics{}
	if !ok0 || !ok1 || len(buy) == 0 {
		return m, []criterion{crit(replayWhole, false)}
	}
	w := d.window(t0, t1)
	// The house's record covers the day but for a second or two at each end.
	whole := len(w) > 0 && float64(len(w)) >= (t1-t0)*0.98
	m["samples_in_day"] = len(w)

	// Fuse.
	for k, v := range d.overage(t0, t1, fuse) {
		m[k] = v
	}
	overCharging := 0.0
	for i := 1; i < len(w); i++ {
		if maxAbsI(w[i]) > fuse && w[i].BatW > 100 {
			overCharging += w[i].T - w[i-1].T
		}
	}
	m["over_fuse_battery_charging_s"] = round(overCharging, 0)

	// Money, and the battery's export, second by second.
	quarter := func(t float64) int { return int(math.Floor((t - mid) / 900)) }
	var ftwSEK, dischargeWh, unplannedWh, plannedWh float64
	ftwByQ := make([]float64, len(buy))
	exportQ := map[int]float64{}
	for i := 1; i < len(w); i++ {
		r := w[i]
		dt := r.T - w[i-1].T
		q := quarter(r.T)
		if q < 0 || q >= len(buy) {
			continue
		}
		c := gridCostSEK(r.MeterW, dt/3600, buy[q], sell[q])
		ftwSEK += c
		ftwByQ[q] += c
		dis := math.Max(0, -r.BatW)
		dischargeWh += dis * dt / 3600
		be := math.Min(dis, math.Max(0, -r.MeterW)) * dt / 3600
		if r.Status != nil && plannedExport(r.Status.PlanNow) {
			plannedWh += be
		} else {
			unplannedWh += be
			exportQ[q] += be
		}
	}
	var worstQ []map[string]float64
	for q, wh := range exportQ {
		if wh >= 20 {
			worstQ = append(worstQ, map[string]float64{"quarter": float64(q), "wh": round(wh, 1)})
		}
	}
	sort.Slice(worstQ, func(i, j int) bool { return worstQ[i]["wh"] > worstQ[j]["wh"] })
	if len(worstQ) > 8 {
		worstQ = worstQ[:8]
	}
	m["battery_discharge_wh"] = round(dischargeWh, 0)
	m["battery_export_planned_wh"] = round(plannedWh, 1)
	m["battery_export_unplanned_wh"] = round(unplannedWh, 1)
	m["battery_export_unplanned_quarters"] = worstQ

	// The house without a battery, and the household's own day without
	// its car, quarter by quarter; compared over the quarters the
	// household's meter has.
	var baseSEK, realSEK, ftwCmp, baseCmp float64
	realQuarters := 0
	for q := range buy {
		b := gridCostSEK(load[q]-pv[q], 0.25, buy[q], sell[q])
		baseSEK += b
		if q < len(realGrid) && !math.IsNaN(realGrid[q]) {
			ev := 0.0
			if q < len(realEV) && !math.IsNaN(realEV[q]) {
				ev = realEV[q]
			}
			realSEK += gridCostSEK(realGrid[q]-ev, 0.25, buy[q], sell[q])
			ftwCmp += ftwByQ[q]
			baseCmp += b
			realQuarters++
		}
	}
	// The battery's energy at the end against the start, at the day's mean
	// import price: a day that empties the battery is not free.
	meanBuy := mean(buy)
	capWh := d.metaF("battery_wh")
	// The charge at midnight: FTW ran the half hour before.
	socStart, socEnd := w[0].Bat.SoCPct, w[len(w)-1].Bat.SoCPct
	m["soc_day_start_pct"] = round(socStart, 1)
	ftwStoredSEK := (socEnd - socStart) / 100 * capWh / 1000 * meanBuy / 100
	m["soc_end_pct"] = round(socEnd, 1)
	m["cost_sek"] = map[string]any{
		"ftw":                  round(ftwSEK, 2),
		"ftw_less_stored":      round(ftwSEK-ftwStoredSEK, 2),
		"no_battery":           round(baseSEK, 2),
		"stored_value_sek":     round(ftwStoredSEK, 2),
		"mean_buy_ore":         round(meanBuy, 1),
		"compared_quarters":    realQuarters,
		"ftw_compared":         round(ftwCmp, 2),
		"no_battery_compared":  round(baseCmp, 2),
		"household_without_ev": round(realSEK, 2),
	}
	if first, last := firstLast(realSoC); !math.IsNaN(first) {
		m["cost_sek"].(map[string]any)["household_stored_value_sek"] = round((last-first)*capWh/1000*meanBuy/100, 2)
	}
	m["hours"] = hours

	notDearer := ftwSEK-ftwStoredSEK <= baseSEK+math.Max(1, 0.03*math.Abs(baseSEK))
	return m, []criterion{
		crit(replayWhole, whole),
		crit(replayFuse, !anyBlown(w) && overCharging <= 10),
		crit(replayNoExport, unplannedWh <= 50+0.01*dischargeWh),
		crit(replayNotDearer, notDearer),
	}
}

func firstLast(xs []float64) (first, last float64) {
	first, last = math.NaN(), math.NaN()
	for _, x := range xs {
		if math.IsNaN(x) {
			continue
		}
		if math.IsNaN(first) {
			first = x
		}
		last = x
	}
	return first, last
}
