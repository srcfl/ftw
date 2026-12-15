//go:build js && wasm

package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"sync"
	"syscall/js"
	"time"

	"github.com/srcfl/ftw/go/internal/mdnsresolve"
)

// The host puts an object at globalThis.ftwHost before go.run(). Besides the
// socket calls in hostnet_js.go it carries:
//
//	rootCertificates: string[]  PEM roots for TLS (Node's tls.rootCertificates)
//	ready(api)                  called once, with the API below
//	exited(reason)              called when the core stops for good
//
// The API, every call returning a Promise (a Go function called from JS must
// not block the event loop, and these wait on files, sockets and drivers):
//
//	start(optionsJSON) → Promise<void>      Options in core.go
//	status()           → Promise<string>    Status JSON
//	setMode(mode)      → Promise<void>
//	stop()             → Promise<void>      defaults to every driver, then exit
func main() {
	host := js.Global().Get("ftwHost")
	if host.Type() != js.TypeObject {
		slog.Error("ftw-homey: globalThis.ftwHost is missing; nothing to run on")
		os.Exit(2)
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))
	installRoots(host.Get("rootCertificates"))
	mdnsresolve.SetHostDialer(newHostDialer(host))

	b := &bridge{exit: make(chan string, 1)}
	api := js.Global().Get("Object").New()
	api.Set("version", Version)
	api.Set("start", b.async(func(args []js.Value) (any, error) {
		if len(args) < 1 || args[0].Type() != js.TypeString {
			return nil, errors.New("start(optionsJSON) needs a string")
		}
		var opts Options
		if err := json.Unmarshal([]byte(args[0].String()), &opts); err != nil {
			return nil, err
		}
		return nil, b.start(opts)
	}))
	api.Set("status", b.async(func([]js.Value) (any, error) {
		core := b.current()
		if core == nil {
			return nil, errors.New("not started")
		}
		out, err := json.Marshal(core.Status())
		return string(out), err
	}))
	api.Set("setMode", b.async(func(args []js.Value) (any, error) {
		core := b.current()
		if core == nil {
			return nil, errors.New("not started")
		}
		if len(args) < 1 || args[0].Type() != js.TypeString {
			return nil, errors.New("setMode(mode) needs a string")
		}
		return nil, core.SetMode(args[0].String())
	}))
	api.Set("stop", b.async(func([]js.Value) (any, error) {
		if core := b.current(); core != nil {
			core.Stop()
		}
		b.exit <- "stopped"
		return nil, nil
	}))
	host.Call("ready", api)

	reason := <-b.exit
	// End from a timer, never inside the JS call that sent the exit. Go runs
	// every runnable goroutine before it hands a call back to JS, so a stop()
	// that needs no I/O (no device answers) would end the program inside
	// new Promise(executor), and wasm_exec.js then reads the instance it has
	// just deleted.
	time.Sleep(time.Millisecond)
	if fn := host.Get("exited"); fn.Type() == js.TypeFunction {
		fn.Invoke(reason)
	}
}

// installRoots gives crypto/x509 Node's CA store, used when the host's file
// system has no system roots for Go to read.
func installRoots(pems js.Value) {
	if pems.Type() != js.TypeObject {
		return
	}
	pool := x509.NewCertPool()
	n := 0
	for i := 0; i < pems.Length(); i++ {
		if pool.AppendCertsFromPEM([]byte(pems.Index(i).String())) {
			n++
		}
	}
	if n > 0 {
		x509.SetFallbackRoots(pool)
	}
}

type bridge struct {
	mu   sync.Mutex
	core *Core
	exit chan string
}

func (b *bridge) current() *Core {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.core
}

func (b *bridge) start(opts Options) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.core != nil {
		return errors.New("already started")
	}
	core, err := NewCore(opts)
	if err != nil {
		return err
	}
	core.Start(context.Background())
	b.core = core
	return nil
}

// async wraps fn as a JS function that returns a Promise and runs fn on its
// own goroutine.
func (b *bridge) async(fn func(args []js.Value) (any, error)) js.Func {
	return js.FuncOf(func(_ js.Value, args []js.Value) any {
		args = append([]js.Value(nil), args...)
		var executor js.Func
		executor = js.FuncOf(func(_ js.Value, pa []js.Value) any {
			resolve, reject := pa[0], pa[1]
			go func() {
				defer executor.Release()
				v, err := fn(args)
				if err != nil {
					reject.Invoke(js.Global().Get("Error").New(err.Error()))
					return
				}
				resolve.Invoke(v)
			}()
			return nil
		})
		return js.Global().Get("Promise").New(executor)
	})
}
