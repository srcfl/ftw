package telemetry

import (
	"testing"
	"time"
)

const brokerDown = "MQTT broker 192.168.1.50:1883: not authorised"

// A CTEK hybrid keeps emitting over Modbus while its broker refuses it. The
// owner sees degraded with the reason; control and freshness still follow
// the readings.
func TestALinkDownPastItsGraceShowsDegradedWhileReadingsStayLive(t *testing.T) {
	s := NewStore()
	s.EnsureDriverHealth("ctek")
	s.RecordDriverSuccess("ctek")
	now := time.Now()
	s.SetDriverLink("ctek", true, now.Add(-LinkGrace-time.Second), brokerDown)
	s.RecordDriverSuccess("ctek") // the next Modbus emit

	h := s.DriverHealth("ctek")
	if got := h.ShownStatus(now); got != StatusDegraded {
		t.Errorf("shown status = %v, want degraded", got)
	}
	if got := h.ShownError(now); got != brokerDown {
		t.Errorf("shown error = %q, want %q", got, brokerDown)
	}
	if h.Status != StatusOk || h.LastError != "" {
		t.Errorf("emit status = %v %q; the link must not touch it", h.Status, h.LastError)
	}
	if !h.IsOnline() || !h.TelemetryLive() || !h.CanControl() {
		t.Error("a down broker changed what control and freshness see")
	}

	s.SetDriverLink("ctek", false, now, "")
	h = s.DriverHealth("ctek")
	if got := h.ShownStatus(now); got != StatusOk {
		t.Errorf("status after the broker came back = %v, want ok", got)
	}
	if got := h.ShownError(now); got != "" {
		t.Errorf("error after the broker came back = %q, want none", got)
	}
}

func TestALinkDownWithinItsGraceShowsNothing(t *testing.T) {
	s := NewStore()
	s.RecordDriverSuccess("ctek")
	now := time.Now()
	s.SetDriverLink("ctek", true, now.Add(-LinkGrace+time.Second), brokerDown)
	h := s.DriverHealth("ctek")
	if h.ShownStatus(now) != StatusOk || h.ShownError(now) != "" {
		t.Errorf("a broker restart showed: %v %q", h.ShownStatus(now), h.ShownError(now))
	}
	if h.ShownStatus(now.Add(2*time.Second)) != StatusDegraded {
		t.Error("the grace did not end")
	}
}

func TestShownStatusKeepsOfflineAndJoinsBothErrors(t *testing.T) {
	s := NewStore()
	s.EnsureDriverHealth("ferroamp")
	now := time.Now()
	s.SetDriverLink("ferroamp", true, now.Add(-time.Minute), "MQTT broker 10.0.0.2:1883: connection refused")
	s.DriverHealthMut("ferroamp").RecordError("no data")
	s.DriverHealthMut("ferroamp").SetOffline()
	h := s.DriverHealth("ferroamp")
	if got := h.ShownStatus(now); got != StatusOffline {
		t.Errorf("shown status = %v, want offline to stay offline", got)
	}
	if got, want := h.ShownError(now), "MQTT broker 10.0.0.2:1883: connection refused; no data"; got != want {
		t.Errorf("shown error = %q, want %q", got, want)
	}
}

// The link watch runs on the MQTT client's goroutines. A report that lands
// after the driver was removed must not bring its card back.
func TestSetDriverLinkCreatesNoRecord(t *testing.T) {
	s := NewStore()
	s.SetDriverLink("gone", true, time.Now(), brokerDown)
	if h := s.DriverHealth("gone"); h != nil {
		t.Fatalf("a late link report created %+v", h)
	}
}
