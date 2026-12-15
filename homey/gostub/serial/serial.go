// Package serial is a compile-only stand-in for github.com/goburrow/serial
// v0.1.0 in the Homey wasm build (see go.mod). A Homey app has no local
// serial port to lend, so Open always fails and a driver granted serial
// does not start.
package serial

import (
	"errors"
	"io"
	"time"
)

var (
	// ErrTimeout mirrors the real package's sentinel.
	ErrTimeout = errors.New("serial: timeout")
	// ErrUnsupported is what Open returns.
	ErrUnsupported = errors.New("serial: not available in this build (wasm)")
)

// Config mirrors the real package's Config.
type Config struct {
	Address  string
	BaudRate int
	DataBits int
	StopBits int
	Parity   string
	Timeout  time.Duration
	RS485    RS485Config
}

// RS485Config mirrors the real package's RS485Config.
type RS485Config struct {
	Enabled            bool
	DelayRtsBeforeSend time.Duration
	DelayRtsAfterSend  time.Duration
	RtsHighDuringSend  bool
	RtsHighAfterSend   bool
	RxDuringTx         bool
}

// Port mirrors the real package's Port.
type Port interface {
	io.ReadWriteCloser
	Open(*Config) error
}

// Open always fails in this build.
func Open(*Config) (Port, error) { return nil, ErrUnsupported }
