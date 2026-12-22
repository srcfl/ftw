package control

import (
	"fmt"
	"math"
	"math/rand"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// loopSite is one battery and a house, one second at a time. The meter and
// the battery each show the site as it was some seconds ago, as two drivers
// that poll on their own do, and an order takes a while to land.
type loopSite struct {
	st                         *State
	houseW                     func(second int) float64
	gives                      func(orderW float64) float64 // the battery's answer to an order
	landS, meterLateS, batLate int
	phase                      int // the second of each pair Core ticks on

	gridW, batteryW, orderW []float64
}

func newLoopSite(mode Mode, slewW float64, houseW func(int) float64) *loopSite {
	st := NewState(0, 42, "meter")
	st.Mode, st.PeakLimitW = mode, 4000
	st.SlewRateW, st.MinDispatchIntervalS, st.ControlIntervalS = slewW, 0, 2
	st.DriverLimits = map[string]PowerLimits{"bat": {MaxChargeW: 5000, MaxDischargeW: 5000}}
	return &loopSite{st: st, houseW: houseW, gives: func(w float64) float64 { return w }, landS: 1}
}

func (s *loopSite) run(seconds int) {
	store, start, soc := telemetry.NewStore(), time.Now(), 0.6
	past := func(a []float64, i int) float64 { return a[max(0, min(i, len(a)-1))] }
	orderW := 0.0
	for t := range seconds {
		now := start.Add(time.Duration(t) * time.Second)
		s.st.clock = func() time.Time { return now }
		told := 0.0
		if t >= s.landS {
			told = s.orderW[t-s.landS]
		}
		s.batteryW = append(s.batteryW, s.gives(told))
		s.gridW = append(s.gridW, s.houseW(t)+s.batteryW[t])
		store.Update("bat", telemetry.DerBattery, past(s.batteryW, t-s.batLate), &soc, nil)
		store.Update("meter", telemetry.DerMeter, past(s.gridW, t-s.meterLateS), nil, nil)
		store.Get("bat", telemetry.DerBattery).UpdatedAt = now
		store.Get("meter", telemetry.DerMeter).UpdatedAt = now
		store.DriverHealthMut("bat").RecordSuccess()
		store.DriverHealthMut("meter").RecordSuccess()
		if t%2 == s.phase {
			for _, tg := range ComputeDispatch(store, s.st, map[string]float64{"bat": 10000}, 3*25*230) {
				orderW = tg.TargetW
			}
		}
		s.orderW = append(s.orderW, orderW)
	}
}

func step(at int, before, after float64) func(int) float64 {
	return func(t int) float64 {
		if t < at {
			return before
		}
		return after
	}
}

// After one step in the house the battery goes to its new power and stays,
// whichever of the meter and the battery shows the move first. The loop used
// to add its correction to the battery's measured power: read a second apart
// from the meter, the house seemed to move with the battery, and the two
// swung by 2 kW for as long as the test ran.
func TestBatterySettlesHoweverLateItsReadingsAre(t *testing.T) {
	const stepAt = 100
	for _, c := range []struct {
		mode                 Mode
		before, after, wantW float64
	}{
		{ModePeakShaving, 2070, 6900, 4000},
		{ModeSelfConsumption, 300, 3200, 0},
	} {
		for _, slewW := range []float64{500, 10000} {
			t.Run(fmt.Sprintf("%s, slew %.0f W", c.mode, slewW), func(t *testing.T) {
				for land := 1; land <= 3; land++ {
					for meterLate := 0; meterLate <= 3; meterLate++ {
						for batLate := 0; batLate <= 3; batLate++ {
							for phase := range 2 {
								s := newLoopSite(c.mode, slewW, step(stepAt, c.before, c.after))
								s.landS, s.meterLateS, s.batLate, s.phase = land, meterLate, batLate, phase
								s.run(stepAt + 120)
								settled, past := 0, 0.0
								for i, w := range s.gridW[stepAt:] {
									if math.Abs(w-c.wantW) > 150 {
										settled = i + 1
									}
									past = math.Max(past, c.wantW-w)
								}
								if settled > 45 || past > 60 {
									t.Errorf("order lands in %d s, meter %d s late, battery %d s late, phase %d: settled after %d s, %.0f W past the target",
										land, meterLate, batLate, phase, settled, past)
								}
							}
						}
					}
				}
			})
		}
	}
}

// A battery held back by its inverter keeps getting orders it can meet: when
// the house falls under what it gives, it follows.
func TestBatteryThatGivesLessThanToldFollowsTheHouseDown(t *testing.T) {
	const stepAt = 600
	for _, givesW := range []float64{1000, 2000, 3600} {
		noise := rand.New(rand.NewSource(1))
		house := step(stepAt, 4000, givesW-200)
		s := newLoopSite(ModeSelfConsumption, 500, func(t int) float64 { return house(t) + 60*noise.NormFloat64() })
		s.gives = func(w float64) float64 { return math.Max(w, -givesW) }
		s.run(stepAt + 600)
		var soldWh float64
		for i, w := range s.batteryW[stepAt:] {
			soldWh += math.Max(0, -w-house(stepAt+i)) / 3600
		}
		// The noise itself moves the battery about 30 W.
		if soldWh > 10 {
			t.Errorf("a battery that gives %.0f W sold %.1f Wh in ten minutes after the house fell under it", givesW, soldWh)
		}
	}
}

// Regression for #816. A battery that charges on whatever it is told still
// gets the order that would balance the site, not one slew step from what it
// measures, tick after tick.
func TestBatteryThatIgnoresItsOrdersGetsTheRightOne(t *testing.T) {
	for _, sign := range []float64{1, -1} {
		s := newLoopSite(ModeSelfConsumption, 500, func(int) float64 { return -sign * 935 })
		s.gives = func(float64) float64 { return sign * 6551 }
		s.run(120)
		if got := s.orderW[len(s.orderW)-1]; math.Abs(got-sign*935) > 60 {
			t.Errorf("order after two minutes = %.0f W, want %.0f", got, sign*935)
		}
	}
}

// Hours of import a full-power battery cannot cover leave nothing behind.
// The loop once carried them into the next morning and discharged into the
// export for three minutes.
func TestLongImportLeavesNothingBehind(t *testing.T) {
	const sunAt = 1800
	s := newLoopSite(ModeSelfConsumption, 100_000, step(sunAt, 9000, -2000))
	s.run(sunAt + 60)
	for i, w := range s.orderW[sunAt+15:] {
		if w < 1900 {
			t.Fatalf("order %.0f W %d s into a 2 kW surplus, want it charging", w, 15+i)
		}
	}
}

// The house changes twice, 8 s apart. Once the meter has shown the battery's
// first move, the second change is the house and gets its answer; the loop
// went on taking it for its own move for 20 s.
func TestBatteryAnswersASecondChangeSoonAfterTheFirst(t *testing.T) {
	const stepAt = 100
	for _, houseW := range [][3]float64{{4000, 2000, 1000}, {500, 2500, 3500}, {500, 3500, 500}} {
		for _, slewW := range []float64{500, 10000} {
			t.Run(fmt.Sprintf("%.0f W, slew %.0f W", houseW, slewW), func(t *testing.T) {
				worst := 0
				for land := 1; land <= 3; land++ {
					for late := 0; late <= 3; late++ {
						for phase := range 2 {
							s := newLoopSite(ModeSelfConsumption, slewW, func(t int) float64 {
								switch {
								case t < stepAt:
									return houseW[0]
								case t < stepAt+8:
									return houseW[1]
								}
								return houseW[2]
							})
							s.landS, s.meterLateS, s.batLate, s.phase = land, late, late, phase
							s.run(stepAt + 100)
							for i, w := range s.gridW[stepAt:] {
								if math.Abs(w) > 200 {
									worst = max(worst, i+1)
								}
							}
						}
					}
				}
				if worst > 45 {
					t.Errorf("settled after %d s", worst)
				}
			})
		}
	}
}
