//go:build unix

package site

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"
)

// F1: a standby box (site.standby_for) beside the primary on one house. The
// standby reads the same meter and inverter through a Modbus proxy that
// records every write it sends (standby-writes.jsonl), so a write is the
// standby's without a change to the house. Chargers are left out: an OCPP
// charger follows one central system, which stays the primary.
func init() {
	scenarios = append(scenarios,
		scenario{name: "f1-standby", dir: "f1-standby-two-boxes-25A", minutes: 14,
			run: func(c *runCtx) (map[string]any, error) { return f1(c, 25) }, judge: judgeF1,
			// The primary's SIGKILL is r4-25's power cut, not the standby's.
			tolerate: map[string]string{histHomeKnown: "a power cut loses the last minute before it: the journal brings back one record, so the minute the primary is killed in may keep only a few seconds (r4-25's known line); whether that minute is judged depends on where in it the kill falls"}})
	provenance["f1-standby"] = struct {
		catalog []string
		sources []string
	}{nil, []string{"https://github.com/srcfl/ftw/issues/2286", "https://github.com/srcfl/ftw/pull/2499"}}
}

// The standby's ports in the lane: its API, and one Modbus proxy per device
// from standbyProxyBase on.
func (l lane) standbyAPI() int       { return int(l) + 92 }
func (l lane) standbyProxyBase() int { return int(l) + 94 }

const (
	standbyWritesFile = "standby-writes.jsonl"
	standbyHealthFile = "standby-health.jsonl"
	// standbyBackS is how soon a standby holds again once the primary is
	// healthy: one poll (15 s), its probe's timeout (5 s) and 5 s of slack.
	// The rig, FTW and the house share one clock, fast or not, so these are
	// the clock's seconds.
	standbyBackS = 15 + 5 + 5.0
	// The standby block's states on /api/health (cmd/ftw/standby_guard.go).
	standbyHeld   = "standby"
	standbyReady  = "ready"
	standbyActive = "active"
)

// ---- a Modbus-TCP proxy that records writes ----

// modbusWrite is one write function code a client sent through the proxy.
type modbusWrite struct {
	T      float64 `json:"t"`
	Device string  `json:"device"`
	FC     int     `json:"fc"`
	Addr   int     `json:"addr"`
}

type modbusProxy struct {
	device   string
	upstream string
	ln       net.Listener
	rec      *writeLog
	wg       sync.WaitGroup
	mu       sync.Mutex
	conns    []net.Conn
}

type writeLog struct {
	mu   sync.Mutex
	path string
}

func (w *writeLog) add(x modbusWrite) {
	b, _ := json.Marshal(x)
	w.mu.Lock()
	defer w.mu.Unlock()
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	f.Write(append(b, '\n'))
	f.Close()
}

func startModbusProxy(device string, port, upstream int, rec *writeLog) (*modbusProxy, error) {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, err
	}
	p := &modbusProxy{device: device, upstream: fmt.Sprintf("127.0.0.1:%d", upstream), ln: ln, rec: rec}
	p.wg.Add(1)
	go p.serve()
	return p, nil
}

func (p *modbusProxy) serve() {
	defer p.wg.Done()
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		u, err := net.DialTimeout("tcp", p.upstream, 5*time.Second)
		if err != nil {
			c.Close()
			continue
		}
		p.mu.Lock()
		p.conns = append(p.conns, c, u)
		p.mu.Unlock()
		p.wg.Add(2)
		go func() { defer p.wg.Done(); io.Copy(c, u); c.Close() }()
		go func() { defer p.wg.Done(); p.forward(c, u); u.Close() }()
	}
}

// forward copies Modbus-TCP frames from the client to the device, frame by
// frame (MBAP header, then the PDU), and records each write function code.
func (p *modbusProxy) forward(c, u net.Conn) {
	hdr := make([]byte, 7)
	for {
		if _, err := io.ReadFull(c, hdr); err != nil {
			return
		}
		n := int(binary.BigEndian.Uint16(hdr[4:6])) - 1
		if n < 0 || n > 260 {
			return
		}
		pdu := make([]byte, n)
		if _, err := io.ReadFull(c, pdu); err != nil {
			return
		}
		if len(pdu) > 0 {
			switch fc := int(pdu[0]); fc {
			case 0x05, 0x06, 0x0F, 0x10:
				addr := -1
				if len(pdu) >= 3 {
					addr = int(binary.BigEndian.Uint16(pdu[1:3]))
				}
				p.rec.add(modbusWrite{T: now(), Device: p.device, FC: fc, Addr: addr})
			}
		}
		if _, err := u.Write(append(append([]byte(nil), hdr...), pdu...)); err != nil {
			return
		}
	}
}

func (p *modbusProxy) close() {
	p.ln.Close()
	p.mu.Lock()
	for _, c := range p.conns {
		c.Close()
	}
	p.mu.Unlock()
	p.wg.Wait()
}

// ---- the standby box ----

type standbyHealth struct {
	Status    string `json:"status"`
	DriversOK int    `json:"drivers_ok"`
	Standby   *struct {
		State  string `json:"state"`
		Reason string `json:"reason"`
	} `json:"standby"`
}

func (h standbyHealth) state() string {
	if h.Standby == nil {
		return ""
	}
	return h.Standby.State
}

type standbyBox struct {
	st      *stack
	url     string
	dir     string
	proxies []*modbusProxy
	stop    chan struct{}
	done    chan struct{}
}

// startStandby starts a second Core on the lane with the primary's config,
// site.standby_for set to the primary, every Modbus device behind a proxy,
// no OCPP and no loadpoints, and its own state.
func (st *stack) startStandby() (*standbyBox, error) {
	sb := &standbyBox{st: st, url: fmt.Sprintf("http://127.0.0.1:%d", st.lane.standbyAPI()),
		dir: filepath.Join(st.rundir, "standby")}
	if err := os.MkdirAll(sb.dir, 0o755); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(st.cfg)
	if err != nil {
		return nil, err
	}
	// Core rewrites its config as YAML once it saves a setting.
	var cfg map[string]any
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	rec := &writeLog{path: filepath.Join(st.rundir, standbyWritesFile)}
	ids := make([]string, 0, len(st.ports.Devices))
	for id := range st.ports.Devices {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	proxied := map[int]int{} // device port -> proxy port
	for i, id := range ids {
		d := st.ports.Devices[id]
		if d.Modbus == 0 {
			continue
		}
		port := st.lane.standbyProxyBase() + i
		if port > int(st.lane)+99 {
			sb.close()
			return nil, fmt.Errorf("more Modbus devices than proxy ports in the lane")
		}
		p, err := startModbusProxy(id, port, d.Modbus, rec)
		if err != nil {
			sb.close()
			return nil, err
		}
		sb.proxies = append(sb.proxies, p)
		proxied[d.Modbus] = port
	}
	for _, dr := range cfg["drivers"].([]any) {
		mb, _ := dr.(map[string]any)["capabilities"].(map[string]any)["modbus"].(map[string]any)
		if mb == nil {
			continue
		}
		port, _ := mb["port"].(int)
		pp, ok := proxied[port]
		if !ok {
			sb.close()
			return nil, fmt.Errorf("no proxy for Modbus port %d", port)
		}
		mb["port"] = pp
	}
	cfg["site"].(map[string]any)["standby_for"] = st.ftw
	cfg["api"] = map[string]any{"port": st.lane.standbyAPI()}
	cfg["ocpp"] = map[string]any{"enabled": false}
	delete(cfg, "loadpoints")
	delete(cfg, "config_database")
	cfg["state"] = map[string]any{"path": filepath.Join(sb.dir, "state.db")}
	b, _ := json.MarshalIndent(cfg, "", "  ")
	cfgPath := filepath.Join(sb.dir, "config.yaml")
	if err := os.WriteFile(cfgPath, b, 0o644); err != nil {
		sb.close()
		return nil, err
	}
	if st.engine() == "energyplan" {
		bundle := filepath.Join(sb.dir, "optimizer", "native")
		if err := os.MkdirAll(bundle, 0o755); err != nil {
			sb.close()
			return nil, err
		}
		if err := os.Symlink(filepath.Join(st.env.root, "optimizer", "native", "bundle"), filepath.Join(bundle, "bundle")); err != nil {
			sb.close()
			return nil, err
		}
	}
	if err := st.ps.start("standby", []string{st.env.ftwBin, "-config", cfgPath,
		"-web", filepath.Join(st.env.root, "web"), "-drivers", filepath.Join(st.env.root, "drivers")},
		sb.dir, []string{"GOMAXPROCS=4"}, filepath.Join(st.rundir, "ftw-standby.log")); err != nil {
		sb.close()
		return nil, err
	}
	if err := waitHTTP(sb.url+"/api/status", 90*time.Second); err != nil {
		sb.close()
		return nil, err
	}
	sb.stop, sb.done = make(chan struct{}), make(chan struct{})
	go sb.record()
	return sb, nil
}

// record keeps the standby's /api/health once a second.
func (sb *standbyBox) record() {
	defer close(sb.done)
	path := filepath.Join(sb.st.rundir, standbyHealthFile)
	for {
		t0 := time.Now()
		line := map[string]any{"t": now()}
		if b, err := call("GET", sb.url+"/api/health", nil, nil); err != nil {
			line["err"] = err.Error()
		} else {
			line["health"] = json.RawMessage(b)
		}
		b, _ := json.Marshal(line)
		if f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			f.Write(append(b, '\n'))
			f.Close()
		}
		select {
		case <-sb.stop:
			return
		case <-time.After(time.Second - time.Since(t0)):
		}
	}
}

func (sb *standbyBox) health() (standbyHealth, error) {
	var h standbyHealth
	_, err := call("GET", sb.url+"/api/health", nil, &h)
	return h, err
}

// set asks the standby to take over or hold, and returns the HTTP status,
// the state it answers and the refusal's reason, if any.
func (sb *standbyBox) set(active bool) (int, string, string) {
	b, _ := json.Marshal(map[string]any{"active": active})
	resp, err := client.Post(sb.url+"/api/standby", "application/json", bytes.NewReader(b))
	if err != nil {
		return 0, "", err.Error()
	}
	defer resp.Body.Close()
	var body struct {
		State  string `json:"state"`
		Reason string `json:"reason"`
	}
	json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body.State, body.Reason
}

func (sb *standbyBox) close() {
	if sb.stop != nil {
		close(sb.stop)
		<-sb.done
		sb.stop = nil
	}
	sb.st.ps.stop("standby", syscall.SIGTERM, 30*time.Second)
	for _, p := range sb.proxies {
		p.close()
	}
	sb.proxies = nil
}

// ---- F1. Two boxes on one house ----

// f1: house 25 A, the hybrid at 60 % covering the house in
// self_consumption, no charger. The standby runs beside the primary for
// 2.5 min of house steps; the primary is killed (SIGKILL); once the
// standby says ready the owner moves control to it and the house steps;
// then the primary starts again and the standby must hold within a poll.
func f1(c *runCtx, fuse float64) (map[string]any, error) {
	meta := map[string]any{"scenario": "f1", "fuse": fuse, "soc_pct": 60, "standby_back_s": standbyBackS}
	spec := stackSpec{fuseA: fuse, loadsW: houseA(3), socPct: 60, mode: "self_consumption", chargers: []charger{}}
	err := with(c, spec, func(st *stack) error {
		// (b) judges the meter while both boxes read it, not the primary's
		// start: the standby comes up once the primary reads it live.
		if !waitUntil(90*time.Second, 500*time.Millisecond, func() bool {
			var s ftwStatus
			return st.get("/api/status", &s) == nil && s.Drivers["meter"].SrcState == "live"
		}) {
			return errors.New("the primary never read its site meter")
		}
		st.mark("primary_live")
		sb, err := st.startStandby()
		if err != nil {
			return err
		}
		defer sb.close()
		if _, err := call("POST", sb.url+"/api/mode", map[string]any{"mode": st.mode()}, nil); err != nil {
			return err
		}
		st.mark("standby_up")
		if !waitUntil(90*time.Second, time.Second, func() bool {
			h, err := sb.health()
			return err == nil && h.state() == standbyHeld && h.Standby.Reason == "primary_healthy"
		}) {
			return errors.New("the standby never saw the primary healthy")
		}
		st.mark("standby_sees_primary")
		code, state, reason := sb.set(true)
		meta["early_takeover_http"], meta["early_takeover_reason"], meta["early_takeover_state"] = code, reason, state
		// The primary drives the battery through house steps while the
		// standby watches.
		if err := st.steps([]houseStep{{"both_3a", 3, 0, 30}, {"both_7a", 7, 0, 60}, {"both_5a", 5, 0, 60}, {"both_3a_again", 3, 0, 30}}); err != nil {
			return err
		}
		st.mark("kill")
		st.stopFTW(syscall.SIGKILL)
		var ready bool
		waitUntil(400*time.Second, time.Second, func() bool {
			h, err := sb.health()
			ready = err == nil && h.state() == standbyReady
			return ready
		})
		if !ready {
			return errors.New("the standby never said ready with the primary down")
		}
		st.mark("ready")
		st.mark("takeover")
		code, state, reason = sb.set(true)
		meta["takeover_http"], meta["takeover_state"], meta["takeover_reason"] = code, state, reason
		sleepS(30)
		if err := st.steps([]houseStep{{"standby_8a", 8, 0, 75}, {"standby_4a", 4, 0, 45}}); err != nil {
			return err
		}
		st.mark("restart")
		if err := st.startFTW(); err != nil {
			return err
		}
		if !waitUntil(120*time.Second, 500*time.Millisecond, func() bool {
			var h standbyHealth
			_, err := call("GET", st.ftw+"/api/health", nil, &h)
			return err == nil && h.Status != "starting" && h.DriversOK > 0
		}) {
			return errors.New("the restarted primary never read a device")
		}
		st.mark("primary_healthy")
		if waitUntil(120*time.Second, 500*time.Millisecond, func() bool {
			h, err := sb.health()
			return err == nil && h.state() == standbyHeld
		}) {
			st.mark("standby_back")
		}
		// A step the standby would follow if it still wrote.
		if err := st.steps([]houseStep{{"primary_7a", 7, 0, 60}, {"primary_3a", 3, 0, 30}}); err != nil {
			return err
		}
		st.mark("end")
		return nil
	})
	return meta, err
}

// standbyWrites is every write the standby sent, in order.
func (d *runData) standbyWrites() []modbusWrite {
	var out []modbusWrite
	readLines(filepath.Join(d.dir, standbyWritesFile), func(b []byte) {
		var w modbusWrite
		if json.Unmarshal(b, &w) == nil {
			out = append(out, w)
		}
	})
	return out
}

type standbyHealthLine struct {
	T      float64        `json:"t"`
	Health *standbyHealth `json:"health"`
}

func (d *runData) standbyHealth() []standbyHealthLine {
	var out []standbyHealthLine
	readLines(filepath.Join(d.dir, standbyHealthFile), func(b []byte) {
		var l standbyHealthLine
		if json.Unmarshal(b, &l) == nil {
			out = append(out, l)
		}
	})
	return out
}

// meterFresh is whether the primary read its site meter live in this
// second.
func meterFresh(r *sample) bool {
	if r.Status == nil {
		return false
	}
	m, ok := r.Status.Drivers["meter"]
	return ok && m.Status == "ok" && m.SrcState == "live"
}

// judgeF1: (a) the standby wrote nothing before the owner moved control to
// it; (b) the primary's site meter stayed live with the standby reading
// beside it; (c) after the takeover the standby drives the battery through
// a house step and the fuse holds; (d) once the primary is healthy again
// the standby holds within a poll and writes nothing more.
func judgeF1(d *runData) (metrics, []criterion) {
	mk := func(k string) (float64, bool) { v, ok := d.marks[k]; return v, ok }
	tUp, _ := mk("standby_up")
	tKill, okKill := mk("kill")
	tTake, okTake := mk("takeover")
	tStep, okStep := mk("standby_8a")
	tStepBack, _ := mk("standby_4a")
	tHealthy, okHealthy := mk("primary_healthy")
	t1, _ := mk("end")
	writes := d.standbyWrites()
	var before, after, inverterAfter, afterBack int
	health := d.standbyHealth()
	// When the standby first said standby again after the primary was
	// healthy, from its own health record.
	var tBack *float64
	if okHealthy {
		for _, l := range health {
			if l.T >= tHealthy && l.Health != nil && l.Health.state() == standbyHeld {
				v := l.T
				tBack = &v
				break
			}
		}
	}
	for _, w := range writes {
		switch {
		case !okTake || w.T < tTake:
			before++
		default:
			after++
			if w.Device == "inverter" && (!okHealthy || w.T < tHealthy) {
				inverterAfter++
			}
		}
		if tBack != nil && w.T > *tBack {
			afterBack++
		}
	}
	// The standby's state while the primary ran.
	var heldSamples, polled int
	for _, l := range health {
		if l.T >= tUp && (!okKill || l.T < tKill) && l.Health != nil {
			polled++
			if l.Health.state() == standbyHeld {
				heldSamples++
			}
		}
	}
	both := d.window(tUp, tKill)
	fresh := 0
	for _, r := range both {
		if meterFresh(r) {
			fresh++
		}
	}
	freshShare := 0.0
	if len(both) > 0 {
		freshShare = float64(fresh) / float64(len(both))
	}
	// The battery after the takeover: + charge, - discharge.
	bat := func(t0, t1 float64) float64 { return meanOf(d.window(t0, t1), batSigned) }
	preStep := bat(tTake+10, tStep)
	onStep := bat(tStep+30, tStepBack)
	gridOnStep := meanOf(d.window(tStep+30, tStepBack), func(r *sample) float64 { return r.SiteW })
	backS := (*float64)(nil)
	if tBack != nil {
		v := *tBack - tHealthy
		backS = &v
	}
	m := metrics{
		"standby_writes_total":                 len(writes),
		"standby_writes_before_takeover":       before,
		"standby_writes_after_takeover":        after,
		"standby_inverter_writes_while_active": inverterAfter,
		"standby_writes_after_back":            afterBack,
		"standby_held_share_while_primary_ran": round(float64(heldSamples)/math.Max(float64(polled), 1), 4),
		"primary_meter_live_share":             round(freshShare, 4),
		"primary_meter_samples":                len(both),
		"early_takeover_http":                  d.meta["early_takeover_http"],
		"early_takeover_reason":                d.meta["early_takeover_reason"],
		"takeover_http":                        d.meta["takeover_http"],
		"takeover_state":                       d.meta["takeover_state"],
		"battery_before_step_w":                math.Round(preStep),
		"battery_on_step_w":                    math.Round(onStep),
		"grid_on_step_w":                       math.Round(gridOnStep),
		"standby_back_after_s":                 roundp(backS, 1),
	}
	if okKill {
		if r, ok := mk("ready"); ok {
			m["ready_after_kill_s"] = round(r-tKill, 1)
		}
	}
	for k, v := range d.overage(tUp, t1, d.metaF("fuse")) {
		m[k] = v
	}
	return m, []criterion{
		crit("the standby holds while the primary runs", polled > 0 && heldSamples == polled),
		crit("the standby refuses a takeover while the primary is healthy (409 primary_healthy)",
			d.metaF("early_takeover_http") == 409 && d.meta["early_takeover_reason"] == "primary_healthy"),
		crit("(a) the standby sends no device write before the owner moves control to it", okTake && before == 0),
		crit("(b) the primary's site meter stays live with the standby attached, 99 % of samples", len(both) > 0 && freshShare >= 0.99),
		crit("the standby takes over once ready (200, active)", d.metaF("takeover_http") == 200 && d.meta["takeover_state"] == standbyActive),
		// 8 A per phase is 5 520 W of house against 3 A's 2 070 W; the
		// battery's 5 kW caps what it covers.
		crit("(c) the battery follows the standby through a house step", okStep && inverterAfter > 0 && onStep <= preStep-2000),
		crit("(c) fuse holds", !anyBlown(d.window(tUp, t1))),
		crit("(d) the standby holds within one poll of the primary's return", okHealthy && le(backS, standbyBackS)),
		crit("(d) the standby sends no write once it holds again", tBack != nil && afterBack == 0),
	}
}
