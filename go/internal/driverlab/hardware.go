package driverlab

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"time"

	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

const HardwareArgument = "driver-lab-hardware"

const (
	HardwareTimeout    = 32 * time.Second
	MaxHardwareBody    = 96 << 10
	hardwareFrameSize  = 6*MaxSourceBytes + 96<<10
	maxDeviceReads     = 96
	maxReportedMetrics = 24
)

type HardwareInput struct {
	Source    string
	Config    map[string]any
	Protocol  string
	HTTPHosts []string
}

type DeviceRead struct {
	URL     string
	Address uint16
	Count   uint16
	Kind    int32
}

type DeviceAnswer struct {
	Status    int
	Body      []byte
	Registers []uint16
	Failed    bool
}

type HardwareResult struct {
	Reads    int             `json:"reads"`
	Readings []ReplayReading `json:"readings,omitempty"`
	Metrics  []ReplayMetric  `json:"metrics,omitempty"`
	Problem  string          `json:"problem,omitempty"`
}

type hardwareFrame struct {
	Read   *DeviceRead
	Result *HardwareResult
}

// Hardware starts the exact draft in FTW's normal Lua host, in a child
// process. All hardware I/O goes through a callback controlled by the parent.
// The child has neither a device socket nor live credentials.
func Hardware(ctx context.Context, input HardwareInput, read func(context.Context, DeviceRead) DeviceAnswer) (HardwareResult, error) {
	if !workerSupported {
		return HardwareResult{}, errors.New("driver hardware tests require Linux worker limits")
	}
	ctx, cancel := context.WithTimeout(ctx, HardwareTimeout)
	defer cancel()
	select {
	case replaySlot <- struct{}{}:
		defer func() { <-replaySlot }()
	case <-ctx.Done():
		return HardwareResult{}, ctx.Err()
	}
	binary, err := os.Executable()
	if err != nil {
		return HardwareResult{}, err
	}
	body, err := json.Marshal(input)
	if err != nil || len(body) >= hardwareFrameSize {
		return HardwareResult{}, errors.New("invalid hardware test inputs")
	}
	cmd := exec.CommandContext(ctx, binary, HardwareArgument)
	cmd.Env = []string{"GOMAXPROCS=1", "GOMEMLIMIT=24MiB"}
	cmd.Dir, cmd.Stderr, cmd.WaitDelay = "/", io.Discard, 100*time.Millisecond
	in, err := cmd.StdinPipe()
	if err != nil {
		return HardwareResult{}, err
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return HardwareResult{}, err
	}
	defer out.Close()
	if err := cmd.Start(); err != nil {
		return HardwareResult{}, err
	}
	defer func() {
		cancel()
		_ = cmd.Wait()
	}()
	if _, err := in.Write(append(body, '\n')); err != nil {
		return HardwareResult{}, err
	}
	scanner := hardwareScanner(out)
	encoder := json.NewEncoder(in)
	successes := 0
	for attempts := 0; ; attempts++ {
		var frame hardwareFrame
		if err := readHardwareFrame(scanner, &frame); err != nil {
			return HardwareResult{}, err
		}
		if frame.Result != nil && frame.Read == nil {
			result := *frame.Result
			result.Reads = successes
			if successes == 0 && result.Problem == "" {
				result.Problem = "no_device_read"
			}
			return result, nil
		}
		if frame.Read == nil || frame.Result != nil || attempts == maxDeviceReads {
			return HardwareResult{}, errors.New("hardware test exceeded its read limit")
		}
		if err := ctx.Err(); err != nil {
			return HardwareResult{}, err
		}
		answer := read(ctx, *frame.Read)
		if !answer.Failed {
			successes++
		}
		if err := encoder.Encode(answer); err != nil {
			return HardwareResult{}, err
		}
	}
}

func hardwareScanner(input io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 4096), hardwareFrameSize)
	return scanner
}

func readHardwareFrame(scanner *bufio.Scanner, target any) error {
	if !scanner.Scan() {
		return errors.New("hardware test ended without a complete result")
	}
	return json.Unmarshal(scanner.Bytes(), target)
}

func RunHardwareWorker(input io.Reader, output io.Writer) error {
	if err := boundWorkerMemory(); err != nil {
		return err
	}
	scanner := hardwareScanner(input)
	encoder := json.NewEncoder(output)
	var req HardwareInput
	if err := readHardwareFrame(scanner, &req); err != nil {
		return err
	}
	if len(req.Source) == 0 || len(req.Source) > MaxSourceBytes {
		return errors.New("invalid draft size")
	}
	if req.Protocol != "http" && req.Protocol != "modbus" {
		return errors.New("invalid hardware protocol")
	}
	call := func(request DeviceRead) (DeviceAnswer, error) {
		var answer DeviceAnswer
		if err := encoder.Encode(hardwareFrame{Read: &request}); err != nil {
			return answer, err
		}
		if err := readHardwareFrame(scanner, &answer); err != nil || answer.Failed {
			return answer, errors.New("device read was refused or failed")
		}
		return answer, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), HardwareTimeout)
	defer cancel()
	result := runTrial(ctx, req, call)
	return encoder.Encode(hardwareFrame{Result: &result})
}

type trialHTTP func(DeviceRead) (DeviceAnswer, error)

func (t trialHTTP) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet {
		return nil, errors.New("the draft can only read approved HTTP URLs")
	}
	answer, err := t(DeviceRead{URL: req.URL.String()})
	if err != nil {
		return nil, err
	}
	return &http.Response{
		Status:     strconv.Itoa(answer.Status) + " " + http.StatusText(answer.Status),
		StatusCode: answer.Status,
		Header:     make(http.Header),
		Body:       io.NopCloser(bytes.NewReader(answer.Body)),
	}, nil
}

type trialModbus func(DeviceRead) (DeviceAnswer, error)

func (m trialModbus) Read(address, count uint16, kind int32) ([]uint16, error) {
	r, err := m(DeviceRead{Address: address, Count: count, Kind: kind})
	return r.Registers, err
}

func (trialModbus) WriteSingle(uint16, uint16) error  { return drivers.ErrNoCapability }
func (trialModbus) WriteMulti(uint16, []uint16) error { return drivers.ErrNoCapability }
func (trialModbus) Close() error                      { return nil }

func runTrial(ctx context.Context, input HardwareInput, read func(DeviceRead) (DeviceAnswer, error)) HardwareResult {
	const name = "driver-test"
	store := telemetry.NewStore()
	env := drivers.NewHostEnv(name, store)
	env.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	env.BatteryCapacityWh = 1
	if input.Protocol == "http" {
		env.WithHTTP().WithHTTPAllowedHosts(input.HTTPHosts)
		env.TrialHTTP = trialHTTP(read)
	} else {
		env.WithModbus(trialModbus(read))
	}
	driver, err := drivers.NewTrialDriver(ctx, input.Source, env)
	if err != nil {
		return HardwareResult{Problem: "load"}
	}
	defer driver.Discard()
	if err := driver.Init(ctx, input.Config); err != nil {
		return HardwareResult{Problem: "init"}
	}
	for i := 0; i < 3; i++ {
		if _, err := driver.Poll(ctx); err != nil {
			return HardwareResult{Problem: "poll"}
		}
		result := reportTrial(store, name, env.Start)
		if len(result.Readings) > 0 || len(result.Metrics) > 0 {
			return result
		}
	}
	return HardwareResult{Problem: "no_reading"}
}

var reportLabel = regexp.MustCompile(`^[\pL\pN_.%°/ -]{1,60}$`)

func reportTrial(store *telemetry.Store, name string, started time.Time) HardwareResult {
	var result HardwareResult
	readings, metrics := store.FreshDriverObservations(name, started)
	for _, reading := range readings {
		if !math.IsNaN(reading.Watts) && !math.IsInf(reading.Watts, 0) {
			result.Readings = append(result.Readings, ReplayReading{Kind: reading.Kind.String(), PowerW: reading.Watts})
		}
	}
	for _, m := range metrics {
		if len(result.Metrics) == maxReportedMetrics {
			break
		}
		if reportLabel.MatchString(m.Name) && !math.IsNaN(m.Value) && !math.IsInf(m.Value, 0) {
			unit := m.Unit
			if !reportLabel.MatchString(unit) {
				unit = ""
			}
			result.Metrics = append(result.Metrics, ReplayMetric{Name: m.Name, Value: m.Value, Unit: unit})
		}
	}
	return result
}
