package api

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/modbus"
	"github.com/srcfl/ftw/go/internal/scanner"
)

// dataLogger is a Modbus TCP device with a real data logger's manners: it
// takes one connection at a time, rests after each, answers its own Unit ID
// alone, and may say nothing at all about a register it does not have.
type dataLogger struct {
	unit   byte
	rest   time.Duration
	delay  time.Duration
	silent bool
	// at holds the one register it has, and its value.
	at, value uint16

	addr  *net.TCPAddr
	busy  atomic.Bool
	taken atomic.Int32
}

func startDataLogger(t *testing.T, g *dataLogger) *dataLogger {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	g.addr = l.Addr().(*net.TCPAddr)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			if !g.busy.CompareAndSwap(false, true) {
				c.Close()
				continue
			}
			g.taken.Add(1)
			go func() {
				g.serve(c)
				c.Close()
				time.Sleep(g.rest)
				g.busy.Store(false)
			}()
		}
	}()
	return g
}

func (g *dataLogger) serve(c net.Conn) {
	head := make([]byte, 7)
	for {
		if _, err := io.ReadFull(c, head); err != nil {
			return
		}
		pdu := make([]byte, binary.BigEndian.Uint16(head[4:])-1)
		if _, err := io.ReadFull(c, pdu); err != nil {
			return
		}
		time.Sleep(g.delay)
		if head[6] != g.unit {
			continue
		}
		reply := []byte{pdu[0] | 0x80, 2}
		if binary.BigEndian.Uint16(pdu[1:]) == g.at {
			reply = binary.BigEndian.AppendUint16([]byte{pdu[0], 2}, g.value)
		} else if g.silent {
			continue
		}
		out := append([]byte{head[0], head[1], 0, 0, 0, byte(len(reply) + 1), head[6]}, reply...)
		if _, err := c.Write(out); err != nil {
			return
		}
	}
}

// look is what the box makes of the logger with the drivers in dir.
func (g *dataLogger) look(dir string) []drivers.Fingerprint {
	srv := New(&Deps{DriverDir: dir, DriverModbusFactory: func(_ string, c *config.ModbusConfig) (drivers.ModbusCap, error) {
		return modbus.DialDevice(c.Host, c.Port, c.UnitID, modbus.Options{Timeout: time.Duration(c.TimeoutS) * time.Second})
	}})
	out := srv.enrichScanWithFingerprints([]scanner.FoundDevice{{IP: "127.0.0.1", Port: g.addr.Port, Protocol: "modbus"}})
	return out[0].Matches
}

// claims is a fingerprint that takes a device whose register at reads 7.
func claims(at string) string {
	return `local ok, r = pcall(host.modbus_read, ` + at + `, 1, "holding")
if ok and r and r[1] == 7 then return true, { confidence = 0.9 } end
return nil`
}

func writeDriverOnUnit(t *testing.T, dir, filename, unit, body string) {
	t.Helper()
	src := "DRIVER = {\n  id = \"" + filename + "\",\n  name = \"" + filename + "\",\n  protocols = { \"modbus\" },\n" +
		"  connection_defaults = { port = 502, unit_id = " + unit + " },\n}\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, filename), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fingerprintHook(body string) string {
	return "function driver_fingerprint()\n" + body + "\nend"
}

// One connection serves every driver. A connection per driver, also for the
// drivers that recognise nothing, was refused by loggers that rest between
// two, and the driver that knew the device never reached it.
func TestSweepHoldsOneConnectionToADeviceThatRests(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, name := range []string{"a.lua", "b.lua", "c.lua"} {
		writeDriverOnUnit(t, dir, name, "1", "-- recognises nothing")
	}
	writeDriverOnUnit(t, dir, "m_other.lua", "1", fingerprintHook(claims("10")))
	writeDriverOnUnit(t, dir, "z_mine.lua", "1", fingerprintHook(claims("40")))
	g := startDataLogger(t, &dataLogger{unit: 1, rest: time.Second, at: 40, value: 7})
	if got := g.look(dir); len(got) != 1 || got[0].Driver != "z_mine.lua" {
		t.Fatalf("matches = %+v, want z_mine.lua", got)
	}
	if n := g.taken.Load(); n != 1 {
		t.Fatalf("the device was connected to %d times, want once", n)
	}
}

// A driver is asked on the Unit ID it would be set up with: an SMA is 3.
func TestSweepAsksOnTheDriversOwnUnitID(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeDriverOnUnit(t, dir, "sma_pv.lua", "3", fingerprintHook(claims("40")))
	g := startDataLogger(t, &dataLogger{unit: 3, at: 40, value: 7})
	if got := g.look(dir); len(got) != 1 || got[0].Driver != "sma_pv.lua" {
		t.Fatalf("matches = %+v, want sma_pv.lua on Unit ID 3", got)
	}
}

// A logger that says nothing about a register it does not have costs one
// driver its answer, not the next: the link is opened afresh after a rest.
func TestSweepReachesTheRightDriverPastASilentRegister(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeDriverOnUnit(t, dir, "a_other.lua", "1", fingerprintHook(claims("10")))
	writeDriverOnUnit(t, dir, "z_mine.lua", "1", fingerprintHook(claims("40")))
	g := startDataLogger(t, &dataLogger{unit: 1, rest: 500 * time.Millisecond, silent: true, at: 40, value: 7})
	if got := g.look(dir); len(got) != 1 || got[0].Driver != "z_mine.lua" {
		t.Fatalf("matches = %+v, want z_mine.lua", got)
	}
}

// A driver that is sure ends the asking.
func TestSweepEndsAtADriverThatIsSure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeDriverOnUnit(t, dir, "a_mine.lua", "1", fingerprintHook(claims("40")))
	writeDriverOnUnit(t, dir, "b_also.lua", "1", fingerprintHook(claims("40")))
	g := startDataLogger(t, &dataLogger{unit: 1, at: 40, value: 7})
	if got := g.look(dir); len(got) != 1 || got[0].Driver != "a_mine.lua" {
		t.Fatalf("matches = %+v, want a_mine.lua alone", got)
	}
}

// tryDriver is what POST /api/drivers/test answers for the driver at path.
func (g *dataLogger) tryDriver(t *testing.T, path string, wait time.Duration) driverProbeResp {
	t.Helper()
	// A test of a driver refuses loopback, so the device has a home address.
	srv := New(&Deps{DriverModbusFactory: func(_ string, c *config.ModbusConfig) (drivers.ModbusCap, error) {
		return modbus.DialDevice("127.0.0.1", c.Port, c.UnitID, modbus.Options{Timeout: time.Duration(c.TimeoutS) * time.Second})
	}})
	srv.probeWait = wait
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/drivers/test", nil)
	d := config.Driver{Name: "solis", Lua: path}
	d.Capabilities.Modbus = &config.ModbusConfig{Host: "192.168.1.50", Port: g.addr.Port, UnitID: int(g.unit)}
	srv.runDriverTest(w, r, d, nil)
	var resp driverProbeResp
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("%v: %s", err, w.Body.String())
	}
	return resp
}

// A slow logger's values do not fit in the test: a Solis in one home needs
// 13 s for a pass. It answered all along, so it is not said to be silent; it
// passes when it is the device the driver is for.
func TestDriverTestPassesASlowDeviceThatIsTheDrivers(t *testing.T) {
	t.Parallel()
	slowPoll := `
function driver_init() end
function driver_poll()
  for i = 1, 20 do pcall(host.modbus_read, 40, 1, "holding") end
  host.emit("pv", { w = -100 })
  return 5000
end
`
	dir := t.TempDir()
	writeDriverOnUnit(t, dir, "mine.lua", "1", slowPoll+fingerprintHook(claims("40")))
	writeDriverOnUnit(t, dir, "other.lua", "1", slowPoll+fingerprintHook(claims("10")))
	writeDriverOnUnit(t, dir, "cannot_tell.lua", "1", slowPoll)
	for _, c := range []struct {
		lua string
		ok  bool
	}{{"mine.lua", true}, {"other.lua", false}, {"cannot_tell.lua", false}} {
		t.Run(c.lua, func(t *testing.T) {
			t.Parallel()
			g := startDataLogger(t, &dataLogger{unit: 1, delay: 150 * time.Millisecond, at: 40, value: 7})
			got := g.tryDriver(t, filepath.Join(dir, c.lua), time.Second)
			if got.OK != c.ok || got.Slow != c.ok {
				t.Fatalf("ok = %v, slow = %v (%s), want %v", got.OK, got.Slow, got.Error, c.ok)
			}
			if !c.ok && got.Error == "" {
				t.Fatal("a device that did not pass has no reason")
			}
		})
	}
}
