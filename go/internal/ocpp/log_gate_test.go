package ocpp

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/lorenzodonini/ocpp-go/ocpp1.6/smartcharging"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

func TestLogGateWritesChangesAndAHeartbeat(t *testing.T) {
	var g logGate
	start := time.Now()
	if lvl, _ := g.level("a", "Rejected", start); lvl != slog.LevelInfo {
		t.Fatalf("first line at %v, want Info", lvl)
	}
	for i := 1; i <= 5; i++ {
		if lvl, _ := g.level("a", "Rejected", start.Add(time.Duration(i)*2*time.Second)); lvl != slog.LevelDebug {
			t.Fatalf("repeat %d at %v, want Debug", i, lvl)
		}
	}
	if lvl, _ := g.level("b", "Rejected", start.Add(12*time.Second)); lvl != slog.LevelInfo {
		t.Fatalf("another charger's first line at %v, want Info", lvl)
	}
	if lvl, held := g.level("a", "NotSupported", start.Add(14*time.Second)); lvl != slog.LevelInfo || held != 5 {
		t.Fatalf("a changed status at %v with %d held back, want Info with 5", lvl, held)
	}
	if lvl, _ := g.level("a", "NotSupported", start.Add(16*time.Second)); lvl != slog.LevelDebug {
		t.Fatalf("repeat after the change at %v, want Debug", lvl)
	}
	if lvl, held := g.level("a", "NotSupported", start.Add(14*time.Second+repeatLogEvery)); lvl != slog.LevelInfo || held != 1 {
		t.Fatalf("after %v at %v with %d held back, want Info with 1", repeatLogEvery, lvl, held)
	}
}

// A charger that refuses connector 0 is commanded on every control tick. The
// refusal and the limit are logged once at Info, not once a tick.
func TestRepeatedLimitIsLoggedOnce(t *testing.T) {
	logs := captureLog(t)
	port, srv := startServer(t, telemetry.NewStore(), "garage")
	_, fake, _ := connectCharger(t, srv, port, "garage")
	fake.mu.Lock()
	fake.statusFn = func(req *smartcharging.SetChargingProfileRequest) smartcharging.ChargingProfileStatus {
		if req.ConnectorId == 0 {
			return smartcharging.ChargingProfileStatusRejected
		}
		return smartcharging.ChargingProfileStatusAccepted
	}
	fake.mu.Unlock()

	for i := 0; i < 5; i++ {
		if err := srv.Command(context.Background(), "garage", setCurrent11kW(t)); err != nil {
			t.Fatalf("set current %d: %v", i, err)
		}
	}
	out := logs.String()
	if n := strings.Count(out, "refused a charge-point-wide profile"); n != 1 {
		t.Errorf("refusal logged %d times at Info, want once:\n%s", n, out)
	}
	if n := strings.Count(out, "charging limit applied"); n != 1 {
		t.Errorf("limit logged %d times at Info, want once:\n%s", n, out)
	}
	pause := mustPayload(t, map[string]any{"action": "ev_pause"})
	if err := srv.Command(context.Background(), "garage", pause); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if n := strings.Count(logs.String(), "charging limit applied"); n != 2 {
		t.Errorf("a pause was not logged at Info: %d limit lines", n)
	}
}
