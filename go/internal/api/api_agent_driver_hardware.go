package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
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

func approvedTrialURLs(target config.Driver, choices []string) ([]string, error) {
	if len(choices) == 0 || len(choices) > maxTrialURLs {
		return nil, errors.New("Choose up to eight exact HTTP read URLs for this device.")
	}
	hosts := trialHTTPHosts(target)
	approved := make([]string, 0, len(choices))
	for _, choice := range choices {
		u, err := url.Parse(strings.TrimSpace(choice))
		if err != nil || len(choice) > 1024 || u.User != nil || u.Hostname() == "" || u.Fragment != "" ||
			(u.Scheme != "https" && u.Scheme != "http") || !trialHTTPURLAllowed(u, hosts) ||
			strings.Contains(u.Hostname(), "%") {
			return nil, errors.New("Each read URL must match the selected device's configured HTTP hosts and contain no login or fragment.")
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

func trialDriverConfig(target config.Driver) map[string]any {
	scrubbed := make(map[string]any)
	var declared []string
	if entry, err := drivers.ParseCatalogFile(target.Lua); err == nil {
		declared = entry.ConfigSecrets
	}
	for key, value := range target.Config {
		if isSensitiveKey(key) {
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

func (s *Server) runHardwareDraft(ctx context.Context, d *labDraft, target config.Driver, protocol string, choices []string, authorize func() error) {
	proof := &labProbe{Target: target.Name, Input: "live_" + protocol, fingerprint: labTargetFingerprint(target)}
	l := s.driverLab
	finish := func(state, message string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if ctx.Err() != nil {
			state, message, proof = "failed", "The owner stopped this test or its permission expired.", nil
		}
		d.cancel()
		d.cancel = nil
		d.State, d.Error, d.Probe, d.updated = state, message, proof, time.Now()
	}

	input := driverlab.HardwareInput{Source: d.source, Protocol: protocol, Config: trialDriverConfig(target)}
	var read func(context.Context, driverlab.DeviceRead) driverlab.DeviceAnswer
	switch protocol {
	case "modbus":
		conf := *target.EffectiveModbus()
		conf.AllowUnverifiedLocal = target.Capabilities.AllowUnverifiedLocal
		if err := rejectUnsafeProbeHost(conf.Host); err != nil {
			finish("failed", "The Modbus connection is outside the allowed test boundary.")
			return
		}
		cap, err := s.deps.DriverModbusFactory("__lab_"+d.ID, &conf)
		if err != nil {
			finish("failed", "FTW could not open the configured Modbus connection.")
			return
		}
		defer cap.Close()
		read = func(_ context.Context, r driverlab.DeviceRead) driverlab.DeviceAnswer {
			if r.Count == 0 || r.Count > 125 || (r.Kind != drivers.ModbusHolding && r.Kind != drivers.ModbusInput) {
				return driverlab.DeviceAnswer{Failed: true}
			}
			values, err := cap.Read(r.Address, r.Count, r.Kind)
			if err != nil || len(values) != int(r.Count) {
				return driverlab.DeviceAnswer{Failed: true}
			}
			return driverlab.DeviceAnswer{Registers: values}
		}
	case "http":
		client, err := trialHTTPClient(target)
		if err != nil {
			finish("failed", "FTW could not prepare the saved HTTP connection.")
			return
		}
		defer client.CloseIdleConnections()
		for _, choice := range choices {
			u, _ := url.Parse(choice)
			input.HTTPHosts = append(input.HTTPHosts, u.Host)
		}
		read = func(ctx context.Context, r driverlab.DeviceRead) driverlab.DeviceAnswer {
			return trialHTTPRead(ctx, client, choices, r)
		}
	}

	allowed := func() bool {
		current, found := s.configuredDriver(target.Name)
		return ctx.Err() == nil && found && labTargetFingerprint(current) == proof.fingerprint &&
			(authorize == nil || authorize() == nil)
	}
	if !allowed() || read == nil {
		finish("failed", "The selected connection or the assistant's access changed.")
		return
	}
	result, err := l.hardware(ctx, input, func(ctx context.Context, readRequest driverlab.DeviceRead) driverlab.DeviceAnswer {
		if !allowed() {
			return driverlab.DeviceAnswer{Failed: true}
		}
		answer := read(ctx, readRequest)
		if !answer.Failed {
			proof.ObservedMS = time.Now().UnixMilli()
		}
		return answer
	})
	if !allowed() {
		proof = nil
		finish("failed", "The selected connection or the assistant's access changed.")
		return
	}
	if err != nil {
		finish("failed", "The isolated FTW Lua worker could not finish this hardware test.")
		return
	}
	proof.Runtime, proof.DeviceReads = "ftw_lua", result.Reads
	if result.Reads == 0 {
		finish("failed", "No successful read from the selected device. Check the connection and the draft's read calls.")
		return
	}
	proof.Readings, proof.Metrics = result.Readings, result.Metrics
	switch {
	case result.Problem != "" || (len(result.Readings) == 0 && len(result.Metrics) == 0):
		finish("failed", "The device answered, but the Lua draft did not emit a reading. Check its initialization and poll.")
	default:
		finish("passed", "")
	}
}
