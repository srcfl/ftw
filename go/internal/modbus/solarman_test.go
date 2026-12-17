package modbus

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/drivers"
)

const testLogger uint32 = 1234567890

// testSolarmanLogger answers each request with what reply makes of it: whole
// frames, sent one after the other.
func testSolarmanLogger(t *testing.T, reply func(request []byte) [][]byte) (host string, port int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				for {
					header := make([]byte, solarmanHeaderLen)
					if _, err := io.ReadFull(conn, header); err != nil {
						return
					}
					rest := make([]byte, int(header[1])|int(header[2])<<8+solarmanTrailerLen)
					if _, err := io.ReadFull(conn, rest); err != nil {
						return
					}
					for _, frame := range reply(append(header, rest...)) {
						_, _ = conn.Write(frame)
					}
				}
			}()
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	return "127.0.0.1", addr.Port
}

// solarmanAnswer is a logger's frame around rtu, which gets its checksum.
func solarmanAnswer(control uint16, sequence byte, serial uint32, rtu []byte, after ...byte) []byte {
	if len(rtu) > 2 {
		crc := crc16(rtu)
		rtu = append(bytes.Clone(rtu), byte(crc), byte(crc>>8))
	}
	payload := append(append(append([]byte{0x02, 0x01}, make([]byte, 12)...), rtu...), after...)
	frame := []byte{solarmanStart, byte(len(payload)), byte(len(payload) >> 8), byte(control), byte(control >> 8), sequence, 7,
		byte(serial), byte(serial >> 8), byte(serial >> 16), byte(serial >> 24)}
	frame = append(frame, payload...)
	return append(frame, solarmanChecksum(frame), solarmanEnd)
}

func dialSolarman(t *testing.T, reply func(request []byte) [][]byte) *Capability {
	t.Helper()
	host, port := testSolarmanLogger(t, reply)
	c, err := DialDevice(host, port, 1, Options{SolarmanSerial: testLogger, Timeout: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// The request byte for byte, as pysolarmanv5 makes it for the same logger,
// sequence number and registers.
func TestASolarmanRequest(t *testing.T) {
	got := hex.EncodeToString(solarmanFrame(testLogger, 0x2a, 1, []byte{3, 0, 0x3b, 0, 2}))
	want := "a5170010452a00d20296490200000000000000000000000000000103003b0002b5c60715"
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestReadThroughASolarmanLogger(t *testing.T) {
	registers := []byte{1, 3, 4, 0x12, 0x34, 0xab, 0xcd}
	for name, reply := range map[string]func([]byte) [][]byte{
		"the answer": func(q []byte) [][]byte {
			return [][]byte{solarmanAnswer(solarmanResponse, q[5], testLogger, registers)}
		},
		"two bytes of zero after the frame, as Deye's loggers send": func(q []byte) [][]byte {
			return [][]byte{solarmanAnswer(solarmanResponse, q[5], testLogger, registers, 0, 0)}
		},
		"a heartbeat and a late answer first": func(q []byte) [][]byte {
			return [][]byte{
				solarmanAnswer(0x4710, q[5], testLogger, []byte{0}),
				solarmanAnswer(solarmanResponse, q[5]-1, testLogger, []byte{1, 3, 4, 9, 9, 9, 9}),
				solarmanAnswer(solarmanResponse, q[5], testLogger, registers),
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := dialSolarman(t, reply)
			got, err := c.Read(59, 2, drivers.ModbusHolding)
			if err != nil || len(got) != 2 || got[0] != 0x1234 || got[1] != 0xabcd {
				t.Fatalf("got %x, %v", got, err)
			}
		})
	}
}

// What the inverter refuses is an answer; a silent inverter, another logger
// and a broken frame are a lost link, as for any Modbus device.
func TestASolarmanReadThatFails(t *testing.T) {
	for name, tc := range map[string]struct {
		reply     func([]byte) [][]byte
		transport bool
	}{
		"the register is refused": {func(q []byte) [][]byte {
			return [][]byte{solarmanAnswer(solarmanResponse, q[5], testLogger, []byte{1, 0x83, 2})}
		}, false},
		"the inverter sleeps": {func(q []byte) [][]byte {
			return [][]byte{solarmanAnswer(solarmanResponse, q[5], testLogger, []byte{5, 0})}
		}, true},
		"another logger": {func(q []byte) [][]byte {
			return [][]byte{solarmanAnswer(solarmanResponse, q[5], testLogger+1, []byte{1, 3, 4, 0, 1, 0, 2})}
		}, true},
		"a broken checksum": {func(q []byte) [][]byte {
			frame := solarmanAnswer(solarmanResponse, q[5], testLogger, []byte{1, 3, 4, 0, 1, 0, 2})
			frame[len(frame)-2]++
			return [][]byte{frame}
		}, true},
		"a frame cut short inside": {func(q []byte) [][]byte {
			return [][]byte{solarmanAnswer(solarmanResponse, q[5], testLogger, []byte{1, 3, 200, 0, 1})}
		}, true},
		"fewer registers than asked for": {func(q []byte) [][]byte {
			return [][]byte{solarmanAnswer(solarmanResponse, q[5], testLogger, []byte{1, 3, 2, 0, 1})}
		}, false},
		"no answer": {func([]byte) [][]byte { return nil }, true},
	} {
		t.Run(name, func(t *testing.T) {
			c := dialSolarman(t, tc.reply)
			got, err := c.Read(59, 2, drivers.ModbusHolding)
			if err == nil || got != nil {
				t.Fatalf("read %x", got)
			}
			if errors.Is(err, drivers.ErrModbusTransport) != tc.transport {
				t.Fatalf("transport failure %v, want %v: %v", !tc.transport, tc.transport, err)
			}
		})
	}
}

// Nothing but a read leaves the link, whoever asks.
func TestASolarmanLinkNeverWrites(t *testing.T) {
	var asked int
	c := dialSolarman(t, func([]byte) [][]byte { asked++; return nil })
	if !c.ReadOnly() {
		t.Error("the registry is not told that the link only reads")
	}
	if err := c.WriteSingle(40, 50); !errors.Is(err, errSolarmanReadOnly) {
		t.Errorf("write one: %v", err)
	}
	if err := c.WriteMulti(40, []uint16{1, 2}); !errors.Is(err, errSolarmanReadOnly) {
		t.Errorf("write several: %v", err)
	}
	if asked != 0 {
		t.Errorf("%d requests left the link", asked)
	}
}

func TestOneEndpointHasOneSolarmanSerial(t *testing.T) {
	host, port := testSolarmanLogger(t, func([]byte) [][]byte { return nil })
	first, err := DialDevice(host, port, 1, Options{SolarmanSerial: testLogger})
	if err != nil {
		t.Fatal(err)
	}
	if c, err := DialDevice(host, port, 1, Options{}); err == nil {
		_ = c.Close()
		t.Error("the endpoint was shared as plain Modbus TCP")
	}
	_ = first.Close()
	again, err := DialDevice(host, port, 1, Options{})
	if err != nil {
		t.Fatalf("the refused handle kept the endpoint: %v", err)
	}
	_ = again.Close()
}
