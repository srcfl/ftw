//go:build !js

package main

// The native build runs the same core on the platform's own sockets, so it
// can be tried against the device simulators and compared with the wasm
// build in Node (homey/app/scripts/run-node.mjs).

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func main() {
	configPath := flag.String("config", "", "FTW config, YAML or JSON (site, fuse, batteries, drivers)")
	mode := flag.String("mode", "", "control mode: idle, self_consumption, peak_shaving or charge")
	every := flag.Duration("status-every", 5*time.Second, "print the status this often")
	runFor := flag.Duration("for", 0, "stop after this long (0: until interrupted)")
	baseDir := flag.String("base-dir", "", "resolve driver Lua paths here (default: the config's directory)")
	flag.Parse()
	if *configPath == "" {
		fmt.Fprintln(os.Stderr, "usage: ftw-homey -config path [-mode m] [-for d]")
		os.Exit(2)
	}
	data, err := os.ReadFile(*configPath)
	if err != nil {
		slog.Error("read config", "err", err)
		os.Exit(1)
	}
	base := *baseDir
	if base == "" {
		abs, _ := filepath.Abs(*configPath)
		base = filepath.Dir(abs)
	}
	core, err := NewCore(Options{Config: string(data), BaseDir: base, Mode: *mode})
	if err != nil {
		slog.Error("start", "err", err)
		os.Exit(1)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if *runFor > 0 {
		ctx, cancel = context.WithTimeout(ctx, *runFor)
		defer cancel()
	}
	core.Start(ctx)
	t := time.NewTicker(*every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			core.Stop()
			printStatus(core)
			return
		case <-t.C:
			printStatus(core)
		}
	}
}

func printStatus(core *Core) {
	out, _ := json.Marshal(core.Status())
	fmt.Println(string(out))
}
