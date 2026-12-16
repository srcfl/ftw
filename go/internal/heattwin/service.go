package heattwin

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	specFile   = "heat-twin.json"
	rowsFile   = "heat-twin-rows.jsonl"
	maxReading = 15 * time.Minute // a floor gateway reports every five
	keepRows   = 366 * 96         // a year of quarters is more than the weights need
	slackRows  = 30 * 96          // so the file is rewritten once a month at most
)

// MetricReader is the part of the telemetry store the service reads.
type MetricReader interface {
	LatestMetric(driver, name string) (float64, time.Time, bool)
}

// Service keeps the house's quarters in a file and learns from them. It
// commands nothing.
type Service struct {
	Dir  string
	Tele MetricReader
	// Outdoor is the weather forecast at a time.
	Outdoor func(time.Time) (float64, bool)
	// Flow is a driver's latest power of one kind, "meter", "pv", "battery"
	// or "ev", for what it does not report as a metric.
	Flow func(driver, kind string) (float64, time.Time, bool)

	spec  Spec
	on    bool
	rows  []Row
	slot  int64
	first bool // the slot began before the service did
	sum   map[string]float64
	cnt   map[string]int
	wx    map[string]float64
	flag  map[string]bool
	model *Model

	mu   sync.Mutex
	snap []Zone
	at   time.Time

	cancel context.CancelFunc
	done   chan struct{}
}

// Start reads the history and samples until Stop. Without a spec in Dir the
// house has no such model, and Start does nothing.
func (s *Service) Start(ctx context.Context) {
	js, err := os.ReadFile(filepath.Join(s.Dir, specFile))
	if err != nil {
		return
	}
	if err := json.Unmarshal(js, &s.spec); err != nil {
		slog.Warn("heat twin spec", "err", err)
		return
	}
	if err := s.spec.validate(); err != nil {
		slog.Warn("heat twin spec", "err", err)
		return
	}
	path := filepath.Join(s.Dir, rowsFile)
	if err := compact(path, keepRows, slackRows); err != nil {
		slog.Warn("heat twin rows", "err", err)
	}
	s.rows = load(path)
	s.model = newModel(s.spec)
	s.on, s.first = true, true
	slog.Info("heat twin started", "quarters", len(s.rows))
	ctx, s.cancel = context.WithCancel(ctx)
	s.done = make(chan struct{})
	go func() {
		defer close(s.done)
		s.learn(ctx, time.Now())
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		s.tick(ctx, time.Now())
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				s.tick(ctx, now)
			}
		}
	}()
}

// Stop ends sampling.
func (s *Service) Stop() {
	if s.cancel != nil {
		s.cancel()
		<-s.done
		s.cancel = nil
	}
}

// Enabled is whether the house has the model.
func (s *Service) Enabled() bool { return s.on }

func load(path string) []Row {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var rows []Row
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var r Row
		if json.Unmarshal(sc.Bytes(), &r) != nil || (len(rows) > 0 && r.K <= rows[len(rows)-1].K) {
			continue // a line cut short by a power loss
		}
		rows = append(rows, r)
	}
	// A bad clock is not history.
	for len(rows) > 0 && rows[0].K < rows[len(rows)-1].K-keepRows {
		rows = rows[1:]
	}
	return rows
}

// compact rewrites the file with its newest keep lines once it holds more
// than keep+slack. It counts lines and reads no times: one row from a clock
// set wrong must not delete a year.
func compact(path string, keep, slack int) error {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	lines := 0
	for r := bufio.NewReader(f); ; {
		part, err := r.ReadSlice('\n')
		if err == nil || (err == io.EOF && len(part) > 0) {
			lines++
		}
		if err == io.EOF {
			break
		}
		if err != nil && err != bufio.ErrBufferFull {
			return err
		}
	}
	if lines <= keep+slack {
		return nil
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	r := bufio.NewReader(f)
	for drop := lines - keep; drop > 0; {
		_, err := r.ReadSlice('\n')
		if err == nil {
			drop--
		} else if err != bufio.ErrBufferFull {
			return err
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), rowsFile+".*") // 0600, as the file
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = io.Copy(tmp, r)
	if err == nil {
		err = tmp.Sync()
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (s *Service) append(r Row) {
	if n := len(s.rows); n > 0 && r.K <= s.rows[n-1].K {
		return
	}
	s.rows = append(s.rows, r)
	js, err := json.Marshal(r)
	if err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(s.Dir, rowsFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err == nil {
		_, err = f.Write(append(js, '\n'))
		if e := f.Close(); err == nil {
			err = e
		}
	}
	if err != nil {
		slog.Warn("heat twin rows", "err", err)
	}
	if len(s.rows) <= keepRows+slackRows {
		return
	}
	// The model counts from the first row, so it starts over on the rows that
	// are left, as after a restart.
	s.rows = append([]Row(nil), s.rows[len(s.rows)-keepRows:]...)
	s.model = newModel(s.spec)
	if err := compact(filepath.Join(s.Dir, rowsFile), keepRows, slackRows); err != nil {
		slog.Warn("heat twin rows", "err", err)
	}
}

// tick takes one minute's readings.
func (s *Service) tick(ctx context.Context, now time.Time) {
	slot := now.Unix() / slotS
	if slot != s.slot {
		if s.slot != 0 && !s.first {
			s.append(s.close())
			if slot%2 == 0 {
				s.learn(ctx, now)
			}
		}
		s.first = s.slot == 0 && now.Unix()%slotS > 120
		s.slot = slot
		s.sum, s.cnt, s.flag = map[string]float64{}, map[string]int{}, map[string]bool{}
		s.wx = map[string]float64{}
		for h, v := range s.outlook(now) {
			s.wx[fmt.Sprintf("wx%d", h/4)] = v
		}
	}
	read := func(key string) (float64, bool) {
		driver, metric, ok := strings.Cut(key, "/")
		if !ok {
			return 0, false
		}
		v, at, ok := s.Tele.LatestMetric(driver, metric)
		if kind, power := strings.CutSuffix(metric, "_w"); !ok && power && s.Flow != nil {
			v, at, ok = s.Flow(driver, kind)
		}
		if !ok || now.Sub(at) > maxReading || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		return v, true
	}
	add := func(name, key string, scale, lo, hi float64) (float64, bool) {
		v, ok := read(key)
		if !ok || v < lo || v > hi {
			return 0, false
		}
		s.sum[name] += v * scale
		s.cnt[name]++
		return v, true
	}
	big := 1e6
	add("flow", s.spec.signal("flow"), 1, 5, 89)
	add("hw", s.spec.signal("hw"), 1, 5, 89)
	add("el", s.spec.signal("el"), 1e-3, 0, big)
	add("vh", s.spec.signal("vh"), 1e-3, 0, big)
	if key := s.spec.signal("out"); key != "" {
		add("out", key, 1, -40, 40)
	} else if s.Outdoor != nil {
		if v, ok := s.Outdoor(now); ok {
			s.sum["out"] += v
			s.cnt["out"]++
		}
	}
	if p := s.spec.Pump; p != "" {
		if sg, ok := read(p + "/hp_smartgrid_held"); ok {
			b := 0.0
			if sg > 2.9 {
				b = 1
			}
			s.sum["block"] += b
			s.cnt["block"]++
			if of, ok := read(p + "/hp_flow_offset_c"); ok {
				v := 0.0
				if of > 1 && b == 0 {
					v = 1
				}
				s.sum["pre"] += v
				s.cnt["pre"]++
			}
		}
	}
	for _, z := range s.spec.Loops {
		sensor, open := s.spec.loopKeys(z)
		add(fmt.Sprintf("l%d", z.Zone), sensor, 1, 10, 40)
		add(fmt.Sprintf("o%d", z.Zone), open, .01, 0, 100)
	}
	add("stove", s.spec.Stove, 1, 5, 60)
	var floors float64
	for _, f := range s.spec.heated() {
		add("r:"+f.id, f.room, 1, 10, 40)
		add("f:"+f.id, f.floor, 1, 10, 45)
		if v, ok := add("p:"+f.id, f.power, 1e-3, 0, big); ok && f.power != s.spec.signal("el") {
			floors += v
		}
		if f.door {
			if v, ok := read(s.spec.Door); ok && v >= .5 {
				s.flag[f.id] = true
			}
		}
	}
	pv, pvOK := add("sun", s.spec.PV, -1e-3, -big, big)
	meter, ok := read(s.spec.Meter)
	if !ok || !pvOK {
		return
	}
	rest := meter - pv
	for _, key := range []string{s.spec.Battery, s.spec.EV, s.spec.signal("el")} {
		v, _ := read(key)
		rest -= v
	}
	s.sum["house"] += math.Max(0, math.Min(5, math.Max(0, math.Min(8000, rest))/1000-floors/1000))
	s.cnt["house"]++
}

// close is the quarter's row.
func (s *Service) close() Row {
	r := Row{K: s.slot, V: map[string]float64{}}
	for name, n := range s.cnt {
		if n >= 5 {
			r.V[name] = math.Round(s.sum[name]/float64(n)*1e4) / 1e4
		}
	}
	for name, v := range s.wx {
		r.V[name] = math.Round(v*1e3) / 1e3
	}
	// A shower: the tank falls fast with no reheat to blame, and the room
	// warms. The quarter after is spoiled too.
	if n := len(s.rows); n >= 1 && s.rows[n-1].K == s.slot-1 {
		p := s.rows[n-1].V
		for _, f := range s.spec.heated() {
			rise := r.V["r:"+f.id] - p["r:"+f.id]
			if f.shower && p["hw"]-r.V["hw"] >= 1 && rise >= .2 && p["r:"+f.id] > 0 && r.V["hw"] > 0 {
				s.flag[f.id] = true
			}
			for _, name := range s.rows[n-1].Flag {
				if name == f.id && (n < 2 || !has(s.rows[n-2].Flag, name)) {
					s.flag[name] = true
				}
			}
		}
	}
	for name := range s.flag {
		r.Flag = append(r.Flag, name)
	}
	return r
}

func has(a []string, v string) bool {
	for _, x := range a {
		if x == v {
			return true
		}
	}
	return false
}

// outlook is the forecast ahead, moved to agree with the house's sensor now
// where it has one.
func (s *Service) outlook(now time.Time) Outlook {
	if s.Outdoor == nil {
		return nil
	}
	base, ok := s.Outdoor(now)
	if !ok {
		return nil
	}
	o := base
	if driver, metric, has := strings.Cut(s.spec.signal("out"), "/"); has {
		v, at, ok := s.Tele.LatestMetric(driver, metric)
		if !ok || now.Sub(at) > maxReading {
			return nil
		}
		o = v
	}
	look := Outlook{}
	var sum float64
	n := 0
	for q := 0; q < 48; q++ {
		v, ok := s.Outdoor(now.Add(time.Duration(q) * 15 * time.Minute))
		if !ok {
			break
		}
		sum += v
		n++
		if n == 12 || n == 32 || n == 48 {
			look[n] = sum/float64(n) + o - base
		}
	}
	return look
}

func (s *Service) learn(ctx context.Context, now time.Time) {
	if ctx.Err() != nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			slog.Error("heat twin", "panic", r)
		}
	}()
	at := time.Now()
	s.model.update(s.rows, s.outlook(now))
	zones := s.model.zones()
	s.mu.Lock()
	s.snap, s.at = zones, now
	s.mu.Unlock()
	if d := time.Since(at); d > 5*time.Second {
		slog.Info("heat twin learned", "took", d.Round(time.Second), "quarters", len(s.rows))
	}
}

// Variant is how one of the two stands.
type Variant struct {
	Status      string  `json:"status"`
	ErrorShare  float64 `json:"error_share"` // of "nothing changes", the latest week
	MAE         float64 `json:"mae"`
	Evaluations int     `json:"evaluations"`
	// Ahead is the guess at the horizon; Off with the heat off, or the pump
	// blocked its first three hours.
	Ahead *float64 `json:"ahead,omitempty"`
	Off   *float64 `json:"off,omitempty"`
}

// Zone is one thing the model guesses.
type Zone struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Kind       Kind    `json:"kind"`
	Sensor     string  `json:"sensor"`
	Power      string  `json:"power,omitempty"` // the room's own heater
	HorizonH   int     `json:"horizon_h"`
	Samples    int     `json:"samples"`
	Now        float64 `json:"now"`
	Twin       Variant `json:"twin"`
	Challenger Variant `json:"challenger"`
	// Response plans a room with an electric floor; ResponseBy is whose it is.
	Response   *Response `json:"response,omitempty"`
	ResponseBy string    `json:"response_by,omitempty"`
}

func (m *Model) zones() []Zone {
	var out []Zone
	for _, p := range m.parts {
		z := Zone{ID: p.id, Name: p.name, Kind: p.kind, Sensor: p.sensor, Power: p.power, HorizonH: p.h / 4, Samples: p.samples, Now: p.now, Response: p.resp}
		if p.resp != nil {
			z.ResponseBy = steeringName
		}
		for v, to := range []*Variant{&z.Twin, &z.Challenger} {
			share, mae, n := p.l[v].share(false)
			*to = Variant{Status: p.status(v), ErrorShare: share, MAE: mae, Evaluations: n}
			if p.nowOK {
				to.Ahead, to.Off = p.guess[v][0], p.guess[v][1]
			}
		}
		out = append(out, z)
	}
	return out
}

// Snapshot is the latest standing and guesses, and when they were made.
func (s *Service) Snapshot() ([]Zone, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Zone{}, s.snap...), s.at
}
