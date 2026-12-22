// Driver fingerprinting: given an open endpoint discovered by a network
// scan (host + port), ask every driver that speaks that protocol whether
// the device is one of its own. Each driver answers true / false / unknown
// via its Lua driver_fingerprint hook (see drivers/fingerprint.go).
//
// This is the auto-detect counterpart to POST /api/drivers/test: test
// validates a driver the operator already picked; fingerprint discovers
// which driver(s) to pick in the first place.
package api

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/scanner"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// The limits of asking one device what it is. Real data loggers are slow,
// take one connection at a time, and some need a moment between two.
const (
	// fingerprintBudget caps one device's sweep, so one that answers nothing
	// does not hold up the rest. It is checked between drivers: a Modbus read
	// in flight cannot be stopped.
	fingerprintBudget = 45 * time.Second
	// fingerprintTimeoutS is how long one answer is waited for. A device on
	// the home's network that needs longer is better added by hand.
	fingerprintTimeoutS = 2
	// fingerprintRest is the pause before a device that dropped or refused a
	// connection is connected to again.
	fingerprintRest = 1200 * time.Millisecond
	// fingerprintSure is the confidence at which no other driver is asked.
	fingerprintSure = 0.9
	// fingerprintAtOnce is how many devices are asked at the same time. One
	// device is only ever asked one thing at a time.
	fingerprintAtOnce = 4
)

// fingerprintCandidate is a driver that can recognise a device.
type fingerprintCandidate struct {
	entry drivers.CatalogEntry
	path  string
	unit  int
}

// fingerprintCandidates lists the drivers that speak protocol, say they can
// recognise a device, and name port as one of theirs. The others cannot
// answer, and asking them cost the device a read each: a Huawei dongle on
// 6607 is no SolarEdge, and port 1502 is no Huawei. A Modbus driver is asked
// on each Unit ID it names, or on the one it would be set up with, and comes
// once for each: an SMA is on 3 from the factory and on 1 where an installer
// put it there. Those on the usual Unit ID come first.
func (s *Server) fingerprintCandidates(protocol string, port int) []fingerprintCandidate {
	dir := s.deps.DriverDir
	if dir == "" {
		dir = filepath.Join(filepath.Dir(s.deps.ConfigPath), "drivers")
	}
	entries, err := drivers.LoadCatalogMulti(s.deps.UserDriverDir, s.managedDriverDir(), dir)
	if err != nil {
		return nil
	}
	var out []fingerprintCandidate
	for _, e := range entries {
		if !hasProtocol(e.Protocols, protocol) {
			continue
		}
		// The file the catalog listed: the owner's own, then the signed
		// channel's, then the copy bundled with this release. Probing the
		// bundled copy of a driver the channel has replaced runs the old
		// file, and a fingerprint the channel shipped never runs.
		path := firstDriverFile(e.Filename, s.deps.UserDriverDir, s.managedDriverDir(), dir)
		if path == "" || !drivers.DeclaresFingerprint(path) {
			continue
		}
		units := []int{drivers.DefaultModbusUnitID}
		if strings.EqualFold(protocol, "modbus") {
			units = e.DiscoveryUnitIDs()
		}
		for _, unit := range units {
			out = append(out, fingerprintCandidate{entry: e, path: path, unit: unit})
		}
	}
	out = candidatesOnPort(out, protocol, port)
	sort.SliceStable(out, func(i, j int) bool { return out[i].unit == 1 && out[j].unit != 1 })
	return out
}

// candidatesOnPort keeps the drivers that name port for protocol; see
// drivers.CatalogEntry.DiscoveryPorts. A port that no driver names is asked
// of them all, as every port was before drivers could name theirs: a box
// may still hold an older file of the one driver whose device is there.
func candidatesOnPort(all []fingerprintCandidate, protocol string, port int) []fingerprintCandidate {
	var named []fingerprintCandidate
	for _, c := range all {
		ports := c.entry.DiscoveryPorts(protocol)
		if ports == nil || slices.Contains(ports, port) {
			named = append(named, c)
		}
	}
	if len(named) == 0 {
		return all
	}
	return named
}

// sweepFingerprintContext asks the drivers that speak protocol, one after
// another, whether host:port is theirs, and returns each verdict. It ends at
// the first that is sure. A driver the device would not take a connection
// for is asked once more after the others, when the device has rested.
func (s *Server) sweepFingerprintContext(ctx context.Context, protocol, host string, port int) []drivers.Fingerprint {
	deadline := time.Now().Add(fingerprintBudget)
	link := &fingerprintLink{factory: s.deps.DriverModbusFactory, host: host, port: port}
	defer link.close()
	var tried []drivers.Fingerprint
	// recognised holds the drivers that have said yes. One that knows the
	// device on one Unit ID is not asked on its next.
	recognised := map[string]bool{}
	ask := s.fingerprintCandidates(protocol, port)
	for round := 0; round < 2 && len(ask) > 0; round++ {
		var again []fingerprintCandidate
		for _, c := range ask {
			if ctx.Err() != nil || time.Now().After(deadline) {
				return tried
			}
			if recognised[c.entry.Filename] {
				continue
			}
			fp := s.fingerprintOne(ctx, c, protocol, host, port, link)
			if protocol == "modbus" && fp.Match == drivers.MatchUnknown && link.refused() {
				again = append(again, c)
				continue
			}
			fp.Driver, fp.Name = c.entry.Filename, c.entry.Name
			if protocol == "modbus" {
				fp.UnitID = c.unit
			}
			tried = append(tried, fp)
			if fp.Match == drivers.MatchYes {
				recognised[c.entry.Filename] = true
				if fp.Confidence >= fingerprintSure {
					return tried
				}
			}
		}
		ask = again
	}
	return tried
}

// deviceIsTheDrivers asks the device at a driver's Modbus address whether it
// is one the driver is for. False also when the driver cannot tell.
func (s *Server) deviceIsTheDrivers(ctx context.Context, d config.Driver) bool {
	mb := d.EffectiveModbus()
	if mb == nil || s.deps.DriverModbusFactory == nil || !drivers.DeclaresFingerprint(d.Lua) {
		return false
	}
	link := &fingerprintLink{factory: s.deps.DriverModbusFactory, host: mb.Host, port: mb.Port}
	defer link.close()
	fp := s.fingerprintOne(ctx, fingerprintCandidate{path: d.Lua, unit: mb.UnitID}, "modbus", mb.Host, mb.Port, link)
	return fp.Match == drivers.MatchYes
}

// fingerprintLink is the one Modbus connection a device's sweep uses. The
// drivers share it, each on its own Unit ID. One that failed is closed, and
// the device rests before the next: a fresh connection also starts without
// the wait the last one's failures had earned.
//
// What the device answers is kept for the sweep. Several drivers begin with
// the same registers, as the SunSpec ones do with the common block, and a
// slow logger answered each of them again. The next driver that asks for
// registers the device has answered on that Unit ID gets the answer it gave.
type fingerprintLink struct {
	factory func(string, *config.ModbusConfig) (drivers.ModbusCap, error)
	host    string
	port    int
	held    drivers.ModbusCap
	// failed is the last driver's link failure, nil while the device answers.
	failed error
	// answers is what the device has said in this sweep.
	answers map[registerSpace]*deviceAnswers
}

// registerSpace is one Unit ID's registers of one kind, holding or input.
// A device may answer the two kinds differently, and each Unit ID is a
// device of its own.
type registerSpace struct {
	unit int
	kind int32
}

// deviceAnswers is what a device has said about one space of registers.
// Silence is not among it: a read the device did not answer says nothing
// certain about the registers, and the next driver asks again.
type deviceAnswers struct {
	// read holds the registers the device gave, by the read's first address.
	read []registersRead
	// refused holds the reads it answered with a Modbus exception.
	refused map[registerRange]error
}

type registersRead struct {
	addr uint16
	regs []uint16
}

type registerRange struct{ addr, count uint16 }

// recall is the device's earlier answer for count registers at addr. Any
// part of what it gave serves; a refusal holds for that same read only. A
// read of no registers is no part of anything, and is the device's to refuse.
func (a *deviceAnswers) recall(addr, count uint16) ([]uint16, error, bool) {
	for _, r := range a.read {
		from := int(addr) - int(r.addr)
		if count > 0 && from >= 0 && from+int(count) <= len(r.regs) {
			return slices.Clone(r.regs[from : from+int(count)]), nil, true
		}
	}
	if err, ok := a.refused[registerRange{addr, count}]; ok {
		return nil, err, true
	}
	return nil, nil, false
}

func (l *fingerprintLink) answersFor(unit int, kind int32) *deviceAnswers {
	space := registerSpace{unit: unit, kind: kind}
	if l.answers == nil {
		l.answers = map[registerSpace]*deviceAnswers{}
	}
	if l.answers[space] == nil {
		l.answers[space] = &deviceAnswers{refused: map[registerRange]error{}}
	}
	return l.answers[space]
}

// forget drops what a Unit ID has said: a write may have changed it.
func (l *fingerprintLink) forget(unit int) {
	for space := range l.answers {
		if space.unit == unit {
			delete(l.answers, space)
		}
	}
}

func (l *fingerprintLink) config(unit int) *config.ModbusConfig {
	return &config.ModbusConfig{Host: l.host, Port: l.port, UnitID: unit, TimeoutS: fingerprintTimeoutS}
}

// open is a handle for one driver on the held connection.
func (l *fingerprintLink) open(ctx context.Context, unit int) (drivers.ModbusCap, error) {
	if l.failed != nil {
		l.close()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(fingerprintRest):
		}
	}
	l.failed = nil
	if l.held == nil {
		held, err := l.factory("__fingerprint", l.config(unit))
		if err != nil {
			l.failed = err
			return nil, err
		}
		l.held = held
	}
	handle, err := l.factory("__fingerprint", l.config(unit))
	if err != nil {
		l.failed = err
		return nil, err
	}
	return &fingerprintReads{ModbusCap: handle, link: l, unit: unit}, nil
}

func (l *fingerprintLink) close() {
	if l.held != nil {
		_ = l.held.Close()
		l.held = nil
	}
}

// refused says the last driver never got through: the device took no
// connection. One that took it and stayed silent has had its chance.
func (l *fingerprintLink) refused() bool {
	var dial *net.OpError
	return errors.Is(l.failed, drivers.ErrModbusBackoff) || errors.As(l.failed, &dial) && dial.Op == "dial"
}

// fingerprintReads is one driver's reads on the link, on its Unit ID. It
// answers from what the device has said in this sweep, keeps what it says
// now, and notes on the link what a read ran into.
type fingerprintReads struct {
	drivers.ModbusCap
	link *fingerprintLink
	unit int
}

func (r *fingerprintReads) Read(addr, count uint16, kind int32) ([]uint16, error) {
	said := r.link.answersFor(r.unit, kind)
	if regs, err, ok := said.recall(addr, count); ok {
		return regs, err
	}
	regs, err := r.ModbusCap.Read(addr, count, kind)
	var op *net.OpError
	switch {
	case err == nil:
		said.read = append(said.read, registersRead{addr: addr, regs: slices.Clone(regs)})
	case errors.Is(err, drivers.ErrModbusTransport) || errors.Is(err, drivers.ErrModbusBackoff) || errors.As(err, &op):
		r.link.failed = err
	default:
		// The device answered, with an exception: it has no such registers,
		// and says the same to the next driver.
		said.refused[registerRange{addr, count}] = err
	}
	return regs, err
}

// A fingerprint has no reason to write. Should one, what the device said
// before on this Unit ID is no longer what it would say.
func (r *fingerprintReads) WriteSingle(addr, value uint16) error {
	r.link.forget(r.unit)
	return r.ModbusCap.WriteSingle(addr, value)
}

func (r *fingerprintReads) WriteMulti(addr uint16, values []uint16) error {
	r.link.forget(r.unit)
	return r.ModbusCap.WriteMulti(addr, values)
}

// matchesOf filters a sweep down to confirmed matches, best confidence
// first (name as a stable tiebreak).
func matchesOf(tried []drivers.Fingerprint) []drivers.Fingerprint {
	matches := make([]drivers.Fingerprint, 0, len(tried))
	for _, fp := range tried {
		if fp.Match == drivers.MatchYes {
			matches = append(matches, fp)
		}
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].Confidence != matches[j].Confidence {
			return matches[i].Confidence > matches[j].Confidence
		}
		return matches[i].Name < matches[j].Name
	})
	return matches
}

// fingerprintOne wires the protocol-appropriate capability into a probe
// HostEnv for one candidate driver and runs its driver_fingerprint. A
// capability/connection error becomes an unknown verdict carrying the error
// (e.g. host unreachable).
func (s *Server) fingerprintOne(ctx context.Context, c fingerprintCandidate, protocol, host string, port int, link *fingerprintLink) drivers.Fingerprint {
	target := drivers.FingerprintTarget{Host: host, Port: port, Protocol: protocol}
	switch protocol {
	case "modbus":
		cap, err := link.open(ctx, c.unit)
		if err != nil {
			return drivers.Fingerprint{Match: drivers.MatchUnknown, Err: err.Error()}
		}
		defer cap.Close()
		env := drivers.NewHostEnv("__fingerprint", telemetry.NewStore()).WithModbus(cap)
		env.SetEndpoint(fingerprintEndpoint("modbus", host, port))
		fp, _ := drivers.RunFingerprint(c.path, env, target)
		return fp
	case "http":
		// HTTP is a built-in host capability (no factory). Scope the
		// allowlist to exactly the scanned host so a fingerprint can't be
		// tricked into probing some other address via a crafted base_url.
		allowedEndpoint := net.JoinHostPort(host, strconv.Itoa(port))
		env := drivers.NewHostEnv("__fingerprint", telemetry.NewStore()).
			WithHTTP().WithHTTPAllowedHosts([]string{allowedEndpoint})
		env.SetEndpoint(fingerprintEndpoint("http", host, port))
		fp, _ := drivers.RunFingerprint(c.path, env, target)
		return fp
	default:
		return drivers.Fingerprint{Match: drivers.MatchUnknown, Err: "unsupported protocol: " + protocol}
	}
}

func fingerprintEndpoint(scheme, host string, port int) string {
	return scheme + "://" + net.JoinHostPort(host, strconv.Itoa(port))
}

// scannedDevice augments a discovered open port with fingerprint matches.
// scanner.FoundDevice is embedded so the default (no-fingerprint)
// /api/scan response stays byte-for-byte unchanged — Matches is omitted
// when empty.
type scannedDevice struct {
	scanner.FoundDevice
	Matches []drivers.Fingerprint `json:"matches,omitempty"`
}

// enrichScanWithFingerprints fingerprints every fingerprintable device in
// a scan result (Modbus and HTTP), attaching the confirmed matches. Devices
// on protocols we can't fingerprint — and Modbus devices when no Modbus
// factory is wired — pass through untouched. This is what turns "port 502
// is open on 10.0.0.7" into "that's a SolarEdge".
func (s *Server) enrichScanWithFingerprints(devices []scanner.FoundDevice) []scannedDevice {
	return s.enrichScanWithFingerprintsContext(context.Background(), devices)
}

// enrichScanWithFingerprintsContext asks several devices at a time, and one
// device's ports one after another: two ports are often one small computer.
// A look that is stopped keeps every device it found, with what it knows.
func (s *Server) enrichScanWithFingerprintsContext(ctx context.Context, devices []scanner.FoundDevice) []scannedDevice {
	out := make([]scannedDevice, len(devices))
	byHost := map[string][]int{}
	var hosts []string
	for i, d := range devices {
		out[i] = scannedDevice{FoundDevice: d}
		if byHost[d.IP] == nil {
			hosts = append(hosts, d.IP)
		}
		byHost[d.IP] = append(byHost[d.IP], i)
	}
	slots := make(chan struct{}, fingerprintAtOnce)
	var wg sync.WaitGroup
	for _, host := range hosts {
		wg.Add(1)
		slots <- struct{}{}
		go func(ports []int) {
			defer func() { <-slots; wg.Done() }()
			for _, i := range ports {
				d := devices[i]
				if d.Protocol == "http" || d.Protocol == "modbus" && s.deps.DriverModbusFactory != nil {
					out[i].Matches = matchesOf(s.sweepFingerprintContext(ctx, d.Protocol, d.IP, d.Port))
				}
			}
		}(byHost[host])
	}
	wg.Wait()
	return out
}

func hasProtocol(protocols []string, want string) bool {
	for _, p := range protocols {
		if strings.EqualFold(p, want) {
			return true
		}
	}
	return false
}
