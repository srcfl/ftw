// Package driverlab runs a draft against a captured MQTT sample or a built-in
// HTTP fixture. The draft has no live driver host and cannot publish telemetry.
package driverlab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	ReplayArgument             = "driver-lab-replay"
	MaxSourceBytes             = 128 << 10
	MaxSampleBytes             = 16 << 10
	MaxTopicBytes              = 256
	MyUplinkTemperatureFixture = "myuplink_temperatures"

	// JSON may escape each byte as six bytes. The sample is base64-encoded.
	maxRequestBytes  = 6*(MaxSourceBytes+MaxTopicBytes) + 2*MaxSampleBytes + 128
	maxResponseBytes = 1024
	replayDeadline   = 3 * time.Second
	luaDeadline      = 500 * time.Millisecond
)

// Only one replay may use the worker's memory budget at a time.
var replaySlot = make(chan struct{}, 1)

// ReplayResult describes the output of the draft, not an observed hardware
// response. Problem is a fixed code. Line is present when Lua supplied a
// source location for its error. Script text, log strings and raw samples
// never cross back from the worker.
type ReplayResult struct {
	SampleConsumed bool           `json:"sample_consumed"`
	Reading        *ReplayReading `json:"reading,omitempty"`
	Metrics        []ReplayMetric `json:"metrics,omitempty"`
	Problem        string         `json:"problem,omitempty"`
	Line           int            `json:"line,omitempty"`
}

type ReplayReading struct {
	Kind      string  `json:"kind"`
	PowerW    float64 `json:"power_w"`
	Connected *bool   `json:"connected,omitempty"`
	Charging  *bool   `json:"charging,omitempty"`
}

type ReplayMetric struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
	Unit  string  `json:"unit"`
}

type request struct {
	Source  string `json:"source"`
	Topic   string `json:"topic"`
	Payload []byte `json:"payload"`
	Fixture string `json:"fixture,omitempty"`
}

func (r request) validate() error {
	if len(r.Source) > MaxSourceBytes || strings.TrimSpace(r.Source) == "" || !utf8.ValidString(r.Source) {
		return errors.New("Lua source must be non-empty UTF-8 within the replay size limit")
	}
	if r.Fixture != "" {
		if r.Fixture != MyUplinkTemperatureFixture || r.Topic != "" || len(r.Payload) != 0 {
			return errors.New("choose a built-in driver fixture without other inputs")
		}
		return nil
	}
	if len(r.Topic) > MaxTopicBytes || r.Topic == "" || strings.ContainsAny(r.Topic, "+#\x00") || !utf8.ValidString(r.Topic) {
		return errors.New("replay needs one exact MQTT topic")
	}
	if len(r.Payload) > MaxSampleBytes {
		return errors.New("MQTT sample exceeds the replay size limit")
	}
	return nil
}

// Replay starts the same Core executable in its worker mode. Its only inputs
// are the source and one copy of the selected message.
func Replay(ctx context.Context, source, topic string, payload []byte) (ReplayResult, error) {
	return runReplay(ctx, request{Source: source, Topic: topic, Payload: payload})
}

// ReplayFixture runs the draft on this Core host with synthetic responses and
// no site data, credentials, or live network access.
func ReplayFixture(ctx context.Context, source, fixture string) (ReplayResult, error) {
	return runReplay(ctx, request{Source: source, Fixture: fixture})
}

func runReplay(ctx context.Context, r request) (ReplayResult, error) {
	if err := r.validate(); err != nil {
		return ReplayResult{}, err
	}
	if !workerSupported {
		return ReplayResult{}, errors.New("driver replay requires the Linux worker limits")
	}
	ctx, cancel := context.WithTimeout(ctx, replayDeadline)
	defer cancel()
	select {
	case replaySlot <- struct{}{}:
		defer func() { <-replaySlot }()
	case <-ctx.Done():
		return ReplayResult{}, ctx.Err()
	}

	executable, err := os.Executable()
	if err != nil {
		return ReplayResult{}, errors.New("driver replay worker is unavailable")
	}
	body, err := json.Marshal(r)
	if err != nil {
		return ReplayResult{}, errors.New("could not prepare driver replay")
	}
	cmd := exec.CommandContext(ctx, executable, ReplayArgument)
	cmd.Env = []string{"GOMAXPROCS=1", "GOMEMLIMIT=24MiB"}
	cmd.Dir = "/"
	cmd.Stdin = bytes.NewReader(body)
	answer := &boundedAnswer{}
	cmd.Stdout = answer
	cmd.Stderr = io.Discard
	cmd.WaitDelay = 100 * time.Millisecond
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ReplayResult{}, ctx.Err()
		}
		return ReplayResult{}, errors.New("driver replay worker stopped without a result")
	}
	var result ReplayResult
	if err := json.Unmarshal(answer.data.Bytes(), &result); err != nil {
		return ReplayResult{}, errors.New("driver replay worker returned an invalid result")
	}
	return result, nil
}

type boundedAnswer struct{ data bytes.Buffer }

func (w *boundedAnswer) Write(p []byte) (int, error) {
	if len(p) > maxResponseBytes-w.data.Len() {
		return 0, errors.New("driver replay result exceeds its size limit")
	}
	return w.data.Write(p)
}

// RunWorker is called only by Core's early driver-lab-replay subcommand. It
// lowers this child process's limits before it reads or executes a request.
func RunWorker(input io.Reader, output io.Writer) error {
	if err := boundWorkerMemory(); err != nil {
		return fmt.Errorf("memory limit unavailable: %w", err)
	}
	body, err := io.ReadAll(io.LimitReader(input, maxRequestBytes+1))
	if err != nil || len(body) > maxRequestBytes {
		return errors.New("invalid driver replay request size")
	}
	var r request
	if err := json.Unmarshal(body, &r); err != nil {
		return errors.New("invalid driver replay request")
	}
	if err := r.validate(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), luaDeadline)
	defer cancel()
	return json.NewEncoder(output).Encode(replayLua(ctx, r, time.Now()))
}
