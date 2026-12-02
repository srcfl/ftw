package thermaltwin

import (
	"math"
	"strings"
	"testing"
	"time"
)

// A floor that answers half an hour late, then gives heat back to the slab:
// what the candidate is for.
func lateFloor(windows int, observe func(Sample)) {
	temp, hist := 24.0, make([]float64, 8)
	for i := 0; i < windows; i++ {
		p := 0.0
		if (i/5)%2 == 0 { // on and off for two and a half hours
			p = 0.6 + 0.3*float64(i%3)
		}
		rate := func(tIn float64) float64 {
			return 0.4*(21-tIn) + 0.3*p + 1.2*hist[0] - 0.2*hist[1] - 0.2*hist[2] - 0.1*hist[4] + 0.3
		}
		start := temp
		temp += windowH * rate(temp)
		observe(Sample{TInStartC: start, TInEndC: temp, TOutC: 21, PowerKW: p, Contiguous: i > 0})
		hist = append([]float64{p}, hist[:7]...)
	}
}

func feedBoth(twin *Twin, lag *Lagged) func(Sample) {
	return func(s Sample) {
		before := twin.Theta
		if twin.Observe(s) {
			lag.Observe(s, before, twin.lastErrK, twin.lastJudged)
		} else {
			lag.Break()
		}
	}
}

func TestLaggedBeatsTheTwinOnALateFloor(t *testing.T) {
	twin, lag := NewFor("z/room"), NewLagged("z/room")
	lateFloor(400, feedBoth(twin, lag))
	if lag.All.Evaluations < 300 {
		t.Fatalf("evaluations = %d", lag.All.Evaluations)
	}
	if lag.All.MAEK > 0.5*lag.All.TwinMAEK {
		t.Errorf("candidate MAE %.3f, twin %.3f: the delay was not learned", lag.All.MAEK, lag.All.TwinMAEK)
	}
}

func TestLaggedScoresAStretchAfterHeatWentOff(t *testing.T) {
	lag := NewLagged("z/room")
	temp := 25.0
	for i := 0; i < 24; i++ {
		p := 0.6
		if i >= 12 {
			p = 0
		}
		next := temp
		if p == 0 {
			next -= 0.2
		}
		lag.Observe(Sample{TInStartC: temp, TInEndC: next, TOutC: 21, PowerKW: p, Contiguous: i > 0}, [3]float64{}, 0.4, i >= 5)
		temp = next
	}
	// Stretches starting at windows 12, 13 and 14 had a mean of 0.6, 0.4 and
	// 0.2 kW over the three windows before; from window 15 it was zero.
	if got := lag.AfterOff.Evaluations; got != 3 {
		t.Errorf("after-off evaluations = %d, want 3", got)
	}
	if math.Abs(lag.AfterOff.TwinBiasK-0.4) > 1e-9 {
		t.Errorf("twin bias = %v, want the sign kept", lag.AfterOff.TwinBiasK)
	}
}

// A gap leaves the heat of the hours before unknown: nothing is learned or
// judged until it is known again.
func TestLaggedWaitsAfterAGap(t *testing.T) {
	twin, lag := NewFor("z/room"), NewLagged("z/room")
	lateFloor(60, feedBoth(twin, lag))
	samples, evals := lag.Samples, lag.All.Evaluations
	s := Sample{TInStartC: 24, TInEndC: 24, TOutC: 21, PowerKW: 0.5}
	for i := 0; i < lagWindows; i++ {
		s.Contiguous = i > 0
		feedBoth(twin, lag)(s)
	}
	if lag.Samples != samples || lag.All.Evaluations != evals {
		t.Errorf("learned across a gap: samples %d→%d, evaluations %d→%d", samples, lag.Samples, evals, lag.All.Evaluations)
	}
	s.Contiguous = true
	feedBoth(twin, lag)(s)
	if lag.Samples != samples+1 {
		t.Errorf("samples = %d, want %d once the history is whole", lag.Samples, samples+1)
	}
}

// The candidate must not touch the twin: the same readings give the same
// twin whether or not stored candidate state exists, and its own state
// survives a restart under its own key.
func TestServiceKeepsTheCandidateApart(t *testing.T) {
	tele, store := fakeTele{}, fakeStore{}
	s := newTestService(tele, store, livingRoom)
	h := &house{a: 1.0 / 40, b: 1.0 / 15, c: 0.05, tIn: 20}
	run(s, t0, 8*30+1, func(now time.Time) {
		h.step(0, 2, 1.0/60)
		tele["wiser/room_temp_c"] = metric{h.tIn, now}
		tele["heishamon/hp_power_w"] = metric{2000, now}
	})
	z := zoneStatus(t, s, livingRoom.Key)
	if z.Samples != 8 || z.Candidate.Samples != 2 {
		t.Fatalf("samples = %d, candidate = %d, want 8 and 2", z.Samples, z.Candidate.Samples)
	}
	if strings.HasPrefix(laggedKeyRoot, stateKeyRoot) {
		t.Error("the candidate's key would be swept as a twin")
	}
	restored := newTestService(fakeTele{}, store, livingRoom)
	if got := zoneStatus(t, restored, livingRoom.Key).Candidate.Samples; got != 2 {
		t.Errorf("restored candidate samples = %d, want 2", got)
	}
	store[laggedKeyRoot+livingRoom.Key] = "broken"
	again := newTestService(fakeTele{}, store, livingRoom)
	if got := zoneStatus(t, again, livingRoom.Key); got.Samples != 8 || got.Candidate.Samples != 0 {
		t.Errorf("twin %d, candidate %d: a broken candidate must cost only itself", got.Samples, got.Candidate.Samples)
	}
	newTestService(fakeTele{}, store)
	for key := range store {
		t.Errorf("%s left behind by a zone no longer declared", key)
	}
}

func provenLagged() *Lagged {
	l := NewLagged("z/room")
	l.Samples = minSamplesForTrust
	l.History = make([]float64, lagWindows)
	l.All = LaggedScore{Evaluations: 100, MAEK: 0.4, TwinMAEK: 0.5, PersistenceMAEK: 0.9, WarmMissShare: 0.05, HeatVariedShare: 0.5}
	l.AfterOff = LaggedScore{Evaluations: 20, MAEK: 0.4, TwinMAEK: 0.6}
	return l
}

func TestLaggedTrustFollowsTheZone(t *testing.T) {
	if got := provenLagged().Status(); got != StatusTrusted {
		t.Errorf("a lively floor at half of no-change = %s", got)
	}
	cold := provenLagged()
	cold.All.WarmMissShare = 0.11
	if got := cold.Status(); got != StatusUnproven {
		t.Errorf("colder than predicted too often = %s", got)
	}
	still := provenLagged()
	still.All.MAEK, still.All.PersistenceMAEK = 0.13, 0.12
	if got := still.Status(); got != StatusUnproven {
		t.Errorf("no better than no change = %s", got)
	}
	l := provenLagged()
	l.Status()
	l.All.WarmMissShare = 0.12
	if got := l.Status(); got != StatusTrusted {
		t.Errorf("just past the limit after trust = %s", got)
	}
	l.All.WarmMissShare = 0.2
	if got := l.Status(); got != StatusDrifting || l.Forecast(time.Now()) != nil {
		t.Errorf("far past the limit = %s, or still forecasts", got)
	}
	few := provenLagged()
	few.AfterOff.Evaluations = 3
	if got := few.Status(); got != StatusLearning {
		t.Errorf("hardly ever off = %s", got)
	}
}

// Half a year without heat must not stop either form learning the loss.
func TestLongSummerDoesNotFreezeLearning(t *testing.T) {
	twin, lag := NewFor("z/room"), NewLagged("z/room")
	observe := feedBoth(twin, lag)
	for i := 0; i < 180*48; i++ {
		in := 22 + math.Sin(float64(i)/7)
		observe(Sample{TInStartC: in, TInEndC: in - 0.1, TOutC: 20, Contiguous: i > 0})
	}
	for i := range twin.P {
		if twin.P[i][i] > 1.01*maxCovariance {
			t.Errorf("twin covariance %d = %v", i, twin.P[i][i])
		}
	}
	for i := range lag.H {
		if !(lag.H[i][i] > 0) || math.IsInf(lag.H[i][i], 0) || math.IsNaN(lag.H[i][i]) {
			t.Errorf("candidate precision %d = %v", i, lag.H[i][i])
		}
	}
	before, beforeLag := twin.Theta, lag.Theta
	for i := 0; i < 96; i++ {
		in := 22 + math.Sin(float64(i)/7)
		observe(Sample{TInStartC: in, TInEndC: in - 0.4, TOutC: 20, Contiguous: true})
	}
	if math.Abs(twin.Theta[2]-before[2]) < 1e-3 && math.Abs(twin.Theta[0]-before[0]) < 1e-3 {
		t.Error("twin frozen")
	}
	if math.Abs(lag.Theta[2]-beforeLag[2]) < 1e-3 && math.Abs(lag.Theta[0]-beforeLag[0]) < 1e-3 {
		t.Error("candidate frozen")
	}
}

// slowHouse hardly moves in three hours; heat alternates every six hours.
func slowHouse(windows int, observe func(Sample)) {
	temp := 21.0
	for i := 0; i < windows; i++ {
		p := 2.0
		if (i/12)%2 == 0 {
			p = 6
		}
		out := 3 * math.Sin(float64(i)/29)
		start := temp
		temp += windowH * ((out-temp)/100 + p/20)
		observe(Sample{TInStartC: start, TInEndC: temp, TOutC: out, PowerKW: p, Contiguous: i > 0})
	}
}

func TestASlowHouseIsJudgedOverTwelveHours(t *testing.T) {
	twin, lag := NewFor(""), NewLagged("")
	slowHouse(14*48, feedBoth(twin, lag))
	if lag.Long.Evaluations < 500 {
		t.Fatalf("long evaluations = %d", lag.Long.Evaluations)
	}
	if got := lag.Status(); got != StatusTrusted {
		t.Errorf("status = %s, long = %+v", got, lag.Long)
	}
	// The three-hour score must not decide it, either way.
	lag.All.MAEK, lag.All.PersistenceMAEK = 1, 0.1
	if got := lag.Status(); got != StatusTrusted {
		t.Errorf("a poor three-hour score gave %s", got)
	}
	lag.Long.MAEK = 2 * lag.Long.PersistenceMAEK
	if got := lag.Status(); got == StatusTrusted {
		t.Error("a poor twelve-hour score is still trusted")
	}
	lag.Break()
	if lag.LongPending != nil {
		t.Error("a gap kept the long stretch")
	}
}

func TestAFloorIsNotJudgedOverTwelveHours(t *testing.T) {
	twin, lag := NewFor("z/room"), NewLagged("z/room")
	lateFloor(200, feedBoth(twin, lag))
	if lag.Long.Evaluations != 0 || lag.LongPending != nil {
		t.Errorf("floor kept a long score: %+v", lag.Long)
	}
}

// A house that warms 0.04 K/h more than the candidate has learned: under a
// sensor step in one window, half a kelvin in twelve hours. Its correction
// must close most of that, and stay within its bound.
func TestASlowHouseLearnsItsTwelveHourDrift(t *testing.T) {
	lag := NewLagged("")
	var lags [lagWindows]float64
	window := laggedPending{TInStartC: 21, TInEndC: 21, TOutC: 0, DurationH: windowH, LagsKW: lags}
	drift := 0.04
	errAt := func() float64 {
		lag.LongPending = nil
		temp := 21.0
		for i := 0; i < longHorizonWindows; i++ {
			w := window
			w.Theta = lag.theta()
			w.TInStartC = temp
			w.TInEndC = temp + windowH*(dotLagged(lag.Theta, laggedRegressor(temp, 0, 0, lags))+drift)
			temp = w.TInEndC
			lag.LongPending = append(lag.LongPending, w)
		}
		before := simulate(lag.LongPending, func(tIn float64, w laggedPending) float64 {
			return dotLagged(lag.LongPending[0].Theta, laggedRegressor(tIn, w.TOutC, w.PowerKW, w.LagsKW))
		}) - temp
		lag.evaluateLong()
		return before
	}
	first := errAt()
	if first > -0.4 {
		t.Fatalf("first twelve-hour error %.3f K: the drift was not built in", first)
	}
	var last float64
	for i := 0; i < 400; i++ {
		last = errAt()
	}
	if math.Abs(last) > 0.25*math.Abs(first) {
		t.Errorf("after 400 judgements the error is %.3f K, from %.3f K", last, first)
	}
	if lag.CorrKPerH <= 0 || lag.CorrKPerH > corrMaxKPerH {
		t.Errorf("correction %.3f K/h", lag.CorrKPerH)
	}
}

// A floor's correction comes from its three-hour stretches; a slow zone's
// does not.
func TestOnlyAFloorCorrectsFromThreeHours(t *testing.T) {
	for _, tc := range []struct {
		boundary string
		moves    bool
	}{{"z/room", true}, {"", false}} {
		lag := NewLagged(tc.boundary)
		var lags [lagWindows]float64
		for i := 0; i < EvalHorizonWindows; i++ {
			lag.Pending = append(lag.Pending, laggedPending{TInStartC: 24, TInEndC: 24.5, TOutC: 21, DurationH: windowH, LagsKW: lags, Theta: lag.theta()})
		}
		lag.evaluate(0)
		if moved := lag.CorrKPerH != 0; moved != tc.moves {
			t.Errorf("boundary %q: correction %.4f", tc.boundary, lag.CorrKPerH)
		}
	}
}

func TestSlowZoneForecastDoesNotRequireAfterOff(t *testing.T) {
	twin, lag := NewFor(""), NewLaggedFor("", EmitterHydronic)
	slowHouse(14*48, feedBoth(twin, lag))
	if lag.AfterOff.Evaluations != 0 {
		t.Fatalf("expected 0 after-off evals on always-on house, got %d", lag.AfterOff.Evaluations)
	}
	if lag.Status() != StatusTrusted {
		t.Fatalf("status = %s, want trusted (long=%+v)", lag.Status(), lag.Long)
	}
	if lag.Forecast(time.Now()) == nil {
		t.Error("slow hydronic house returned nil Forecast despite trusted 12h score")
	}
	p := lag.Params()
	if p.TauH == nil || p.CapacityKWhPerK == nil || *p.TauH < 20 || *p.TauH > 200 {
		t.Errorf("unexpected hydronic params: %+v", p)
	}
	// Higher lags beyond activeLags=2 must stay identically zero.
	for i := 5; i < laggedDim; i++ {
		if lag.Theta[i] != 0 {
			t.Errorf("inactive lag theta[%d] = %v, want 0", i, lag.Theta[i])
		}
	}
}

func TestSuspectAndHuberProtectLearning(t *testing.T) {
	lag := NewLaggedFor("z/room", EmitterElectricFloor)
	lateFloor(120, func(s Sample) {
		lag.Observe(s, [3]float64{}, 0, false)
	})
	before := lag.Theta
	// Inject 10 suspect (flatlined / phantom-limited) windows: Theta must not move.
	for i := 0; i < 10; i++ {
		lag.Observe(Sample{TInStartC: 26.1, TInEndC: 26.1, TOutC: 21.0, PowerKW: 0, Contiguous: true, Suspect: true}, [3]float64{}, 0, false)
	}
	if lag.Theta != before || lag.Skipped != 10 {
		t.Errorf("suspect windows changed theta or skipped=%d", lag.Skipped)
	}
	// Inject a huge fireplace spike (+2.5 K/h): bounded physical loss 'a' must stay >= 0.08.
	lag.Observe(Sample{TInStartC: 24.0, TInEndC: 25.25, TOutC: 21.0, PowerKW: 0, Contiguous: true}, [3]float64{}, 0, false)
	if lag.Theta[0] < 0.08 {
		t.Errorf("loss coefficient a = %v dropped below physical bound", lag.Theta[0])
	}
}

func TestServiceFlowTempAndPhantomLimitGuard(t *testing.T) {
	tele, store := fakeTele{}, fakeStore{}
	zFlow := Zone{Key: "LK/zone_1_temp_c", SensorDriver: "LK", SensorMetric: "zone_1_temp_c", HeatInput: "CTC/hp_flow_temp_c", Emitter: EmitterHydronic}
	zFloor := Zone{Key: "wiser_7/floor_temp_c", SensorDriver: "wiser_7", SensorMetric: "floor_temp_c", Boundary: "wiser_7/room_temp_c", Emitter: EmitterElectricFloor}
	s := newTestService(tele, store, zFlow, zFloor)
	run(s, t0, 8*30+1, func(now time.Time) {
		tele["LK/zone_1_temp_c"] = metric{21.0, now}
		tele["CTC/hp_flow_temp_c"] = metric{32.0, now} // (32-20)/10 = 1.2 normalized
		tele["wiser_7/floor_temp_c"] = metric{26.1, now}
		tele["wiser_7/room_temp_c"] = metric{21.0, now}
		tele["wiser_7/hp_power_w"] = metric{0, now}
		tele["wiser_7/output_limited"] = metric{1, now} // phantom thermal limit!
	})
	stFlow := zoneStatus(t, s, zFlow.Key)
	if stFlow.Candidate.Samples != 2 {
		t.Errorf("flow-temp zone candidate samples = %d, want 2", stFlow.Candidate.Samples)
	}
	stFloor := zoneStatus(t, s, zFloor.Key)
	if stFloor.Candidate.Skipped < 8 || stFloor.Candidate.Samples != 0 {
		t.Errorf("phantom-limited floor: skipped=%d, samples=%d, want >=8 skipped and 0 learned", stFloor.Candidate.Skipped, stFloor.Candidate.Samples)
	}
}
