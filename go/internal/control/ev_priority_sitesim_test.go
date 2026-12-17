package control

import (
	"fmt"
	"math/rand"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/sitesim"
)

// Exercise the whole loop, including delayed physical responses and fuse
// heating. A small house step must take battery charge first; a house
// that cannot fit the car must stop it, then let it restart without input.
func TestIssue1868ClosedLoopPriorityAndRecovery(t *testing.T) {
	for _, planned := range []bool{false, true} {
		for _, phases := range []int{1, 3} {
			for _, delay := range []time.Duration{5 * time.Second, 40 * time.Second, 120 * time.Second} {
				t.Run(fmt.Sprintf("plan=%v/phases=%d/charger=%s", planned, phases, delay), func(t *testing.T) {
					minimum := 6 * 230 * float64(phases)
					sc := simScenario{name: "issue1868", run: 20 * time.Minute,
						plant: func(p *sitesim.Plant) {
							p.Fuse.RatingA, p.HouseW = 16, houseA(3, 2, 2)
							p.EVSE.Phases, p.EVSE.Delay = phases, delay
							p.Car.Phases, p.Car.MaxW = phases, minimum
							p.Battery = &sitesim.Battery{Phases: 3, MaxChargeW: 6000, MaxDischargeW: 6000, CapacityWh: 12200, SoC: .3, Latency: 2 * time.Second}
							p.Events = []sitesim.Event{
								{At: 5 * time.Minute, Kind: sitesim.Change, Do: func(p *sitesim.Plant) { p.HouseW = houseA(3.1, 2, 2) }},
								{At: 10 * time.Minute, Kind: sitesim.Change, Do: func(p *sitesim.Plant) { p.HouseW = houseA(16, 16, 16) }},
								{At: 14 * time.Minute, Kind: sitesim.Change, Do: func(p *sitesim.Plant) { p.HouseW = houseA(3, 2, 2) }},
							}
						},
						lp: func(c *loadpoint.Config) {
							c.MinChargeW, c.MaxChargeW = minimum, minimum
							c.PhaseMode = fmt.Sprintf("%dp", phases)
							c.AllowedStepsW = []float64{0, minimum}
						},
						setup: planBatteryCharge(6000),
					}
					if planned {
						sc.plan = planEV(minimum)
					}
					sc.expect = []simExpect{

						{9 * time.Minute, func(s *simSite) error {
							if s.p.EVSE.DrawW < minimum-.1 {
								return fmt.Errorf("car yielded to battery: car %.0f, battery %.0f W", s.p.EVSE.DrawW, s.batteryW())
							}
							for _, cmd := range s.commands {
								if cmd.device == "evse" && cmd.at.After(simStart.Add(5*time.Minute)) && cmd.w < minimum-.1 {
									return fmt.Errorf("small step cut the car: %v", cmd)
								}
							}
							return nil
						}},
						{14*time.Minute - time.Second, func(s *simSite) error {
							if s.p.EVSE.DrawW > 0 {
								return fmt.Errorf("car did not stop when house used the fuse: %.0f W", s.p.EVSE.DrawW)
							}
							return nil
						}},
						{20*time.Minute - time.Second, func(s *simSite) error {
							if s.p.EVSE.DrawW < minimum-.1 {
								return fmt.Errorf("car failed to restart: %.0f W; battery %.0f W", s.p.EVSE.DrawW, s.batteryW())
							}
							return nil
						}},
					}
					s := runSimScenario(sc, simStart)

					if s.p.Fuse.Blown != [3]bool{} {
						t.Fatalf("fuse opened: %+v", s.p.Fuse)
					}
					// Outside house steps may exceed the working limit during device
					// response. The fixture checks unsafe raises and sustained overages.
					if s.failure != "" {
						t.Fatal(s.failure)
					}
					t.Logf("car %.0f W, residual battery %.0f W, peak phase %.2f A", s.p.EVSE.DrawW, s.batteryW(), s.peakA)
				})
			}
		}
	}
}

// Site rig s18-16: a battery held on 6 kW charge beside a car that takes
// 0 or 4140 W on a 16 A fuse. The battery used to fill the room as it came
// back, in steps that each started the car's 35 s wait over, down to exactly
// the car's minimum. The car then started after 77 s on a perfect meter, and
// not within 16 minutes on one with 10 mA of noise. The car starts first; the
// battery takes what is left.
func TestIssue1868IdleCarStartsBeforeTheBatteryFills(t *testing.T) {
	const back = 3*time.Minute + 30*time.Second
	for _, tc := range []struct {
		name  string
		plant func(*sitesim.Plant)
	}{
		{"house leaves room again", func(p *sitesim.Plant) {
			p.Events = []sitesim.Event{
				{At: 2 * time.Minute, Kind: sitesim.Change, Do: func(p *sitesim.Plant) { p.HouseW = houseA(16, 16, 16) }},
				{At: back, Kind: sitesim.Change, Do: func(p *sitesim.Plant) { p.HouseW = houseA(3, 3, 3) }},
			}
		}},
		{"car arrives beside a charging battery", func(p *sitesim.Plant) {
			p.Car.Plugged = false
			p.Events = []sitesim.Event{{At: back, Kind: sitesim.Change, Do: func(p *sitesim.Plant) { p.Car.Plugged = true }}}
		}},
	} {
		for _, noiseA := range []float64{0, .01} {
			t.Run(fmt.Sprintf("%s/meter noise %.2f A", tc.name, noiseA), func(t *testing.T) {
				rng := rand.New(rand.NewSource(1868))
				s := runSimScenario(simScenario{run: 10 * time.Minute,
					plant: func(p *sitesim.Plant) {
						p.Fuse.RatingA, p.HouseW = 16, houseA(3, 3, 3)
						p.EVSE.Delay, p.EVSE.ReadbackLag, p.Car.MaxW = time.Second, 0, 4140
						p.Battery = &sitesim.Battery{Phases: 3, MaxChargeW: 6000, MaxDischargeW: 6000, CapacityWh: 10000, SoC: .4, Latency: 2 * time.Second}
						tc.plant(p)
					},
					lp: func(c *loadpoint.Config) {
						c.MinChargeW, c.MaxChargeW, c.AllowedStepsW = 4140, 4140, []float64{0, 4140}
					},
					setup: func(s *simSite) {
						s.state.SetBatteryManualHold(BatteryManualHold{PowerW: 6000, ExpiresAt: s.p.Now.Add(time.Hour)})
						s.meterNoise = func() float64 { return noiseA * rng.NormFloat64() }
					},
				}, simStart)
				if s.failure != "" {
					t.Fatal(s.failure)
				}
				var wait time.Duration
				for _, c := range s.commands {
					if at := c.at.Sub(simStart.Add(back)); c.device == "evse" && c.w > 0 && at >= 0 {
						wait = at
						break
					}
				}
				// The wait itself, and 10 s for the battery to make room.
				if wait < evRestartDwell || wait > evRestartDwell+10*time.Second {
					t.Fatalf("the car's order came after %v, want %v to %v", wait, evRestartDwell, evRestartDwell+10*time.Second)
				}
				// 16 A less 3 A of house and 6 A of car leave the battery 7 A.
				if s.p.EVSE.DrawW < 4139 || s.batteryW() < 4700 {
					t.Fatalf("at the end: car %.0f W, battery %.0f W; want 4140 W and about 4830 W", s.p.EVSE.DrawW, s.batteryW())
				}
				t.Logf("the car's order came after %v", wait)
			})
		}
	}
}

// A hob's pulses on L1 leave the car no 35 s of room in a row. The battery
// must not stand still for a car that cannot start.
func TestIssue1868BatteryChargesWhilePulsesHoldTheCar(t *testing.T) {
	s := runSimScenario(simScenario{run: time.Hour,
		plant: func(p *sitesim.Plant) {
			p.Fuse.RatingA, p.HouseW = 16, houseA(3, 3, 3)
			p.EVSE.Delay, p.EVSE.ReadbackLag, p.Car.MaxW = time.Second, 0, 4140
			p.Battery = &sitesim.Battery{Phases: 3, MaxChargeW: 6000, MaxDischargeW: 6000, CapacityWh: 10000, SoC: .4, Latency: 2 * time.Second}
			for at := time.Minute; at < time.Hour; at += 42 * time.Second {
				p.Events = append(p.Events,
					sitesim.Event{At: at, Kind: sitesim.Change, Do: func(p *sitesim.Plant) { p.HouseW = houseA(12, 3, 3) }},
					sitesim.Event{At: at + 12*time.Second, Kind: sitesim.Change, Do: func(p *sitesim.Plant) { p.HouseW = houseA(3, 3, 3) }})
			}
		},
		lp: func(c *loadpoint.Config) {
			c.MinChargeW, c.MaxChargeW, c.AllowedStepsW = 4140, 4140, []float64{0, 4140}
		},
		setup: func(s *simSite) {
			s.state.SetBatteryManualHold(BatteryManualHold{PowerW: 6000, ExpiresAt: s.p.Now.Add(2 * time.Hour)})
		},
	}, simStart)
	if s.failure != "" {
		t.Fatal(s.failure)
	}
	if gotWh := (s.p.Battery.SoC - .4) * s.p.Battery.CapacityWh; gotWh < 1000 {
		t.Fatalf("the battery took %.0f Wh in an hour beside a car that could not start, want over 1000 Wh", gotWh)
	} else {
		t.Logf("the battery took %.0f Wh, the car %.0f Wh", gotWh, s.p.EVSE.SessionWh)
	}
}
