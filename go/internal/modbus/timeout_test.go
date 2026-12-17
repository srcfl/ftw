package modbus

import (
	"encoding/binary"
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/drivers"
)

// slowSlave answers one register, delay after each request.
func slowSlave(t *testing.T, delay time.Duration) (string, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				for {
					req := make([]byte, 12)
					if _, err := io.ReadFull(conn, req); err != nil {
						return
					}
					time.Sleep(delay)
					res := make([]byte, 11)
					copy(res, req[:4])
					binary.BigEndian.PutUint16(res[4:], 5)
					res[6], res[7], res[8], res[10] = req[6], req[7], 2, 42
					if _, err := conn.Write(res); err != nil {
						return
					}
				}
			}()
		}
	}()
	host, p, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(p)
	return host, port
}

func TestADeviceSlowerThanItsTimeoutFailsAndALongerOneReadsIt(t *testing.T) {
	host, port := slowSlave(t, 300*time.Millisecond)
	short, err := DialDevice(host, port, 1, Options{Timeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := short.Read(0, 1, drivers.ModbusInput); err == nil {
		t.Fatal("an answer after the timeout was accepted")
	}
	short.Close()

	long, err := DialDevice(host, port, 1, Options{Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer long.Close()
	regs, err := long.Read(0, 1, drivers.ModbusInput)
	if err != nil || len(regs) != 1 || regs[0] != 42 {
		t.Fatalf("regs %v, err %v", regs, err)
	}
}

func TestTheTimeoutSurvivesAReconnect(t *testing.T) {
	host, port := slowSlave(t, 0)
	c, err := DialDevice(host, port, 1, Options{Timeout: 17 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.conn.mu.Lock()
	defer c.conn.mu.Unlock()
	if err := c.conn.reconnect(); err != nil {
		t.Fatal(err)
	}
	if c.conn.client.timeout != 17*time.Second {
		t.Fatalf("timeout after reconnect %v", c.conn.client.timeout)
	}
}

func TestSharedHandlesKeepTheLongestTimeout(t *testing.T) {
	host, port := slowSlave(t, 0)
	a, err := DialWithOptions(host, port, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if a.conn.client.timeout != modbusRequestTimeout {
		t.Fatalf("default timeout %v", a.conn.client.timeout)
	}
	b, err := DialDevice(host, port, 2, Options{Timeout: 12 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	c, err := DialWithOptions(host, port, 3, false)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if a.conn.requestTimeout != 12*time.Second || a.conn.client.timeout != 12*time.Second {
		t.Fatalf("shared timeout %v / %v", a.conn.requestTimeout, a.conn.client.timeout)
	}
}
