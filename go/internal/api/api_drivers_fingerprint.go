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
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/scanner"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// fingerprintBudget caps the whole sweep so an unreachable host doesn't
// hang the request through every candidate's dial timeout. Checked between
// candidates (a single in-flight Modbus read can't be cancelled mid-call).
const fingerprintBudget = 20 * time.Second

// sweepFingerprintContext runs every catalog driver that speaks `protocol`
// against host:port (unit id is only meaningful for Modbus) and returns
// each verdict. A whole-sweep budget bounds how long an unreachable host
// can stall the caller; candidates that don't fit are simply not probed.
func (s *Server) sweepFingerprintContext(ctx context.Context, protocol, host string, port, unit int) []drivers.Fingerprint {
	dir := s.deps.DriverDir
	if dir == "" {
		dir = filepath.Join(filepath.Dir(s.deps.ConfigPath), "drivers")
	}
	entries, err := drivers.LoadCatalogMulti(s.deps.UserDriverDir, s.managedDriverDir(), dir)
	if err != nil {
		return nil
	}
	deadline := time.Now().Add(fingerprintBudget)
	var tried []drivers.Fingerprint
	for _, e := range entries {
		if ctx.Err() != nil {
			break
		}
		if !hasProtocol(e.Protocols, protocol) {
			continue
		}
		if time.Now().After(deadline) {
			break // ran out of budget — stop probing further candidates
		}
		luaPath := resolveDriverPath(s.deps.UserDriverDir, dir, e.Filename)
		if luaPath == "" {
			continue
		}
		fp := s.fingerprintOne(luaPath, protocol, host, port, unit)
		fp.Driver = e.Filename
		fp.Name = e.Name
		tried = append(tried, fp)
	}
	return tried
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
// HostEnv for one candidate driver, runs its driver_fingerprint, and tears
// the connection down. A capability/connection error becomes an unknown
// verdict carrying the error (e.g. host unreachable).
func (s *Server) fingerprintOne(luaPath, protocol, host string, port, unit int) drivers.Fingerprint {
	target := drivers.FingerprintTarget{Host: host, Port: port, Protocol: protocol}
	switch protocol {
	case "modbus":
		mbCfg := &config.ModbusConfig{Host: host, Port: port, UnitID: unit}
		cap, err := s.deps.DriverModbusFactory("__fingerprint", mbCfg)
		if err != nil {
			return drivers.Fingerprint{Match: drivers.MatchUnknown, Err: err.Error()}
		}
		defer cap.Close()
		env := drivers.NewHostEnv("__fingerprint", telemetry.NewStore()).WithModbus(cap)
		env.SetEndpoint(fingerprintEndpoint("modbus", host, port))
		fp, _ := drivers.RunFingerprint(luaPath, env, target)
		return fp
	case "http":
		// HTTP is a built-in host capability (no factory). Scope the
		// allowlist to exactly the scanned host so a fingerprint can't be
		// tricked into probing some other address via a crafted base_url.
		allowedEndpoint := net.JoinHostPort(host, strconv.Itoa(port))
		env := drivers.NewHostEnv("__fingerprint", telemetry.NewStore()).
			WithHTTP().WithHTTPAllowedHosts([]string{allowedEndpoint})
		env.SetEndpoint(fingerprintEndpoint("http", host, port))
		fp, _ := drivers.RunFingerprint(luaPath, env, target)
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
// a scan result (Modbus on 502, HTTP on 80), attaching the confirmed
// matches. Devices on protocols we can't fingerprint — and Modbus devices
// when no Modbus factory is wired — pass through untouched. This is what
// turns "port 502 is open on 10.0.0.7" into "that's a SolarEdge".
func (s *Server) enrichScanWithFingerprints(devices []scanner.FoundDevice) []scannedDevice {
	return s.enrichScanWithFingerprintsContext(context.Background(), devices)
}

func (s *Server) enrichScanWithFingerprintsContext(ctx context.Context, devices []scanner.FoundDevice) []scannedDevice {
	out := make([]scannedDevice, len(devices))
	for i, d := range devices {
		if ctx.Err() != nil {
			return out[:i]
		}
		sd := scannedDevice{FoundDevice: d}
		switch {
		case d.Protocol == "modbus" && s.deps.DriverModbusFactory != nil:
			sd.Matches = matchesOf(s.sweepFingerprintContext(ctx, "modbus", d.IP, d.Port, 1))
		case d.Protocol == "http":
			sd.Matches = matchesOf(s.sweepFingerprintContext(ctx, "http", d.IP, d.Port, 1))
		}
		out[i] = sd
	}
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

// resolveDriverPath turns a catalog filename into an absolute path,
// honouring the same user-dir-first precedence as LoadCatalogMulti.
func resolveDriverPath(userDir, dir, filename string) string {
	for _, base := range []string{userDir, dir} {
		if base == "" {
			continue
		}
		p := filepath.Join(base, filename)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}
