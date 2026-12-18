package mpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/srcfl/ftw/go/internal/optimizercontract"
)

const (
	OptimizerProtocolVersion    = optimizercontract.ProtocolVersion
	OptimizerProtocolMinVersion = optimizercontract.MinProtocolVersion
)

// formatProtocolRange keeps a single-version window reading as "1" rather than
// "1-1", because that is what both sides report today.
func formatProtocolRange(min, max int) string {
	if min == max {
		return strconv.Itoa(min)
	}
	return strconv.Itoa(min) + "-" + strconv.Itoa(max)
}

// OptimizerRuntimeInfo is returned by the worker handshake and exposed to
// component diagnostics. Protocol compatibility, not matching app versions,
// decides whether Core may use the worker.
type OptimizerRuntimeInfo struct {
	Name            string `json:"name"`
	Version         string `json:"version"`
	ProtocolVersion int    `json:"protocol_version"`
	// ProtocolMin and ProtocolMax are the optional window an optimizer speaks.
	// Omitting them means "exactly ProtocolVersion", which is what every
	// optimizer released so far reports.
	ProtocolMin int      `json:"protocol_min,omitempty"`
	ProtocolMax int      `json:"protocol_max,omitempty"`
	Features    []string `json:"features"`
	BuildSHA    string   `json:"build_sha,omitempty"`
	Transport   string   `json:"transport"`
}

// protocolWindow resolves the versions this optimizer claims to speak. An
// optimizer that reports only protocol_version pins to that single value.
func (i OptimizerRuntimeInfo) protocolWindow() (int, int) {
	min, max := i.ProtocolMin, i.ProtocolMax
	if min == 0 {
		min = i.ProtocolVersion
	}
	if max == 0 {
		max = i.ProtocolVersion
	}
	if max < min {
		min, max = max, min
	}
	return min, max
}

// OptimizerTransport owns request framing and lifecycle only. The request
// schema and independent Go-side candidate validation remain in
// ExternalOptimizer.
type OptimizerTransport interface {
	RoundTrip(context.Context, []byte) ([]byte, error)
	Close() error
}

type ProcessTransportConfig struct {
	Command     []string
	IdleTimeout time.Duration
}

// ProcessTransport runs the bundled worker as a child process. One warm worker
// is shared, and calls are serialized because every request and response
// shares its stdin and stdout.
type ProcessTransport struct {
	cfg ProcessTransportConfig

	mu        *contextGate
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stdout    io.ReadCloser
	scanner   *bufio.Scanner
	waitCh    chan error
	idleTimer *time.Timer
}

func NewProcessTransport(cfg ProcessTransportConfig) (*ProcessTransport, error) {
	if len(cfg.Command) == 0 || strings.TrimSpace(cfg.Command[0]) == "" {
		return nil, errors.New("optimizer command is empty")
	}
	return &ProcessTransport{cfg: cfg, mu: newContextGate()}, nil
}

func (t *ProcessTransport) RoundTrip(ctx context.Context, payload []byte) ([]byte, error) {
	if err := t.mu.acquire(ctx); err != nil {
		return nil, err
	}
	defer t.mu.release()
	t.cancelIdleStopLocked()
	if err := t.ensureStartedLocked(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		t.scheduleIdleStopLocked()
		return nil, err
	}
	if err := t.writeLocked(ctx, payload); err != nil {
		t.stopLocked()
		return nil, fmt.Errorf("write optimizer request: %w", err)
	}
	line, err := scanLine(ctx, t.scanner)
	if err != nil {
		t.stopLocked()
		return nil, err
	}
	t.scheduleIdleStopLocked()
	return line, nil
}

// writeLocked keeps a worker that stops reading stdin inside the caller's
// deadline. Closing and killing the process releases a blocked pipe write; we
// then wait for the writer so no request buffer or goroutine survives the call.
func (t *ProcessTransport) writeLocked(ctx context.Context, payload []byte) error {
	frame := make([]byte, len(payload)+1)
	copy(frame, payload)
	frame[len(payload)] = '\n'
	stdin := t.stdin
	written := make(chan error, 1)
	go func() {
		n, err := stdin.Write(frame)
		if err == nil && n != len(frame) {
			err = io.ErrShortWrite
		}
		written <- err
	}()

	select {
	case err := <-written:
		return err
	case <-ctx.Done():
		t.stopLocked()
		<-written
		return ctx.Err()
	}
}

// errOptimizerWorkerMissing marks a worker binary that is not where the
// configuration says. The release package bundles the Energyplan worker, so
// this means an incomplete install; planning continues with the built-in Go
// planner. Callers can use errors.Is to show that state instead of a bare
// `exec: ... not found in $PATH`.
var errOptimizerWorkerMissing = errors.New(
	"optimizer worker not found; the Energyplan worker from the release package is missing, so the built-in Go planner is used")

// workerSecretEnv names Core's secrets that the solver never needs: the Home
// Assistant app's Supervisor token, which reaches Supervisor's API, and the
// Home Assistant broker login the app passes.
var workerSecretEnv = []string{"SUPERVISOR_TOKEN", "HASSIO_TOKEN", "FTW_HA_MQTT_PASSWORD"}

// workerClientEnv names Core as the worker's client. The Energyplan worker
// FTW bundles is its FTW build, licensed for use with FTW only: without this
// variable it answers the handshake and refuses every other request with
// license_required (docs/energyplan-contract.md). Every process Core starts
// gets it, so a worker restarted after its idle timeout still has it.
const (
	workerClientName  = "FTW_SOLVER_CLIENT"
	workerClientValue = "ftw"
)

// workerEnv is Core's environment without workerSecretEnv, with Core named
// as the worker's client.
func workerEnv(env []string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if slices.Contains(workerSecretEnv, name) || name == workerClientName {
			continue
		}
		out = append(out, kv)
	}
	return append(out, workerClientName+"="+workerClientValue)
}

func (t *ProcessTransport) ensureStartedLocked() error {
	if t.cmd != nil {
		select {
		case err := <-t.waitCh:
			// The worker exited while idle. Put the result back for
			// stopLocked, then start a fresh worker for this call.
			t.waitCh <- err
			t.stopLocked()
		default:
			return nil
		}
	}
	// Resolve the worker before fork/exec so an absent one returns
	// errOptimizerWorkerMissing rather than the low-level exec error.
	// LookPath also accepts the absolute path the release bundle uses.
	if _, err := exec.LookPath(t.cfg.Command[0]); err != nil {
		return fmt.Errorf("optimizer worker %q unavailable: %w", t.cfg.Command[0], errOptimizerWorkerMissing)
	}
	cmd := exec.Command(t.cfg.Command[0], t.cfg.Command[1:]...)
	cmd.Stderr = os.Stderr
	cmd.Env = workerEnv(os.Environ())
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("optimizer stdin: %w", err)
	}
	// Own the read end. Cmd.Wait closes StdoutPipe as soon as the child exits,
	// which can discard a complete reply before scanLine gets scheduled.
	stdout, stdoutWriter, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		return fmt.Errorf("optimizer stdout: %w", err)
	}
	cmd.Stdout = stdoutWriter
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stdoutWriter.Close()
		return fmt.Errorf("start optimizer %q: %w", t.cfg.Command[0], err)
	}
	_ = stdoutWriter.Close()
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	t.cmd, t.stdin, t.stdout, t.scanner, t.waitCh = cmd, stdin, stdout, bufio.NewScanner(stdout), waitCh
	t.scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	return nil
}

func (t *ProcessTransport) cancelIdleStopLocked() {
	if t.idleTimer != nil {
		t.idleTimer.Stop()
		t.idleTimer = nil
	}
}

func (t *ProcessTransport) scheduleIdleStopLocked() {
	if t.cfg.IdleTimeout <= 0 || t.cmd == nil {
		return
	}
	t.cancelIdleStopLocked()
	var timer *time.Timer
	timer = time.AfterFunc(t.cfg.IdleTimeout, func() {
		_ = t.mu.acquire(context.Background())
		defer t.mu.release()
		if t.idleTimer != timer {
			return
		}
		t.idleTimer = nil
		t.stopLocked()
	})
	t.idleTimer = timer
}

func (t *ProcessTransport) stopLocked() {
	t.cancelIdleStopLocked()
	if t.cmd == nil {
		return
	}
	_ = t.stdin.Close()
	_ = t.stdout.Close()
	_ = t.cmd.Process.Kill()
	<-t.waitCh
	t.cmd, t.stdin, t.stdout, t.scanner, t.waitCh = nil, nil, nil, nil, nil
}

func (t *ProcessTransport) Close() error {
	_ = t.mu.acquire(context.Background())
	defer t.mu.release()
	t.cancelIdleStopLocked()
	if t.cmd == nil {
		return nil
	}
	_ = t.stdin.Close()
	select {
	case err := <-t.waitCh:
		_ = t.stdout.Close()
		t.cmd, t.stdin, t.stdout, t.scanner, t.waitCh = nil, nil, nil, nil, nil
		return err
	case <-time.After(time.Second):
		t.stopLocked()
		return nil
	}
}

// contextGate serializes access to the warm process without hiding queue wait
// from the caller's deadline. A request canceled while it waits never reaches
// stdin, so it cannot occupy the worker after its result has become useless.
type contextGate struct {
	token chan struct{}
}

func newContextGate() *contextGate {
	g := &contextGate{token: make(chan struct{}, 1)}
	g.token <- struct{}{}
	return g
}

func (g *contextGate) acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-g.token:
		if err := ctx.Err(); err != nil {
			g.release()
			return err
		}
		return nil
	}
}

func (g *contextGate) release() {
	g.token <- struct{}{}
}

func (g *contextGate) Lock() {
	_ = g.acquire(context.Background())
}

func (g *contextGate) Unlock() {
	g.release()
}

// optimizerMismatchRemedy is what an operator can do about a worker that does
// not match Core. The Energyplan worker ships inside the Core release, so it
// has no update of its own.
const optimizerMismatchRemedy = "the bundled Energyplan worker does not match this Core; run `ftw update` or reinstall this release"

func decodeOptimizerHandshakeFor(line []byte, transport, name string) (OptimizerRuntimeInfo, error) {
	var info OptimizerRuntimeInfo
	if err := json.Unmarshal(line, &info); err != nil {
		return OptimizerRuntimeInfo{}, fmt.Errorf("decode optimizer handshake: %w", err)
	}
	if info.Name != name {
		return OptimizerRuntimeInfo{}, fmt.Errorf("optimizer handshake name %q, want %q", info.Name, name)
	}
	// Both mismatches below mean the worker on disk is not the one this Core
	// release bundles: an incomplete install or a hand-copied binary. The only
	// signal an operator gets is a plan served by the Go fallback, so these
	// strings have to say what to do, not just what failed.
	if min, max := info.protocolWindow(); !optimizercontract.Compatible(min, max) {
		return OptimizerRuntimeInfo{}, fmt.Errorf("optimizer speaks protocol %s but this Core accepts %s — "+optimizerMismatchRemedy,
			formatProtocolRange(min, max),
			formatProtocolRange(OptimizerProtocolMinVersion, OptimizerProtocolVersion))
	}
	if !optimizerHasFeature(info, "champion") {
		which := "optimizer"
		if v := strings.TrimSpace(info.Version); v != "" {
			which = "optimizer " + v
		}
		return OptimizerRuntimeInfo{}, fmt.Errorf("%s is too old for this Core (no champion solver) — "+optimizerMismatchRemedy, which)
	}
	info.Transport = transport
	return info, nil
}

func optimizerHasFeature(info OptimizerRuntimeInfo, feature string) bool {
	for _, available := range info.Features {
		if available == feature {
			return true
		}
	}
	return false
}

func scanLine(ctx context.Context, scanner *bufio.Scanner) ([]byte, error) {
	type result struct {
		line []byte
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		if !scanner.Scan() {
			err := scanner.Err()
			if err == nil {
				err = io.ErrUnexpectedEOF
			}
			ch <- result{err: err}
			return
		}
		ch <- result{line: append([]byte(nil), scanner.Bytes()...)}
	}()
	select {
	case got := <-ch:
		return got.line, got.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
