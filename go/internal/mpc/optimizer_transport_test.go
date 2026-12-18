package mpc

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/components"
	"github.com/srcfl/ftw/go/internal/optimizercontract"
)

func TestOptimizerProtocolVersionKeepsContractAlias(t *testing.T) {
	if OptimizerProtocolVersion != optimizercontract.ProtocolVersion {
		t.Fatalf("OptimizerProtocolVersion = %d, want %d", OptimizerProtocolVersion, optimizercontract.ProtocolVersion)
	}
	if OptimizerProtocolMinVersion != optimizercontract.MinProtocolVersion {
		t.Fatalf("OptimizerProtocolMinVersion = %d, want %d", OptimizerProtocolMinVersion, optimizercontract.MinProtocolVersion)
	}
	// Diagnostics read the bounds from components; the transport enforces them
	// from optimizercontract. If those ever disagree, /api/components would
	// advertise a window Core does not actually accept.
	if components.OptimizerProtocolVersion != OptimizerProtocolVersion ||
		components.OptimizerProtocolMinVersion != OptimizerProtocolMinVersion {
		t.Fatalf("components window = %d-%d, transport window = %d-%d",
			components.OptimizerProtocolMinVersion, components.OptimizerProtocolVersion,
			OptimizerProtocolMinVersion, OptimizerProtocolVersion)
	}
	if OptimizerProtocolMinVersion > OptimizerProtocolVersion {
		t.Fatalf("protocol window %d-%d is inverted", OptimizerProtocolMinVersion, OptimizerProtocolVersion)
	}
}

func TestContextGateDropsCanceledWaiter(t *testing.T) {
	gate := newContextGate()
	if err := gate.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	waiting := make(chan struct{})
	errCh := make(chan error, 1)
	go func() {
		close(waiting)
		errCh <- gate.acquire(ctx)
	}()
	<-waiting
	cancel()

	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("acquire error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled waiter remained blocked")
	}

	gate.release()
	acquireCtx, acquireCancel := context.WithTimeout(context.Background(), time.Second)
	defer acquireCancel()
	if err := gate.acquire(acquireCtx); err != nil {
		t.Fatalf("gate stayed occupied after canceled waiter: %v", err)
	}
	gate.release()
}

func TestProcessTransportRejectsCanceledContextBeforeWorkerLookup(t *testing.T) {
	transport, err := NewProcessTransport(ProcessTransportConfig{
		Command: []string{"ftw-worker-that-does-not-exist"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err = transport.RoundTrip(ctx, []byte(`{}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("RoundTrip error = %v, want context.Canceled", err)
	}
}

func TestProcessTransportWriteCancellationRestartsWorker(t *testing.T) {
	if len(os.Args) >= 2 && os.Args[len(os.Args)-2] == "process-write-helper" {
		marker := os.Args[len(os.Args)-1]
		first, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			_ = first.Close()
			// The first worker never reads stdin. Its parent must kill it when the
			// request deadline expires and the pipe write is still blocked.
			time.Sleep(10 * time.Second)
			return
		}
		if !errors.Is(err, os.ErrExist) {
			os.Exit(2)
		}
		scanner := bufio.NewScanner(os.Stdin)
		if scanner.Scan() {
			_, _ = os.Stdout.WriteString(`{"ok":true}` + "\n")
		}
		return
	}

	marker := t.TempDir() + "/worker-started"
	transport, err := NewProcessTransport(ProcessTransportConfig{
		Command: []string{os.Args[0], "-test.run=TestProcessTransportWriteCancellationRestartsWorker", "--", "process-write-helper", marker},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = transport.Close() })

	// Start the blocking worker before measuring cancellation. A slow test
	// process launch must not make the replacement act as the first worker.
	if err := transport.ensureStartedLocked(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "write-blocking worker readiness", func() bool {
		_, err := os.Stat(marker)
		return err == nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	started := time.Now()
	_, err = transport.RoundTrip(ctx, bytes.Repeat([]byte("x"), 2<<20))
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RoundTrip error = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("blocked write returned after %v, want at most 2s", elapsed)
	}

	restartCtx, restartCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer restartCancel()
	response, err := transport.RoundTrip(restartCtx, []byte(`{}`))
	if err != nil {
		t.Fatalf("RoundTrip after canceled write: %v", err)
	}
	if string(response) != `{"ok":true}` {
		t.Fatalf("RoundTrip after canceled write = %s, want healthy worker response", response)
	}
}

func TestProcessTransportKeepsReplyAfterWorkerExit(t *testing.T) {
	if os.Args[len(os.Args)-1] == "reply-before-exit-helper" {
		_, _ = os.Stdout.WriteString(`{"ok":true}` + "\n")
		os.Exit(0)
	}
	transport, err := NewProcessTransport(ProcessTransportConfig{
		Command: []string{os.Args[0], "-test.run=^TestProcessTransportKeepsReplyAfterWorkerExit$", "--", "reply-before-exit-helper"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = transport.Close() })
	if err := transport.ensureStartedLocked(); err != nil {
		t.Fatal(err)
	}
	// Force Wait to finish before the reader runs. A complete reply must
	// remain readable even when the child exits immediately after writing it.
	select {
	case err := <-transport.waitCh:
		transport.waitCh <- err // Close still owns reaping the finished worker.
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("helper did not exit")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	response, err := scanLine(ctx, transport.scanner)
	if err != nil || string(response) != `{"ok":true}` {
		t.Fatalf("complete reply lost after child exit: %s %v", response, err)
	}
	stdout := transport.stdout
	if err := transport.Close(); err != nil {
		t.Fatal(err)
	}
	if transport.stdout != nil {
		t.Fatal("graceful close retained the owned stdout pipe")
	}
	if _, err := stdout.Read(make([]byte, 1)); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("graceful close leaked the read descriptor: %v", err)
	}
}

// A worker that exits between calls, for example after an out-of-memory kill,
// must be replaced on the next call rather than fail it.
func TestProcessTransportReplacesWorkerThatExitedWhileIdle(t *testing.T) {
	if os.Args[len(os.Args)-1] == "one-reply-helper" {
		if bufio.NewScanner(os.Stdin).Scan() {
			_, _ = os.Stdout.WriteString(`{"ok":true}` + "\n")
		}
		os.Exit(0)
	}
	transport, err := NewProcessTransport(ProcessTransportConfig{
		Command: []string{os.Args[0], "-test.run=^TestProcessTransportReplacesWorkerThatExitedWhileIdle$", "--", "one-reply-helper"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = transport.Close() })
	for call := 0; call < 3; call++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		response, err := transport.RoundTrip(ctx, []byte(`{}`))
		cancel()
		if err != nil || string(response) != `{"ok":true}` {
			t.Fatalf("call %d = %s, %v; want a reply from a fresh worker", call, response, err)
		}
		select {
		case err := <-transport.waitCh:
			transport.waitCh <- err // the transport still owns reaping the worker
		case <-time.After(5 * time.Second):
			t.Fatal("helper did not exit")
		}
	}
}

// An install missing the bundled worker must say that the Go planner is used,
// not surface a bare "not found in $PATH" that reads as a missing Core
// dependency. Regression guard for the masked-fallback bug.
func TestProcessTransportReportsMissingWorkerActionably(t *testing.T) {
	transport, err := NewProcessTransport(ProcessTransportConfig{
		Command: []string{"ftw-nonexistent-optimizer-worker-xyz"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = transport.Close() })

	_, err = transport.RoundTrip(context.Background(), []byte(`{}`))
	if err == nil {
		t.Fatal("expected an error when the optimizer worker is absent")
	}
	if !errors.Is(err, errOptimizerWorkerMissing) {
		t.Fatalf("error should wrap errOptimizerWorkerMissing, got: %v", err)
	}
	if !strings.Contains(err.Error(), "Go planner") {
		t.Fatalf("error should say the Go planner is used, got: %v", err)
	}
}

// A worker that does not match Core is refused, and Core quietly plans on the
// Go fallback instead. The rejection string is the only thing an operator ever
// sees, so it has to name the fix. The worker ships with Core, so the fix is a
// Core update or reinstall; there is no separate optimizer update.
func TestHandshakeRejectionNamesTheRemedy(t *testing.T) {
	for _, tc := range []struct {
		name, line string
		want       []string
	}{
		{
			name: "old optimizer without champion",
			line: `{"name":"ftw-solver","version":"1.2.0","protocol_version":1,"features":["ev_duty"]}`,
			want: []string{"1.2.0", "too old", "ftw update"},
		},
		{
			name: "champion missing and version unreported",
			line: `{"name":"ftw-solver","protocol_version":1,"features":[]}`,
			want: []string{"optimizer is too old", "ftw update"},
		},
		{
			name: "protocol ahead of Core",
			line: `{"name":"ftw-solver","version":"9.0.0","protocol_version":99,"features":["champion"]}`,
			want: []string{"protocol 99", "accepts 1", "ftw update"},
		},
		{
			name: "declared window sits entirely above Core",
			line: `{"name":"ftw-solver","version":"9.0.0","protocol_version":5,"protocol_min":4,"protocol_max":6,"features":["champion"]}`,
			want: []string{"protocol 4-6", "accepts 1", "ftw update"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeOptimizerHandshakeFor([]byte(tc.line), "process", "ftw-solver")
			if err == nil {
				t.Fatal("incompatible handshake must be rejected")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q missing %q", err, want)
				}
			}
			if strings.Contains(err.Error(), "Update Center") {
				t.Errorf("error %q names the retired Update Center", err)
			}
		})
	}
}

func TestHandshakeAcceptsCurrentOptimizer(t *testing.T) {
	info, err := decodeOptimizerHandshakeFor([]byte(`{"name":"ftw-solver","version":"1.3.2","protocol_version":1,"features":["champion","ev_duty"]}`), "process", "ftw-solver")
	if err != nil {
		t.Fatalf("current optimizer must be accepted: %v", err)
	}
	if info.Version != "1.3.2" || info.Transport != "process" {
		t.Fatalf("info = %+v", info)
	}
}

// The point of the window is that neither side has to move in lockstep. These
// cases are what a future protocol bump has to keep working; today every
// optimizer reports a single version, so they all collapse to "1".
func TestHandshakeAcceptsAnyOverlappingProtocolWindow(t *testing.T) {
	for _, tc := range []struct {
		name, line string
		wantOK     bool
	}{
		{
			name:   "single version matching Core",
			line:   `{"name":"ftw-solver","version":"1.3.2","protocol_version":1,"features":["champion"]}`,
			wantOK: true,
		},
		{
			name:   "newer optimizer that still speaks Core's version",
			line:   `{"name":"ftw-solver","version":"2.0.0","protocol_version":2,"protocol_min":1,"protocol_max":2,"features":["champion"]}`,
			wantOK: true,
		},
		{
			name:   "window touching Core only at its lower bound",
			line:   `{"name":"ftw-solver","version":"3.0.0","protocol_version":3,"protocol_min":1,"protocol_max":3,"features":["champion"]}`,
			wantOK: true,
		},
		{
			name:   "window entirely above Core",
			line:   `{"name":"ftw-solver","version":"9.0.0","protocol_version":7,"protocol_min":7,"protocol_max":9,"features":["champion"]}`,
			wantOK: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeOptimizerHandshakeFor([]byte(tc.line), "process", "ftw-solver")
			if tc.wantOK && err != nil {
				t.Fatalf("overlapping window must be accepted: %v", err)
			}
			if !tc.wantOK && err == nil {
				t.Fatal("disjoint window must be rejected")
			}
		})
	}
}

func TestProtocolWindowDefaultsToTheReportedVersion(t *testing.T) {
	// Every optimizer released so far omits the bounds entirely.
	info := OptimizerRuntimeInfo{ProtocolVersion: 4}
	if min, max := info.protocolWindow(); min != 4 || max != 4 {
		t.Fatalf("window = %d-%d, want 4-4", min, max)
	}
	// A producer that swaps the bounds should not silently exclude itself.
	info = OptimizerRuntimeInfo{ProtocolVersion: 2, ProtocolMin: 3, ProtocolMax: 1}
	if min, max := info.protocolWindow(); min != 1 || max != 3 {
		t.Fatalf("window = %d-%d, want 1-3", min, max)
	}
}

// The solver runs with Core's environment, less the secrets it never needs.
// In the Home Assistant app that environment holds the Supervisor token and
// the broker login.
func TestProcessTransportKeepsCoreSecretsFromTheWorker(t *testing.T) {
	if os.Args[len(os.Args)-1] == "env-helper" {
		seen := []string{}
		for _, name := range []string{"SUPERVISOR_TOKEN", "HASSIO_TOKEN", "FTW_HA_MQTT_PASSWORD", "FTW_WORKER_ENV_PROBE"} {
			if _, ok := os.LookupEnv(name); ok {
				seen = append(seen, name)
			}
		}
		_, _ = os.Stdout.WriteString(strings.Join(seen, ",") + "\n")
		os.Exit(0)
	}
	t.Setenv("SUPERVISOR_TOKEN", "token")
	t.Setenv("HASSIO_TOKEN", "token")
	t.Setenv("FTW_HA_MQTT_PASSWORD", "pw")
	t.Setenv("FTW_WORKER_ENV_PROBE", "1")
	transport, err := NewProcessTransport(ProcessTransportConfig{
		Command: []string{os.Args[0], "-test.run=^TestProcessTransportKeepsCoreSecretsFromTheWorker$", "--", "env-helper"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = transport.Close() })
	if err := transport.ensureStartedLocked(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	line, err := scanLine(ctx, transport.scanner)
	if err != nil {
		t.Fatal(err)
	}
	if string(line) != "FTW_WORKER_ENV_PROBE" {
		t.Fatalf("the worker saw %q; want only the probe, not Core's secrets", line)
	}
}

// Core names itself as the worker's client in every process it starts: the
// FTW build of Energyplan answers only that client. A value Core inherited
// does not reach the worker.
func TestProcessTransportNamesCoreAsTheWorkersClient(t *testing.T) {
	if os.Args[len(os.Args)-1] == "client-helper" {
		values := []string{}
		for _, kv := range os.Environ() {
			if name, value, _ := strings.Cut(kv, "="); name == "FTW_SOLVER_CLIENT" {
				values = append(values, value)
			}
		}
		_, _ = os.Stdout.WriteString(strings.Join(values, ",") + "\n")
		os.Exit(0)
	}
	t.Setenv("FTW_SOLVER_CLIENT", "other")
	transport, err := NewProcessTransport(ProcessTransportConfig{
		Command: []string{os.Args[0], "-test.run=^TestProcessTransportNamesCoreAsTheWorkersClient$", "--", "client-helper"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = transport.Close() })
	for start := 0; start < 2; start++ {
		// The second start is a fresh process, as after an idle stop.
		if err := transport.ensureStartedLocked(); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		line, err := scanLine(ctx, transport.scanner)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if string(line) != "ftw" {
			t.Fatalf("start %d: the worker saw FTW_SOLVER_CLIENT %q; want only \"ftw\"", start, line)
		}
		transport.stopLocked()
	}
}
