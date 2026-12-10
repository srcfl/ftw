// Package driverlab runs an assistant's Lua draft in a child process with
// FTW's normal driver host. Every device read goes through a callback in the
// parent, which owns the connection. The child has no socket, no site
// password and no path into the running site's telemetry.
package driverlab

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

const HardwareArgument = "driver-lab-hardware"

const (
	MaxSourceBytes    = 128 << 10
	MaxSampleBytes    = 16 << 10
	MaxTopicBytes     = 256
	MaxHardwareBody   = 96 << 10
	MaxLogLines       = 50
	logHead           = 10
	MaxLogBytes       = 200
	MaxErrorBytes     = 300
	HardwareTimeout   = 32 * time.Second
	DeviceReadTimeout = 8 * time.Second

	hardwareFrameSize  = 6*MaxSourceBytes + 96<<10
	maxDeviceReads     = 96
	maxReportedValues  = 24
	maxReportedReading = 8
)

// ErrReadTimeout ends a test whose device read did not answer in time, so a
// hung connection cannot keep the lab busy.
var ErrReadTimeout = errors.New("a device read did not answer in time")

// Supported reports whether this platform can run the test worker.
func Supported() bool { return workerSupported }

// TopicMatches reports whether an MQTT subscription filter covers topic.
func TopicMatches(filter, topic string) bool { return topicMatches(filter, topic) }

// Only one worker may use its memory budget at a time.
var workerSlot = make(chan struct{}, 1)

type HardwareInput struct {
	Source    string
	Config    map[string]any
	Protocol  string
	HTTPHosts []string
	Topic     string
}

type DeviceRead struct {
	URL     string
	Topic   string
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

type Reading struct {
	Kind   string  `json:"kind"`
	PowerW float64 `json:"power_w"`
}

type Metric struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
	Unit  string  `json:"unit"`
}

type LogLine struct {
	AtMS    int64  `json:"at_ms,omitempty"`
	Level   string `json:"level"`
	Message string `json:"message"`
}

// HardwareResult is what the draft did with real device data. Problem is a
// fixed code: load, init, poll, no_reading or no_device_read. Error and Line
// come from Lua; the parent redacts them and the log lines before they leave
// the box.
type HardwareResult struct {
	Reads      int       `json:"reads"`
	LastReadMS int64     `json:"last_read_ms,omitempty"`
	Readings   []Reading `json:"readings,omitempty"`
	Metrics    []Metric  `json:"metrics,omitempty"`
	Problem    string    `json:"problem,omitempty"`
	Error      string    `json:"error,omitempty"`
	Line       int       `json:"line,omitempty"`
	Logs       []LogLine `json:"logs,omitempty"`
	Omitted    int       `json:"logs_omitted,omitempty"`
}

type hardwareFrame struct {
	Read   *DeviceRead
	Result *HardwareResult
}

// ValidTopic accepts one exact MQTT topic, never a wildcard or a broker
// system topic.
func ValidTopic(topic string) bool {
	return len(topic) > 0 && len(topic) <= MaxTopicBytes && utf8.ValidString(topic) &&
		topic == strings.TrimSpace(topic) && !strings.ContainsAny(topic, "+#\x00") && !strings.HasPrefix(topic, "$")
}

func (in HardwareInput) validate() error {
	if len(in.Source) == 0 || len(in.Source) > MaxSourceBytes || !utf8.ValidString(in.Source) {
		return errors.New("invalid draft size")
	}
	switch in.Protocol {
	case "http", "modbus":
		if in.Topic != "" {
			return errors.New("only an MQTT test takes a topic")
		}
	case "mqtt":
		if !ValidTopic(in.Topic) {
			return errors.New("an MQTT test needs one exact topic")
		}
	default:
		return errors.New("invalid hardware protocol")
	}
	return nil
}

// Hardware starts the exact draft in FTW's normal Lua host, in a child
// process. All device I/O goes through read, which the parent controls.
func Hardware(ctx context.Context, input HardwareInput, read func(context.Context, DeviceRead) DeviceAnswer) (HardwareResult, error) {
	if !workerSupported {
		return HardwareResult{}, errors.New("driver tests need the Linux worker limits")
	}
	if err := input.validate(); err != nil {
		return HardwareResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, HardwareTimeout)
	defer cancel()
	select {
	case workerSlot <- struct{}{}:
		defer func() { <-workerSlot }()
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
	var last time.Time
	for attempts := 0; ; attempts++ {
		var frame hardwareFrame
		if err := readHardwareFrame(scanner, &frame); err != nil {
			// Say how the worker ended, so a log can tell a crash or the
			// memory limit from a timeout.
			if ctx.Err() != nil {
				return HardwareResult{}, ctx.Err()
			}
			_ = cmd.Wait()
			if state := cmd.ProcessState; state != nil {
				return HardwareResult{}, fmt.Errorf("%w: worker %s", err, state)
			}
			return HardwareResult{}, err
		}
		if frame.Result != nil && frame.Read == nil {
			result := *frame.Result
			result.clamp()
			result.Reads, result.LastReadMS = successes, 0
			if !last.IsZero() {
				result.LastReadMS = last.UnixMilli()
			}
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
		answer, err := readWithin(ctx, read, *frame.Read)
		if err != nil {
			return HardwareResult{}, err
		}
		if !answer.Failed {
			successes++
			last = time.Now()
		}
		if err := encoder.Encode(answer); err != nil {
			return HardwareResult{}, err
		}
	}
}

// readWithin bounds one device read by the test's context and its own
// deadline, even when the connection under read ignores both.
func readWithin(ctx context.Context, read func(context.Context, DeviceRead) DeviceAnswer, request DeviceRead) (DeviceAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, DeviceReadTimeout)
	defer cancel()
	done := make(chan DeviceAnswer, 1)
	go func() { done <- read(ctx, request) }()
	select {
	case answer := <-done:
		return answer, nil
	case <-ctx.Done():
		return DeviceAnswer{}, ErrReadTimeout
	}
}

// clamp holds the child's report to its published limits.
func (r *HardwareResult) clamp() {
	if len(r.Readings) > maxReportedReading {
		r.Readings = r.Readings[:maxReportedReading]
	}
	if len(r.Metrics) > maxReportedValues {
		r.Metrics = r.Metrics[:maxReportedValues]
	}
	if len(r.Logs) > MaxLogLines {
		r.Logs, r.Omitted = HeadTail(r.Logs)
	}
	r.Omitted = max(r.Omitted, 0)
	for i := range r.Logs {
		r.Logs[i].Level = Clip(r.Logs[i].Level, 8)
		r.Logs[i].Message = Clip(r.Logs[i].Message, MaxLogBytes)
	}
	r.Problem = Clip(r.Problem, 32)
	r.Error = Clip(r.Error, MaxErrorBytes)
	r.Line = max(r.Line, 0)
}

// Clip cuts s to at most limit bytes on a rune boundary.
func Clip(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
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

// RunHardwareWorker is called only by Core's early driver-lab-hardware
// subcommand. It lowers this child's limits before it reads a request.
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
	if err := req.validate(); err != nil {
		return err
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
		return nil, errors.New("the draft test can only read HTTP URLs")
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

// trialMQTT hands the draft the one fresh message the parent received, during
// a poll and only after the draft subscribed to a filter that matches it.
type trialMQTT struct {
	topic                          string
	read                           func(DeviceRead) (DeviceAnswer, error)
	subscribed, polling, delivered bool
}

func (m *trialMQTT) Subscribe(filter string) error {
	if topicMatches(filter, m.topic) {
		m.subscribed = true
	}
	return nil
}

func (m *trialMQTT) Publish(string, []byte) error {
	return errors.New("the draft test can only read MQTT messages")
}

func (m *trialMQTT) PopMessages() []drivers.MQTTMessage {
	if !m.polling || !m.subscribed || m.delivered {
		return nil
	}
	m.delivered = true
	answer, err := m.read(DeviceRead{Topic: m.topic})
	if err != nil {
		return nil
	}
	return []drivers.MQTTMessage{{Topic: m.topic, Payload: string(answer.Body)}}
}

func (m *trialMQTT) Close() error { return nil }

func topicMatches(filter, topic string) bool {
	f, t := strings.Split(filter, "/"), strings.Split(topic, "/")
	for i, part := range f {
		if part == "#" {
			return i == len(f)-1
		}
		if i >= len(t) || (part != "+" && part != t[i]) {
			return false
		}
	}
	return len(f) == len(t)
}

// logCapture keeps the first and the newest lines the draft writes, so the
// lines from driver_init survive a chatty poll.
type logCapture struct {
	mu         sync.Mutex
	head, tail []LogLine
	omitted    int
}

func (c *logCapture) Enabled(context.Context, slog.Level) bool { return true }

func (c *logCapture) Handle(_ context.Context, r slog.Record) error {
	text := r.Message
	r.Attrs(func(a slog.Attr) bool {
		text += " " + a.Key + "=" + a.Value.String()
		return true
	})
	line := LogLine{Level: strings.ToLower(r.Level.String()), Message: Clip(text, MaxLogBytes)}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.head) < logHead {
		c.head = append(c.head, line)
		return nil
	}
	if len(c.tail) == MaxLogLines-logHead {
		c.tail = append(c.tail[:0], c.tail[1:]...)
		c.omitted++
	}
	c.tail = append(c.tail, line)
	return nil
}

// HeadTail cuts lines to MaxLogLines: the first few and the newest. It
// returns how many it left out.
func HeadTail(lines []LogLine) ([]LogLine, int) {
	if len(lines) <= MaxLogLines {
		return lines, 0
	}
	kept := append(append([]LogLine(nil), lines[:logHead]...), lines[len(lines)-(MaxLogLines-logHead):]...)
	return kept, len(lines) - MaxLogLines
}

func (c *logCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *logCapture) WithGroup(string) slog.Handler      { return c }

// Runtime errors read "<string>:7: ...", syntax errors "<string> line:2(column:5)".
var luaLine = regexp.MustCompile(`<string>(?::| line:)([0-9]+)`)

// luaError keeps the first line of a Lua error and its source line.
func luaError(err error) (string, int) {
	text, _, _ := strings.Cut(err.Error(), "\nstack traceback:")
	text = strings.TrimSpace(text)
	line := 0
	if m := luaLine.FindStringSubmatch(text); m != nil {
		line, _ = strconv.Atoi(m[1])
	}
	return Clip(text, MaxErrorBytes), line
}

func runTrial(ctx context.Context, input HardwareInput, read func(DeviceRead) (DeviceAnswer, error)) HardwareResult {
	const name = "driver-test"
	store := telemetry.NewStore()
	logs := &logCapture{}
	env := drivers.NewHostEnv(name, store)
	env.Logger = slog.New(logs)
	env.BatteryCapacityWh = 1
	var mqtt *trialMQTT
	switch input.Protocol {
	case "http":
		env.WithHTTP().WithHTTPAllowedHosts(input.HTTPHosts)
		env.TrialHTTP = trialHTTP(read)
	case "modbus":
		env.WithModbus(trialModbus(read))
	case "mqtt":
		mqtt = &trialMQTT{topic: input.Topic, read: read}
		env.WithMQTT(mqtt)
	}
	finish := func(result HardwareResult, problem string, err error) HardwareResult {
		result.Problem = problem
		if err != nil {
			result.Error, result.Line = luaError(err)
		}
		logs.mu.Lock()
		result.Logs = append(append([]LogLine(nil), logs.head...), logs.tail...)
		result.Omitted = logs.omitted
		logs.mu.Unlock()
		return result
	}
	driver, err := drivers.NewTrialDriver(ctx, input.Source, env)
	if err != nil {
		return finish(HardwareResult{}, "load", err)
	}
	defer driver.Discard()
	if err := driver.Init(ctx, input.Config); err != nil {
		return finish(HardwareResult{}, "init", err)
	}
	if mqtt != nil {
		mqtt.polling = true
	}
	for i := 0; i < 3; i++ {
		if _, err := driver.Poll(ctx); err != nil {
			return finish(reportTrial(store, name, env.Start), "poll", err)
		}
		if result := reportTrial(store, name, env.Start); len(result.Readings) > 0 || len(result.Metrics) > 0 {
			return finish(result, "", nil)
		}
	}
	return finish(HardwareResult{}, "no_reading", nil)
}

var reportLabel = regexp.MustCompile(`^[\pL\pN_.%°/ -]{1,60}$`)

// ReportMetric is the metric a report may show: a plain name, a finite
// value and a plain unit, or no unit. ok is false for a metric to drop.
func ReportMetric(name string, value float64, unit string) (Metric, bool) {
	if !reportLabel.MatchString(name) || math.IsNaN(value) || math.IsInf(value, 0) {
		return Metric{}, false
	}
	if !reportLabel.MatchString(unit) {
		unit = ""
	}
	return Metric{Name: name, Value: value, Unit: unit}, true
}

func reportTrial(store *telemetry.Store, name string, started time.Time) HardwareResult {
	var result HardwareResult
	readings, metrics := store.FreshDriverObservations(name, started)
	for _, reading := range readings {
		if !math.IsNaN(reading.Watts) && !math.IsInf(reading.Watts, 0) {
			result.Readings = append(result.Readings, Reading{Kind: reading.Kind.String(), PowerW: reading.Watts})
		}
	}
	for _, m := range metrics {
		if len(result.Metrics) == maxReportedValues {
			break
		}
		if metric, ok := ReportMetric(m.Name, m.Value, m.Unit); ok {
			result.Metrics = append(result.Metrics, metric)
		}
	}
	return result
}
