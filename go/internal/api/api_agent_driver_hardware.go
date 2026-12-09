package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/driverlab"
	"github.com/srcfl/ftw/go/internal/drivers"
)

const maxTrialURLs = 8

func (s *Server) labProtocol(d config.Driver) string {
	switch {
	case s.deps.DriverMQTTFactory != nil && d.EffectiveMQTT() != nil && d.EffectiveMQTT().Host != "":
		return "mqtt"
	case s.deps.DriverModbusFactory != nil && d.EffectiveModbus() != nil && d.EffectiveModbus().Host != "":
		return "modbus"
	case d.Capabilities.HTTP != nil:
		return "http"
	default:
		return ""
	}
}

// A draft does not choose its destination. The owner selects a configured
// device and approves exact HTTP reads under that device's existing grant.
func trialHTTPHosts(target config.Driver) []string {
	var hosts []string
	if target.Capabilities.HTTP != nil {
		hosts = append(hosts, target.Capabilities.HTTP.AllowedHosts...)
	}
	if entry, err := drivers.ParseCatalogFile(target.Lua); err == nil {
		hosts = append(hosts, entry.HTTPHosts...)
	}
	for _, key := range []string{"url", "host"} {
		value, _ := target.Config[key].(string)
		if u, err := url.Parse(value); err == nil && u.Host != "" {
			hosts = append(hosts, u.Host)
		} else if value != "" {
			hosts = append(hosts, value)
		}
	}
	return hosts
}

func trialHTTPURLAllowed(u *url.URL, hosts []string) bool {
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	for _, host := range hosts {
		host = strings.TrimSpace(host)
		if name, targetPort, err := net.SplitHostPort(host); err == nil {
			if strings.EqualFold(u.Hostname(), name) && port == targetPort {
				return true
			}
		} else if strings.EqualFold(u.Hostname(), strings.Trim(host, "[]")) {
			return true
		}
	}
	return false
}

// trialConfiguredPorts lists the ports the device's configuration names: the
// port of its url, the scheme's port when the url names none, the port of its
// host, and a port key. Empty means the configuration names no port.
func trialConfiguredPorts(target config.Driver) map[string]bool {
	ports := map[string]bool{}
	if value, _ := target.Config["url"].(string); value != "" {
		if u, err := url.Parse(value); err == nil && u.Host != "" {
			ports[effectivePort(u)] = true
		}
	}
	if value, _ := target.Config["host"].(string); value != "" {
		if u, err := url.Parse(value); err == nil && u.Host != "" {
			ports[effectivePort(u)] = true
		} else if _, port, err := net.SplitHostPort(value); err == nil {
			ports[port] = true
		}
	}
	switch port := target.Config["port"].(type) {
	case string:
		if port != "" {
			ports[port] = true
		}
	case int, int64, float64, json.Number:
		ports[fmt.Sprint(port)] = true
	}
	return ports
}

// trialDefaultPorts are the ports a read URL may use when the configuration
// names none: the default port of each scheme and the port the driver
// documents in connection_defaults.
func trialDefaultPorts(target config.Driver) map[string]bool {
	ports := map[string]bool{}
	if entry, err := drivers.ParseCatalogFile(target.Lua); err == nil {
		switch port := entry.ConnectionDefaults["port"].(type) {
		case string:
			if port != "" {
				ports[port] = true
			}
		case int, int64, float64, json.Number:
			ports[fmt.Sprint(port)] = true
		}
	}
	return ports
}

// trialPortAllowed holds a read URL to the configured port. A configuration
// that names a host but no port means the scheme's own port, not any port.
func trialPortAllowed(u *url.URL, configured, defaults map[string]bool) bool {
	port := effectivePort(u)
	if len(configured) != 0 {
		return configured[port]
	}
	return port == effectivePort(&url.URL{Scheme: u.Scheme}) || defaults[port]
}

func effectivePort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func approvedTrialURLs(target config.Driver, choices []string) ([]string, error) {
	if len(choices) == 0 || len(choices) > maxTrialURLs {
		return nil, errors.New("Choose up to eight exact HTTP read URLs for this device.")
	}
	hosts := trialHTTPHosts(target)
	ports := trialConfiguredPorts(target)
	defaults := trialDefaultPorts(target)
	approved := make([]string, 0, len(choices))
	for _, choice := range choices {
		u, err := url.Parse(strings.TrimSpace(choice))
		if err != nil || len(choice) > 1024 || u.User != nil || u.Hostname() == "" || u.Fragment != "" ||
			(u.Scheme != "https" && u.Scheme != "http") || !trialHTTPURLAllowed(u, hosts) ||
			strings.Contains(u.Hostname(), "%") {
			return nil, errors.New("Each read URL must match the selected device's configured HTTP hosts and contain no login or fragment.")
		}
		if !trialPortAllowed(u, ports, defaults) {
			return nil, errors.New("Each read URL must use the port the device's configuration names, or the scheme's own port (80 or 443) when it names none.")
		}
		if target.Capabilities.HTTP.TLSPinSHA256 != "" && u.Scheme != "https" {
			return nil, errors.New("This device's certificate pin requires HTTPS.")
		}
		approved = append(approved, u.String())
	}
	return approved, nil
}

func trialHTTPClient(target config.Driver) (*http.Client, error) {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			for _, a := range addresses {
				if rejectUnsafeProbeIP(a.IP) != nil {
					return nil, errors.New("address is outside the driver test boundary")
				}
			}
			dialer := net.Dialer{Timeout: 4 * time.Second}
			for _, a := range addresses {
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(a.IP.String(), port))
				if err == nil {
					return conn, nil
				}
			}
			return nil, errors.New("could not connect to device")
		},
		TLSHandshakeTimeout: 4 * time.Second,
	}
	if value := strings.TrimSpace(target.Capabilities.HTTP.TLSPinSHA256); value != "" {
		pin, err := hex.DecodeString(strings.NewReplacer(":", "", " ", "").Replace(value))
		if err != nil || len(pin) != sha256.Size {
			return nil, errors.New("invalid device certificate pin")
		}
		transport.TLSClientConfig = &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true, // VerifyConnection requires the operator's exact pin.
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) != 0 {
					sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
					if subtle.ConstantTimeCompare(pin, sum[:]) == 1 {
						return nil
					}
				}
				return errors.New("the device certificate does not match the saved pin")
			},
		}
	}
	return &http.Client{
		Transport: transport,
		Timeout:   8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

func trialHTTPRead(ctx context.Context, client *http.Client, choices []string, deviceRead driverlab.DeviceRead) driverlab.DeviceAnswer {
	for _, choice := range choices {
		if choice != deviceRead.URL {
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, choice, nil)
		if err != nil {
			break
		}
		resp, err := client.Do(req)
		if err != nil {
			break
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, driverlab.MaxHardwareBody+1))
		if err != nil || len(body) > driverlab.MaxHardwareBody || resp.StatusCode >= 300 || resp.StatusCode < 200 {
			break
		}
		return driverlab.DeviceAnswer{Status: resp.StatusCode, Body: body}
	}
	return driverlab.DeviceAnswer{Failed: true}
}

func trialDriverConfig(target config.Driver, declared []string) map[string]any {
	scrubbed := make(map[string]any)
	for key, value := range target.Config {
		if isSensitiveKey(key) || isDriverSecretKey(key, declared) {
			continue
		}
		private := false
		for _, secret := range declared {
			if strings.EqualFold(secret, key) {
				private = true
				break
			}
		}
		if !private {
			// Probe inputs are scalar parameters. Do not copy nested
			// vendor session data or embedded URL credentials into the worker.
			switch x := value.(type) {
			case string:
				if v, err := url.Parse(x); err == nil && v.User == nil && !v.ForceQuery && v.RawQuery == "" {
					scrubbed[key] = value
				}
			case bool, int, int64, float64, json.Number:
				scrubbed[key] = value
			}
		}
	}
	return scrubbed
}

// labTopicAllowed limits an MQTT test to the device's own topics: one its
// configuration names exactly, one a configured filter such as `meter/+/power`
// or `meter/#` matches, or one below a topic set under a base or prefix key
// such as base_topic. A filter or base must name at least one level itself,
// so a test cannot read the whole broker.
func labTopicAllowed(target config.Driver, topic string) bool {
	for key, value := range target.Config {
		configured, ok := value.(string)
		configured = strings.TrimSpace(configured)
		key = strings.ToLower(key)
		if !ok || configured == "" || !strings.Contains(key, "topic") {
			continue
		}
		if topic == configured {
			return true
		}
		first, _, _ := strings.Cut(configured, "/")
		if first == "" || first == "+" || first == "#" {
			continue
		}
		if strings.ContainsAny(configured, "+#") {
			if driverlab.TopicMatches(configured, topic) {
				return true
			}
			continue
		}
		base := strings.TrimSuffix(configured, "/")
		if (strings.Contains(key, "base") || strings.Contains(key, "prefix")) && strings.HasPrefix(topic, base+"/") {
			return true
		}
	}
	return false
}

// labTest runs the draft once against the device, read-only, in the worker
// and answers with what it read, emitted and logged.
func (s *Server) labTest(w http.ResponseWriter, r *http.Request, assistant string, req labRequest) {
	l := s.driverLab
	l.mu.Lock()
	l.prune(time.Now())
	d := l.drafts[req.ID]
	if d == nil || d.owner != assistant || d.SHA256 != req.SHA256 {
		l.mu.Unlock()
		writeLabError(w, labError{http.StatusNotFound, labNotFound, "No draft with that ID and SHA-256. It may have expired or FTW may have restarted. Stage the source again."})
		return
	}
	target, found := s.configuredDriver(req.Device)
	protocol := s.labProtocol(target)
	var e *labError
	var urls []string
	switch {
	case d.State == "uploading":
		e = &labError{http.StatusConflict, labBusy, "Finish the upload first."}
	case l.testing:
		e = &labError{http.StatusConflict, labBusy, "Another driver test is running. Try again in a minute."}
	case !found:
		e = &labError{http.StatusNotFound, labNotFound, "No configured device has that name."}
	case !l.supported:
		e = &labError{http.StatusUnprocessableEntity, labUnsupported, "Read-only tests need FTW on Linux. Use trial instead."}
	case protocol == "":
		e = &labError{http.StatusUnprocessableEntity, labUnsupported, "FTW has no MQTT broker, Modbus host or HTTP permission to test this device with. Use trial instead."}
	case protocol == "mqtt" && (len(req.ReadURLs) != 0 || !driverlab.ValidTopic(req.Topic) || !labTopicAllowed(target, req.Topic)):
		e = &labError{http.StatusBadRequest, labInvalid, "An MQTT test needs one topic the device's configuration names, or one a configured filter or base topic covers."}
	case protocol == "modbus" && (len(req.ReadURLs) != 0 || req.Topic != ""):
		e = &labError{http.StatusBadRequest, labInvalid, "A Modbus test takes no topic or read URLs."}
	case protocol == "http":
		var err error
		if urls, err = approvedTrialURLs(target, req.ReadURLs); err != nil || req.Topic != "" {
			e = &labError{http.StatusBadRequest, labInvalid, "An HTTP test needs one to eight exact URLs on the device's configured hosts."}
		}
	}
	if e != nil {
		l.mu.Unlock()
		writeLabError(w, *e)
		return
	}
	l.testing, d.State, d.updated = true, "testing", time.Now()
	id, source := d.ID, d.source
	l.mu.Unlock()

	result, e := s.runLabTest(r, id, source, target, protocol, req.Topic, urls)

	l.mu.Lock()
	l.testing, d.State, d.updated = false, "ready", time.Now()
	if result != nil {
		d.Test = result
	}
	view := s.labView(d, false)
	l.mu.Unlock()
	if e != nil {
		slog.Warn("assistant driver test did not finish", "assistant", assistant, "device", target.Name, "draft", id, "sha256", req.SHA256, "err", e.message)
		writeLabError(w, *e)
		return
	}
	slog.Info("assistant ran a read-only driver test", "assistant", assistant, "device", target.Name, "draft", id, "sha256", req.SHA256, "passed", result.Passed, "problem", result.Problem)
	writeJSON(w, http.StatusOK, view)
}

// labTestView is the result of one read-only test.
type labTestView struct {
	Device      string              `json:"device"`
	Protocol    string              `json:"protocol"`
	Passed      bool                `json:"passed"`
	DeviceReads int                 `json:"device_reads"`
	ObservedMS  int64               `json:"observed_at_ms,omitempty"`
	Readings    []driverlab.Reading `json:"readings,omitempty"`
	Metrics     []driverlab.Metric  `json:"metrics,omitempty"`
	Problem     string              `json:"problem,omitempty"`
	Message     string              `json:"message,omitempty"`
	Error       string              `json:"error,omitempty"`
	Line        int                 `json:"line,omitempty"`
	Logs        []driverlab.LogLine `json:"logs,omitempty"`
}

var labProblems = map[string]string{
	"load":              "The Lua source did not load.",
	"init":              "driver_init failed.",
	"poll":              "driver_poll failed.",
	"no_reading":        "The device answered, but the draft emitted no reading in three polls.",
	"no_device_read":    "The draft made no successful read from the device.",
	"read_timeout":      "A device read did not answer within 8 seconds.",
	"no_message":        "No new message arrived on the topic within 20 seconds. Make the device publish, then test again.",
	"message_too_large": "The message on the topic is larger than 16 KiB.",
}

func (s *Server) runLabTest(r *http.Request, id, source string, target config.Driver, protocol, topic string, urls []string) (*labTestView, *labError) {
	ctx := r.Context()
	view := &labTestView{Device: target.Name, Protocol: protocol}
	problem := func(code string) (*labTestView, *labError) {
		view.Problem, view.Message = code, labProblems[code]
		return view, nil
	}
	allowed := func() bool { return setupWriteCheck(r)() == nil }
	input := driverlab.HardwareInput{Source: source, Protocol: protocol, Config: trialDriverConfig(target, s.labDeclaredSecrets(target)), Topic: topic}
	var read func(context.Context, driverlab.DeviceRead) driverlab.DeviceAnswer
	switch protocol {
	case "modbus":
		conf := *target.EffectiveModbus()
		conf.AllowUnverifiedLocal = target.Capabilities.AllowUnverifiedLocal
		if err := rejectUnsafeProbeHost(conf.Host); err != nil {
			return nil, &labError{http.StatusUnprocessableEntity, labUnsupported, "The device's Modbus host is outside what a test may reach."}
		}
		modbus, err := s.deps.DriverModbusFactory("__lab_"+id, &conf)
		if err != nil {
			return nil, &labError{http.StatusBadGateway, labFailed, "FTW could not open the device's Modbus connection."}
		}
		defer modbus.Close()
		// driverlab bounds each read with its own deadline; this client
		// takes no context.
		read = func(_ context.Context, r driverlab.DeviceRead) driverlab.DeviceAnswer {
			if r.Count == 0 || r.Count > 125 || (r.Kind != drivers.ModbusHolding && r.Kind != drivers.ModbusInput) {
				return driverlab.DeviceAnswer{Failed: true}
			}
			values, err := modbus.Read(r.Address, r.Count, r.Kind)
			if err != nil || len(values) != int(r.Count) {
				return driverlab.DeviceAnswer{Failed: true}
			}
			return driverlab.DeviceAnswer{Registers: values}
		}
	case "http":
		client, err := trialHTTPClient(target)
		if err != nil {
			return nil, &labError{http.StatusUnprocessableEntity, labUnsupported, "FTW could not prepare the device's HTTP connection."}
		}
		defer client.CloseIdleConnections()
		for _, choice := range urls {
			u, _ := url.Parse(choice)
			input.HTTPHosts = append(input.HTTPHosts, u.Host)
		}
		read = func(ctx context.Context, r driverlab.DeviceRead) driverlab.DeviceAnswer {
			return trialHTTPRead(ctx, client, urls, r)
		}
	case "mqtt":
		conf := *target.EffectiveMQTT()
		broker, err := s.deps.DriverMQTTFactory("__lab_"+id, &conf)
		if err != nil {
			return nil, &labError{http.StatusBadGateway, labFailed, "FTW could not connect to the device's MQTT broker."}
		}
		defer broker.Close()
		if err := broker.Subscribe(topic); err != nil {
			return nil, &labError{http.StatusBadGateway, labFailed, "The MQTT broker refused the subscription."}
		}
		payload, code := waitLabMessage(ctx, broker, topic)
		if code != "" {
			if !allowed() {
				return nil, &labError{http.StatusForbidden, labAccessEnded, "Setup access ended during the test."}
			}
			return problem(code)
		}
		read = func(_ context.Context, r driverlab.DeviceRead) driverlab.DeviceAnswer {
			if r.Topic != topic {
				return driverlab.DeviceAnswer{Failed: true}
			}
			return driverlab.DeviceAnswer{Body: payload}
		}
	}
	if !allowed() {
		return nil, &labError{http.StatusForbidden, labAccessEnded, "Setup access ended during the test."}
	}
	result, err := s.driverLab.hardware(ctx, input, func(ctx context.Context, request driverlab.DeviceRead) driverlab.DeviceAnswer {
		if !allowed() {
			return driverlab.DeviceAnswer{Failed: true}
		}
		return read(ctx, request)
	})
	if !allowed() {
		return nil, &labError{http.StatusForbidden, labAccessEnded, "Setup access ended during the test."}
	}
	if errors.Is(err, driverlab.ErrReadTimeout) {
		return problem("read_timeout")
	}
	if err != nil {
		// The reply stays general; the box's log keeps the cause, so the
		// owner and an assistant with diagnostics can see why.
		slog.Warn("driver test worker failed", "device", target.Name, "draft", id, "err", err)
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, &labError{http.StatusGatewayTimeout, labFailed, fmt.Sprintf("FTW's Lua test did not finish within %d seconds. Try once more; if it happens again, the draft may loop or the device may answer slowly. The box's log names the cause.", int(driverlab.HardwareTimeout/time.Second))}
		}
		return nil, &labError{http.StatusBadGateway, labFailed, "FTW's Lua test worker stopped before it gave a result. Try once more; if it happens again, the draft may use too much memory. The box's log names the cause."}
	}
	secrets := s.labSecretValues(target)
	view.DeviceReads, view.ObservedMS = result.Reads, result.LastReadMS
	view.Readings, view.Line = result.Readings, result.Line
	for _, m := range result.Metrics {
		if metric, ok := labMetric(m.Name, m.Value, m.Unit, secrets); ok {
			view.Metrics = append(view.Metrics, metric)
		}
	}
	// The worker cut its lines before FTW could mask them.
	view.Error = driverlab.Clip(maskLabCut(result.Error, driverlab.MaxErrorBytes, secrets), driverlab.MaxErrorBytes)
	for _, line := range result.Logs {
		line.Message = driverlab.Clip(maskLabCut(line.Message, driverlab.MaxLogBytes, secrets), driverlab.MaxLogBytes)
		view.Logs = append(view.Logs, line)
	}
	if result.Problem != "" {
		return problem(result.Problem)
	}
	view.Passed = true
	return view, nil
}

// waitLabMessage waits for one fresh message on topic. A retained message is
// old news from the broker and does not count.
func waitLabMessage(ctx context.Context, broker drivers.MQTTCap, topic string) ([]byte, string) {
	deadline := time.NewTimer(labMQTTWait)
	defer deadline.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, "no_message"
		case <-deadline.C:
			return nil, "no_message"
		case <-ticker.C:
			for _, msg := range broker.PopMessages() {
				if msg.Topic != topic || msg.Retained {
					continue
				}
				if len(msg.Payload) > driverlab.MaxSampleBytes {
					return nil, "message_too_large"
				}
				return []byte(msg.Payload), ""
			}
		}
	}
}
