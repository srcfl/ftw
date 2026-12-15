package notifications

import (
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

func calibrationHealth(at time.Time, calibrating bool) map[string]telemetry.DriverHealth {
	return map[string]telemetry.DriverHealth{
		"pixii": {Name: "pixii", LastSuccess: &at, TickCount: 10, Calibrating: calibrating},
		"meter": {Name: "meter", LastSuccess: &at, TickCount: 10},
	}
}

// While a Pixii calibrates it takes no command, and charged at 9 kW on a
// site whose owner had set 7 kW. The owner hears it once, when it starts,
// also with rules saved before the type existed.
func TestBatteryCalibrationIsToldOnceWhenItStarts(t *testing.T) {
	pub := &fakePub{}
	svc, clk := newSvc(baseCfg(), pub)
	svc.Observe(calibrationHealth(clk.now(), false))
	if n := len(pub.Messages()); n != 0 {
		t.Fatalf("no calibration, %d messages", n)
	}
	for range 3 {
		clk.advance(5 * time.Second)
		svc.Observe(calibrationHealth(clk.now(), true))
	}
	msgs := pub.Messages()
	if len(msgs) != 1 {
		t.Fatalf("%d messages for one calibration, want 1", len(msgs))
	}
	m := msgs[0]
	if m.Title != "FTW: pixii is calibrating" || m.Priority != 4 ||
		!strings.Contains(m.Body, "does not follow FTW's limits") || !strings.Contains(m.Body, "maximum charge power") {
		t.Fatalf("message = %+v", m)
	}

	// It ends; a flicker within the hour is the same calibration.
	clk.advance(5 * time.Hour)
	svc.Observe(calibrationHealth(clk.now(), false))
	clk.advance(5 * time.Second)
	svc.Observe(calibrationHealth(clk.now(), true))
	if n := len(pub.Messages()); n != 2 {
		t.Fatalf("next calibration gave %d messages in all, want 2", n)
	}
	clk.advance(10 * time.Second)
	svc.Observe(calibrationHealth(clk.now(), false))
	clk.advance(10 * time.Second)
	svc.Observe(calibrationHealth(clk.now(), true))
	if n := len(pub.Messages()); n != 2 {
		t.Fatalf("a status that flickered gave %d messages in all, want 2", n)
	}
}

func TestBatteryCalibrationNoticeCanBeTurnedOff(t *testing.T) {
	cfg := baseCfg()
	cfg.Events = append(cfg.Events, config.NotificationRule{Type: EventBatteryCalibrating, Enabled: false})
	pub := &fakePub{}
	svc, clk := newSvc(cfg, pub)
	svc.Observe(calibrationHealth(clk.now(), true))
	if n := len(pub.Messages()); n != 0 {
		t.Fatalf("turned-off notice sent %d messages", n)
	}
}
