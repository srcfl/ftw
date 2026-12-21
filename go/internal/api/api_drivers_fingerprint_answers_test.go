package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/scanner"
)

// askedDevice is a Modbus device that keeps count of what it is asked. It
// has holding registers on its Unit ID, 1 unless unit says otherwise, and
// answers every other read with an exception, or with silence for the
// addresses in silent.
type askedDevice struct {
	mu      sync.Mutex
	unit    int
	holding map[uint16]uint16
	silent  map[uint16]bool
	asked   []string
	wrote   int
}

func (d *askedDevice) own() int {
	if d.unit == 0 {
		return 1
	}
	return d.unit
}

var (
	errIllegalAddress = errors.New("modbus exception 2: illegal data address")
	errNoRegisters    = errors.New("modbus read count must be > 0")
)

func (d *askedDevice) factory(_ string, c *config.ModbusConfig) (drivers.ModbusCap, error) {
	return &askedUnit{device: d, unit: c.UnitID}, nil
}

// times is how often the device was asked for count registers at addr.
func (d *askedDevice) times(unit int, kind string, addr, count uint16) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, a := range d.asked {
		if a == fmt.Sprintf("%d %s %d+%d", unit, kind, addr, count) {
			n++
		}
	}
	return n
}

type askedUnit struct {
	device *askedDevice
	unit   int
}

func (u *askedUnit) Read(addr, count uint16, kind int32) ([]uint16, error) {
	d := u.device
	d.mu.Lock()
	defer d.mu.Unlock()
	name := "holding"
	if kind == drivers.ModbusInput {
		name = "input"
	}
	d.asked = append(d.asked, fmt.Sprintf("%d %s %d+%d", u.unit, name, addr, count))
	if d.silent[addr] {
		return nil, fmt.Errorf("%w: i/o timeout", drivers.ErrModbusTransport)
	}
	if u.unit != d.own() || kind != drivers.ModbusHolding {
		return nil, errIllegalAddress
	}
	if count == 0 {
		return nil, errNoRegisters
	}
	regs := make([]uint16, count)
	for i := range regs {
		v, ok := d.holding[addr+uint16(i)]
		if !ok {
			return nil, errIllegalAddress
		}
		regs[i] = v
	}
	return regs, nil
}

func (u *askedUnit) WriteSingle(uint16, uint16) error {
	u.device.mu.Lock()
	defer u.device.mu.Unlock()
	u.device.wrote++
	return nil
}
func (u *askedUnit) WriteMulti(uint16, []uint16) error { return u.WriteSingle(0, 0) }
func (u *askedUnit) Close() error                      { return nil }

// registers numbers count registers from addr: each holds its own address.
func registers(addr, count uint16) map[uint16]uint16 {
	out := map[uint16]uint16{}
	for i := uint16(0); i < count; i++ {
		out[addr+i] = addr + i
	}
	return out
}

func openOn(t *testing.T, link *fingerprintLink, unit int) drivers.ModbusCap {
	t.Helper()
	handle, err := link.open(context.Background(), unit)
	if err != nil {
		t.Fatalf("open on Unit ID %d: %v", unit, err)
	}
	return handle
}

// What a device has answered one driver is the answer for the next that
// asks the same. Three SunSpec drivers each read the common block, and a
// slow logger answered it three times.
func TestTheLinkAsksADeviceOnceForWhatItAnswered(t *testing.T) {
	device := &askedDevice{holding: registers(40000, 70)}
	link := &fingerprintLink{factory: device.factory, host: "192.168.1.40", port: 502}
	for driver := 0; driver < 3; driver++ {
		handle := openOn(t, link, 1)
		mark, err := handle.Read(40000, 2, drivers.ModbusHolding)
		if err != nil || !slices.Equal(mark, []uint16{40000, 40001}) {
			t.Fatalf("driver %d read %v, %v", driver, mark, err)
		}
		maker, err := handle.Read(40004, 16, drivers.ModbusHolding)
		if err != nil || len(maker) != 16 || maker[0] != 40004 || maker[15] != 40019 {
			t.Fatalf("driver %d read %v, %v", driver, maker, err)
		}
		handle.Close()
	}
	if n := device.times(1, "holding", 40000, 2); n != 1 {
		t.Errorf("the device was asked for 40000 %d times, want once", n)
	}
	if n := device.times(1, "holding", 40004, 16); n != 1 {
		t.Errorf("the device was asked for 40004 %d times, want once", n)
	}
}

// Any part of what the device gave serves a later read: one driver reads a
// whole block, the next a field of it.
func TestTheLinkAnswersAPartOfWhatTheDeviceGave(t *testing.T) {
	device := &askedDevice{holding: registers(40000, 70)}
	link := &fingerprintLink{factory: device.factory}
	first := openOn(t, link, 1)
	if _, err := first.Read(40000, 70, drivers.ModbusHolding); err != nil {
		t.Fatal(err)
	}
	next := openOn(t, link, 1)
	serial, err := next.Read(40052, 16, drivers.ModbusHolding)
	if err != nil || len(serial) != 16 || serial[0] != 40052 || serial[15] != 40067 {
		t.Fatalf("read %v, %v, want registers 40052 to 40067", serial, err)
	}
	last, err := next.Read(40069, 1, drivers.ModbusHolding)
	if err != nil || !slices.Equal(last, []uint16{40069}) {
		t.Fatalf("read %v, %v, want the block's last register", last, err)
	}
	if len(device.asked) != 1 {
		t.Fatalf("the device was asked %v, want the one read of the block", device.asked)
	}

	// One register past what it gave is not known, and is asked for.
	if _, err := next.Read(40069, 2, drivers.ModbusHolding); !errors.Is(err, errIllegalAddress) {
		t.Fatalf("a read past the block gave %v, want the device's own answer", err)
	}
	if n := device.times(1, "holding", 40069, 2); n != 1 {
		t.Fatalf("a read past the block was asked for %d times, want once", n)
	}

	// A read of no registers is not answered out of what the device gave.
	if _, err := next.Read(40052, 0, drivers.ModbusHolding); !errors.Is(err, errNoRegisters) {
		t.Fatalf("a read of no registers gave %v, want the device's own refusal", err)
	}

	// A driver may change what it was handed. The next gets the device's.
	serial[0] = 7
	again, _ := openOn(t, link, 1).Read(40052, 16, drivers.ModbusHolding)
	if again[0] != 40052 {
		t.Fatalf("a later driver read %d, want what the device gave", again[0])
	}
}

// An exception is an answer too: the device has no such registers, and says
// so to one driver for them all.
func TestTheLinkKeepsARefusalForTheSameRead(t *testing.T) {
	device := &askedDevice{holding: registers(30000, 15)}
	link := &fingerprintLink{factory: device.factory}
	for driver := 0; driver < 3; driver++ {
		if _, err := openOn(t, link, 1).Read(40000, 2, drivers.ModbusHolding); !errors.Is(err, errIllegalAddress) {
			t.Fatalf("driver %d got %v, want the device's exception", driver, err)
		}
	}
	if n := device.times(1, "holding", 40000, 2); n != 1 {
		t.Errorf("the device was asked %d times for what it refused, want once", n)
	}
	// A refusal holds for that read alone: other registers there may answer.
	if _, err := openOn(t, link, 1).Read(40000, 1, drivers.ModbusHolding); !errors.Is(err, errIllegalAddress) {
		t.Fatal(err)
	}
	if n := device.times(1, "holding", 40000, 1); n != 1 {
		t.Errorf("another read of the same address was asked for %d times, want once", n)
	}
}

// Each Unit ID is a device of its own, and holding and input registers are
// two things a device may answer differently.
func TestTheLinkKeepsUnitsAndKindsApart(t *testing.T) {
	device := &askedDevice{holding: registers(40000, 2)}
	link := &fingerprintLink{factory: device.factory}
	if _, err := openOn(t, link, 1).Read(40000, 2, drivers.ModbusHolding); err != nil {
		t.Fatal(err)
	}
	if _, err := openOn(t, link, 3).Read(40000, 2, drivers.ModbusHolding); !errors.Is(err, errIllegalAddress) {
		t.Fatalf("Unit ID 3 got %v, want its own answer", err)
	}
	if _, err := openOn(t, link, 1).Read(40000, 2, drivers.ModbusInput); !errors.Is(err, errIllegalAddress) {
		t.Fatalf("the input registers got %v, want their own answer", err)
	}
	for _, want := range []string{"1 holding 40000+2", "3 holding 40000+2", "1 input 40000+2"} {
		if !slices.Contains(device.asked, want) {
			t.Errorf("the device was not asked %q: %v", want, device.asked)
		}
	}
}

// Silence is no answer. A read the device did not answer is asked again by
// the next driver: one lost answer must not cost every driver its try.
func TestTheLinkAsksAgainWhereTheDeviceSaidNothing(t *testing.T) {
	device := &askedDevice{holding: registers(40000, 2), silent: map[uint16]bool{40000: true}}
	link := &fingerprintLink{factory: device.factory}
	if _, err := openOn(t, link, 1).Read(40000, 2, drivers.ModbusHolding); !errors.Is(err, drivers.ErrModbusTransport) {
		t.Fatalf("got %v, want the link's failure", err)
	}
	if link.failed == nil {
		t.Fatal("the link did not note that the device said nothing")
	}
	device.silent = nil
	// The link rests before it is opened again, as after any failure.
	got, err := openOn(t, link, 1).Read(40000, 2, drivers.ModbusHolding)
	if err != nil || !slices.Equal(got, []uint16{40000, 40001}) {
		t.Fatalf("the next driver read %v, %v, want the device's answer", got, err)
	}
	if n := device.times(1, "holding", 40000, 2); n != 2 {
		t.Fatalf("the device was asked %d times, want twice", n)
	}
}

// A fingerprint has no reason to write. Should one, what its Unit ID said
// before may no longer hold, and is asked for again.
func TestAWriteForgetsWhatItsUnitSaid(t *testing.T) {
	device := &askedDevice{holding: registers(40000, 2)}
	link := &fingerprintLink{factory: device.factory}
	handle := openOn(t, link, 1)
	handle.Read(40000, 2, drivers.ModbusHolding)
	if err := handle.WriteSingle(40000, 1); err != nil {
		t.Fatal(err)
	}
	handle.Read(40000, 2, drivers.ModbusHolding)
	if n := device.times(1, "holding", 40000, 2); n != 2 || device.wrote != 1 {
		t.Fatalf("asked %d times with %d write, want a second read after the write", n, device.wrote)
	}
}

// The look itself, with three drivers that read the SunSpec common block as
// the catalog's do: the device answers it once.
func TestALookReadsTheSunSpecCommonBlockOnce(t *testing.T) {
	dir := t.TempDir()
	sunspec := func(maker string) string {
		return `function driver_fingerprint()
  local ok, mark = pcall(host.modbus_read, 40000, 2, "holding")
  if not ok or mark == nil then return nil end
  if mark[1] ~= 0x5375 or mark[2] ~= 0x6E53 then return false end
  local mok, name = pcall(host.modbus_read, 40004, 16, "holding")
  if not mok or name == nil then return nil end
  if name[1] ~= ` + maker + ` then return false end
  local sok, serial = pcall(host.modbus_read, 40052, 16, "holding")
  if not sok or serial == nil then return nil end
  return true, { confidence = 0.95 }
end`
	}
	for name, maker := range map[string]string{"a_fronius.lua": "0x4672", "b_pixii.lua": "0x5069", "c_solaredge_pv.lua": "0x536F"} {
		src := "DRIVER = {\n  id = \"" + name + "\",\n  name = \"" + name + "\",\n  protocols = { \"modbus\" },\n}\n" + sunspec(maker) + "\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	holding := registers(40000, 70)
	holding[40000], holding[40001] = 0x5375, 0x6E53 // "SunS"
	holding[40004] = 0x536F                         // "So", of SolarEdge
	device := &askedDevice{holding: holding}
	srv := New(&Deps{DriverDir: dir, DriverModbusFactory: device.factory})
	out := srv.enrichScanWithFingerprints([]scanner.FoundDevice{{IP: "192.168.1.40", Port: 502, Protocol: "modbus"}})
	if len(out[0].Matches) != 1 || out[0].Matches[0].Driver != "c_solaredge_pv.lua" {
		t.Fatalf("matches = %+v, want the third driver", out[0].Matches)
	}
	for _, read := range [][2]uint16{{40000, 2}, {40004, 16}, {40052, 16}} {
		if n := device.times(1, "holding", read[0], read[1]); n != 1 {
			t.Errorf("the device was asked for %d registers at %d %d times, want once: %v", read[1], read[0], n, device.asked)
		}
	}
}
