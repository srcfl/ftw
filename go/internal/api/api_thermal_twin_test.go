package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/heattwin"
	"github.com/srcfl/ftw/go/internal/telemetry"
	"github.com/srcfl/ftw/go/internal/thermaltwin"
)

type twinTele struct{}

func (twinTele) LatestMetric(string, string) (float64, time.Time, bool) { return 0, time.Time{}, false }

func getThermalTwins(t *testing.T, srv *Server) map[string]json.RawMessage {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/thermal/twins", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/thermal/twins = %d, body %s", rec.Code, rec.Body.String())
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

// Every answer says shadow, whether or not twins exist, so no reader can
// take a trusted twin for one that steers anything.
func TestThermalTwinsAreAlwaysMarkedShadow(t *testing.T) {
	got := getThermalTwins(t, New(&Deps{}))
	if string(got["shadow"]) != "true" || string(got["enabled"]) != "false" || string(got["twins"]) != "[]" {
		t.Errorf("without a service = %v", got)
	}

	svc := thermaltwin.NewService(nil, twinTele{})
	svc.SetZones([]thermaltwin.Zone{{Key: "wiser/room_temp_c", SensorDriver: "wiser", SensorMetric: "room_temp_c"}}, true)
	svc.Tick(time.Now())
	got = getThermalTwins(t, New(&Deps{ThermalTwin: svc}))
	if string(got["shadow"]) != "true" || string(got["enabled"]) != "true" {
		t.Errorf("with a service = %v", got)
	}
	var twins []thermaltwin.ZoneStatus
	if err := json.Unmarshal(got["twins"], &twins); err != nil {
		t.Fatal(err)
	}
	if len(twins) != 1 || twins[0].Key != "wiser/room_temp_c" || twins[0].Status != thermaltwin.StatusNoHeatInput {
		t.Errorf("twins = %+v", twins)
	}
}

// The common heat model adds its zones beside the twins, and leaves the answer
// as it was in a house without one.
func TestHeatTwinZonesOnlyWhereSetUp(t *testing.T) {
	off := &heattwin.Service{Dir: t.TempDir(), Tele: twinTele{}}
	off.Start(t.Context())
	defer off.Stop()
	if got := getThermalTwins(t, New(&Deps{HeatTwin: off})); got["zones"] != nil {
		t.Errorf("without a spec = %v", got)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "heat-twin.json"), []byte(`{"floors":[{"driver":"b","name":"Bath"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	on := &heattwin.Service{Dir: dir, Tele: twinTele{}}
	on.Start(t.Context())
	defer on.Stop()
	for at := time.Now(); time.Since(at) < 5*time.Second; time.Sleep(10 * time.Millisecond) {
		if z, _ := on.Snapshot(); len(z) > 0 {
			break
		}
	}
	got := getThermalTwins(t, New(&Deps{HeatTwin: on}))
	var zones []heattwin.Zone
	if err := json.Unmarshal(got["zones"], &zones); err != nil || len(zones) != 2 {
		t.Fatalf("zones = %s", got["zones"])
	}
	if string(got["shadow"]) != "true" || string(got["twins"]) != "[]" {
		t.Errorf("got %v", got)
	}
}

// A house with heating and no heat-twin.json is shown one to start from.
func TestHeatTwinIsSuggestedFromTheDrivers(t *testing.T) {
	off := &heattwin.Service{Dir: t.TempDir(), Tele: twinTele{}}
	tel := telemetry.NewStore()
	if got := getThermalTwins(t, New(&Deps{HeatTwin: off, Tel: tel})); got["suggested"] != nil {
		t.Errorf("without heating = %s", got["suggested"])
	}
	for _, m := range []string{"room_temp_c", "floor_temp_c", "hp_power_w"} {
		tel.EmitMetric("bath", m, 21, "", "", "")
	}
	tel.DriverHealthMut("bath").RecordSuccess()
	var got heattwin.Suggestion
	if err := json.Unmarshal(getThermalTwins(t, New(&Deps{HeatTwin: off, Tel: tel}))["suggested"], &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Spec.Floors) != 1 || got.Spec.Floors[0].Driver != "bath" {
		t.Errorf("suggested %+v", got)
	}
}
