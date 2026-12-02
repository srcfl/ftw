// Command heat-replay replays exported 30-minute zone windows and 15-minute
// electricity prices through FTW's actual thermaltwin and heatplan packages.
// It prints:
//  1. Live-equivalent twin vs. v2 typed-candidate accuracy & trust standing
//  2. Closed-loop multi-day heatplan shadow simulation vs. baseline vs. actual
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"github.com/srcfl/ftw/go/internal/heatplan"
	"github.com/srcfl/ftw/go/internal/thermal"
	"github.com/srcfl/ftw/go/internal/thermaltwin"
)

type dataset struct {
	Zones     []zoneData   `json:"zones"`
	Prices15m [][2]float64 `json:"prices_15m"`
}

type zoneData struct {
	Name     string      `json:"name"`
	Boundary string      `json:"boundary"`
	Emitter  string      `json:"emitter"`
	HeatKW   float64     `json:"heat_kw"`
	Windows  []winRecord `json:"windows"`
}

type winRecord struct {
	WMs        int64   `json:"w_ms"`
	StartC     float64 `json:"start_c"`
	EndC       float64 `json:"end_c"`
	TOut       float64 `json:"t_out"`
	PowerKW    float64 `json:"power_kw"`
	DurH       float64 `json:"dur_h"`
	Contiguous bool    `json:"contiguous"`
	Suspect    bool    `json:"suspect"`
	Clean      bool    `json:"clean"`
}

func main() {
	inPath := flag.String("in", "", "path to go_replay_dataset.json")
	flag.Parse()
	if *inPath == "" {
		fmt.Fprintln(os.Stderr, "usage: heat-replay -in <dataset.json>")
		os.Exit(2)
	}
	raw, err := os.ReadFile(*inPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var ds dataset
	if err := json.Unmarshal(raw, &ds); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	priceMap := map[int64]float64{}
	for _, kv := range ds.Prices15m {
		priceMap[int64(kv[0])] = kv[1]
	}

	fmt.Println("=== 1. EXACT GO THERMALTWIN REPLAY (v2 Typed Bounded Info-Form + Huber + Sensor Guard) ===")
	for _, z := range ds.Zones {
		twin := thermaltwin.NewFor(z.Boundary)
		lag := thermaltwin.NewLaggedFor(z.Boundary, thermaltwin.Emitter(z.Emitter))
		twin.PowerSource = z.Name
		lag.PowerSource = z.Name

		var lastEnd time.Time
		for _, w := range z.Windows {
			s := thermaltwin.Sample{
				TInStartC:  w.StartC,
				TInEndC:    w.EndC,
				TOutC:      w.TOut,
				PowerKW:    w.PowerKW,
				DurationH:  w.DurH,
				Contiguous: w.Contiguous,
				Suspect:    w.Suspect,
			}
			before := twin.Theta
			if s.Suspect {
				lag.Observe(s, before, 0, false)
				lastEnd = time.UnixMilli(w.WMs).Add(thermaltwin.Window)
				continue
			}
			if twin.Observe(s) {
				lag.Observe(s, before, 0, true)
				lastEnd = time.UnixMilli(w.WMs).Add(thermaltwin.Window)
			} else {
				lag.Break()
			}
		}

		// Re-run cleanly passing twin's actual 3h error via a fresh pass?
		// Note: twin.lastErrK is unexported, so use Service-style score comparison from lag.All / lag.Long directly.
		p := lag.Params()
		tauStr, cStr := "-", "-"
		if p.TauH != nil {
			tauStr = fmt.Sprintf("%.1fh", *p.TauH)
		}
		if p.CapacityKWhPerK != nil {
			cStr = fmt.Sprintf("%.2f kWh/K", *p.CapacityKWhPerK)
		}
		fcOK := lag.Forecast(lastEnd) != nil
		fmt.Printf("\nZone: %-26s | emitter=%-14s | n=%3d skip=%2d | status=%-8s | forecast=%v\n",
			z.Name, lag.Emitter, lag.Samples, lag.Skipped, lag.Status(), fcOK)
		fmt.Printf("  Twin(1n)   : status=%-8s | 3h_skill=%.3f (pers=%.3f)\n",
			twin.Status(), twin.SkillMAE3hK, twin.PersistenceMAE3hK)
		fmt.Printf("  Cand(v2) 3h: MAE=%.3fK (bias %+.3fK, warmMiss=%.0f%%) | pers=%.3fK | AO(n=%d): MAE=%.3fK (bias %+.2fK)\n",
			lag.All.MAEK, lag.All.BiasK, 100*lag.All.WarmMissShare, lag.All.PersistenceMAEK,
			lag.AfterOff.Evaluations, lag.AfterOff.MAEK, lag.AfterOff.BiasK)
		if z.Boundary == "" {
			fmt.Printf("  Cand(v2)12h: MAE=%.3fK (bias %+.3fK, warmMiss=%.0f%%) | twin=%.3fK | pers=%.3fK | skill=%.2f\n",
				lag.Long.MAEK, lag.Long.BiasK, 100*lag.Long.WarmMissShare,
				lag.Long.TwinMAEK, lag.Long.PersistenceMAEK, lag.Long.MAEK/math.Max(1e-9, lag.Long.PersistenceMAEK))
		}
		fmt.Printf("  Cand Params: tau=%s, C=%s, c=%+.3f K/h (corr=%+.3f)\n", tauStr, cStr, p.OtherGainKPerH, lag.CorrKPerH)

		// 2. Closed-loop shadow simulation over last 5 days of prices for zones with physical params!
		tp := twin.Params()
		useP := tp
		if p.TauH != nil && p.CapacityKWhPerK != nil && (lag.Emitter == thermaltwin.EmitterHydronic || tp.TauH == nil || tp.CapacityKWhPerK == nil) {
			useP = p
		}
		if useP.TauH == nil || useP.CapacityKWhPerK == nil || strings.Contains(z.Name, "flow") {
			continue
		}
		runClosedLoopSim(z, useP, priceMap)
	}
}

func runClosedLoopSim(z zoneData, p thermaltwin.Params, priceMap map[int64]float64) {
	// Build 15-min timeline over windows that have SE3 prices
	const slotMs = 15 * 60 * 1000
	const slotH = 0.25
	const horizonSlots = 48 // 12h rolling horizon

	type step struct {
		tsMs   int64
		price  float64
		boundC float64
		realC  float64
		realKW float64
	}
	var steps []step
	for _, w := range z.Windows {
		for sub := 0; sub < 2; sub++ {
			t := w.WMs + int64(sub)*slotMs
			pr, ok := priceMap[t]
			if !ok {
				continue
			}
			rc := w.StartC
			if sub == 1 {
				rc = 0.5 * (w.StartC + w.EndC)
			}
			steps = append(steps, step{tsMs: t, price: pr, boundC: w.TOut, realC: rc, realKW: w.PowerKW})
		}
	}
	if len(steps) < horizonSlots+48 {
		return
	}

	targetC, minC, maxC := 24.5, 20.0, 26.0
	act := heatplan.Actuator{
		Strategy:    thermal.InfluenceOnOff,
		MaxHeatKW:   z.HeatKW,
		Source:      heatplan.Source{Kind: heatplan.SourceDirectElectric},
		MinOnSlots:  1,
		MinOffSlots: 1,
	}
	if z.Name == "wiser_8/floor" || z.Name == "floor_3" {
		targetC = 23.0
	}
	if z.Boundary == "" {
		targetC, minC, maxC = 21.0, 19.5, 23.0
		act = heatplan.Actuator{
			Strategy:  thermal.InfluenceCurveOffset,
			MaxHeatKW: z.HeatKW,
			Source: heatplan.Source{
				Kind:           heatplan.SourceHeatPump,
				CarnotFraction: 0.45,
				Supply:         &heatplan.SupplyCurve{ColdOutdoorC: -15, ColdSupplyC: 38, MildOutdoorC: 2, MildSupplyC: 33},
			},
			Values:         []float64{-3, -2, -1, 0, 1, 2},
			ZoneKPerUnit:   0.5,
			SupplyKPerUnit: 1.5,
		}
	}

	rule3h := heatplan.PeakRelief{MinPrice: 200, Factor: 3, WindowH: 12, MaxHours: 3}
	ruleNoCap := heatplan.PeakRelief{MinPrice: 200, Factor: 3, WindowH: 12, NoTimeCap: true}

	simRun := func(label string, rule heatplan.PeakRelief, closedLoop bool) (costKr, baseKr, realKr, minT, meanT float64, n int) {
		simT := steps[0].realC
		baseT := steps[0].realC
		minT = 99
		for i := 0; i+horizonSlots < len(steps); i++ {
			pr := make([]float64, horizonSlots)
			bo := make([]float64, horizonSlots)
			tg := make([]float64, horizonSlots)
			lo := make([]float64, horizonSlots)
			hi := make([]float64, horizonSlots)
			for k := 0; k < horizonSlots; k++ {
				pr[k] = steps[i+k].price
				bo[k] = steps[i+k].boundC
				if z.Boundary != "" {
					bo[k] = steps[i].boundC
				}
				tg[k], lo[k], hi[k] = targetC, minC, maxC
			}
			startC := steps[i].realC
			if closedLoop {
				startC = simT
			}
			zone := heatplan.Zone{
				TauH:            *p.TauH,
				CapacityKWhPerK: *p.CapacityKWhPerK,
				OtherGainKPerH:  p.OtherGainKPerH,
				StartC:          startC,
				BoundaryC:       bo,
				TargetC:         tg,
				MinC:            lo,
				MaxC:            hi,
				ComfortWeight:   1.0,
			}
			zone = rule.Apply(zone, pr, slotH)
			req := heatplan.Request{
				SlotH:    slotH,
				Price:    pr,
				OutdoorC: bo,
				Zone:     zone,
				Actuator: act,
			}
			pl, err := heatplan.Propose(req)
			if err != nil || len(pl.Slots) == 0 {
				continue
			}
			sl := pl.Slots[0]
			costKr += sl.Cost / 100.0
			if closedLoop {
				// Independent closed-loop baseline starting from its own baseT (without PeakRelief)
				bZone := zone
				bZone.StartC = baseT
				bZone.TargetC = tg
				bReq := req
				bReq.Zone = bZone
				if bp, err := heatplan.Propose(bReq); err == nil && len(bp.Baseline) > 0 {
					baseKr += bp.Baseline[0].Cost / 100.0
					baseT = bp.Baseline[0].TempC
				}
			} else if len(pl.Baseline) > 0 {
				baseKr += pl.Baseline[0].Cost / 100.0
			}
			// Actual electricity cost for direct electric (for HP divide by ~3.0 approx)
			div := 1.0
			if z.Boundary == "" {
				div = 3.0
			}
			realKr += (steps[i].realKW * slotH / div) * steps[i].price / 100.0
			simT = sl.TempC
			if simT < minT {
				minT = simT
			}
			meanT += simT
			n++
		}
		if n > 0 {
			meanT /= float64(n)
		}
		fmt.Printf("  Sim %-18s (%3d slots / %.1fd): plan=%6.2fkr | base=%6.2fkr | real≈%6.2fkr | T: min=%.1f°C mean=%.1f°C\n",
			label, n, float64(n)/96.0, costKr, baseKr, realKr, minT, meanT)
		return
	}

	simRun("OpenLoop (mirage)", rule3h, false)
	simRun("ClosedLoop 3h-cap", rule3h, true)
	simRun("ClosedLoop NoCap", ruleNoCap, true)
}
