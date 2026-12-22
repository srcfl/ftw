package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/loadmodel"
	"github.com/srcfl/ftw/go/internal/localzone"
	"github.com/srcfl/ftw/go/internal/modelstate"
	"github.com/srcfl/ftw/go/internal/telemetry"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/state"
)

func TestForecastRevisionComponentsIdentifyLearningInputs(t *testing.T) {
	baseSite := forecastSite{Meter: "meter", Timezone: "Europe/Stockholm", Options: telemetry.ForecastOptions{ExpectedFlows: []telemetry.ForecastFlow{{Driver: "meter", DerType: telemetry.DerMeter}}}}
	baseWeather := &config.Weather{Provider: "open_meteo", Latitude: 59, Longitude: 18}
	baseDrivers := []config.Driver{{Name: "meter", Lua: "drivers/meter.lua", IsSiteMeter: true, Config: map[string]any{"scale": 1.0}}}
	baseScripts := map[string]string{"meter": "digest-a"}
	baseIDs := map[string]string{"meter": "meter:serial-a"}
	_, baseParts, err := forecastRevisionOfWithComponents(baseSite, baseWeather, baseDrivers, baseScripts)
	if err != nil {
		t.Fatal(err)
	}
	components := func(site forecastSite, weather *config.Weather, drivers []config.Driver, scripts map[string]string, ids map[string]string) []string {
		t.Helper()
		_, parts, err := forecastRevisionOfWithComponents(site, weather, drivers, scripts)
		if err != nil {
			t.Fatal(err)
		}
		return changedForecastLearningComponents(baseParts, parts, baseIDs, ids)
	}
	tests := []struct {
		name string
		want string
		edit func() (forecastSite, *config.Weather, []config.Driver, map[string]string, map[string]string)
	}{
		{
			name: "meter",
			want: "meter",
			edit: func() (forecastSite, *config.Weather, []config.Driver, map[string]string, map[string]string) {
				site := baseSite
				site.Meter = "meter-2"
				return site, baseWeather, baseDrivers, baseScripts, baseIDs
			},
		},
		{
			name: "options",
			want: "options",
			edit: func() (forecastSite, *config.Weather, []config.Driver, map[string]string, map[string]string) {
				site := baseSite
				site.Options.HouseholdInvalidReason = "test"
				return site, baseWeather, baseDrivers, baseScripts, baseIDs
			},
		},
		{
			name: "weather",
			want: "weather",
			edit: func() (forecastSite, *config.Weather, []config.Driver, map[string]string, map[string]string) {
				weather := *baseWeather
				weather.Latitude++
				return baseSite, &weather, baseDrivers, baseScripts, baseIDs
			},
		},
		{
			name: "driver entry",
			want: "driver_entry:meter",
			edit: func() (forecastSite, *config.Weather, []config.Driver, map[string]string, map[string]string) {
				drivers := append([]config.Driver(nil), baseDrivers...)
				drivers[0].Config = map[string]any{"scale": 2.0}
				return baseSite, baseWeather, drivers, baseScripts, baseIDs
			},
		},
		{
			name: "script digest",
			want: "driver_script_digest:meter",
			edit: func() (forecastSite, *config.Weather, []config.Driver, map[string]string, map[string]string) {
				return baseSite, baseWeather, baseDrivers, map[string]string{"meter": "digest-b"}, baseIDs
			},
		},
		{
			name: "device identity",
			want: "device_identity:meter",
			edit: func() (forecastSite, *config.Weather, []config.Driver, map[string]string, map[string]string) {
				return baseSite, baseWeather, baseDrivers, baseScripts, map[string]string{"meter": "meter:serial-b"}
			},
		},
		{
			name: "timezone",
			want: "timezone",
			edit: func() (forecastSite, *config.Weather, []config.Driver, map[string]string, map[string]string) {
				site := baseSite
				site.Timezone = "UTC"
				return site, baseWeather, baseDrivers, baseScripts, baseIDs
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			site, weather, drivers, scripts, ids := tt.edit()
			got := components(site, weather, drivers, scripts, ids)
			if len(got) != 1 || got[0] != tt.want {
				t.Fatalf("changed components = %v, want [%s]", got, tt.want)
			}
		})
	}
}

func TestForecastLearningRevisionChangeLogsComponents(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	script := filepath.Join(t.TempDir(), "meter.lua")
	if err := os.WriteFile(script, []byte("meter v1"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Drivers: []config.Driver{{Name: "meter", Lua: script, IsSiteMeter: true}},
		Weather: &config.Weather{Provider: "open_meteo", Latitude: 59, Longitude: 18},
	}
	identity := "meter:serial-a"
	site := newForecastSiteConfig(st)
	site.identity = func(string) (string, bool) { return identity, true }
	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})))
	defer slog.SetDefault(previousLogger)

	site.Configure(cfg, nil)
	first := site.Snapshot()
	if first.IdentityPending || first.LearningRevision == "" {
		t.Fatal("initial identity did not bind")
	}
	var receipt forecastIdentityReceipt
	raw, ok := st.LoadConfig(forecastIdentityReceiptKey)
	if !ok || json.Unmarshal([]byte(raw), &receipt) != nil || len(receipt.Components) == 0 {
		t.Fatal("confirmed identity receipt did not persist revision components")
	}
	receipt.Components = nil
	encoded, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveConfig(forecastIdentityReceiptKey, string(encoded)); err != nil {
		t.Fatal(err)
	}
	// Receipts written before this diagnostic had no component fingerprints.
	// Capture the current baseline at startup, without changing the revision.
	site = newForecastSiteConfig(st)
	site.identity = func(string) (string, bool) { return identity, true }
	site.Configure(cfg, nil)
	if got := site.Snapshot().LearningRevision; got != first.LearningRevision {
		t.Fatal("adding component diagnostics changed the existing learning revision")
	}
	if raw, ok := st.LoadConfig(forecastIdentityReceiptKey); !ok || json.Unmarshal([]byte(raw), &receipt) != nil || len(receipt.Components) == 0 {
		t.Fatal("legacy identity receipt did not gain revision components")
	}

	logs.Reset()
	if err := os.WriteFile(script, []byte("meter v2"), 0600); err != nil {
		t.Fatal(err)
	}
	site.Configure(cfg, nil)
	if got := site.Snapshot().LearningRevision; got == first.LearningRevision {
		t.Fatal("diagnostics changed the existing script-digest reset behavior")
	}
	if got := logs.String(); !strings.Contains(got, "forecast learning revision changed") || !strings.Contains(got, "driver_script_digest:meter") {
		t.Fatalf("script change log = %q, want driver_script_digest:meter", got)
	}

	logs.Reset()
	identity = "meter:serial-b"
	site.RefreshIdentity(time.Now())
	if got := logs.String(); !strings.Contains(got, "device_identity:meter") {
		t.Fatalf("device replacement log = %q, want device_identity:meter", got)
	}
}

func TestForecastSiteSeparatesLearningAndEvaluationRevisions(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	script := filepath.Join(t.TempDir(), "meter.lua")
	if err := os.WriteFile(script, []byte("first measurement code"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Drivers: []config.Driver{{Name: "meter", Lua: script, IsSiteMeter: true, Config: map[string]any{"scale": 1.0}}}, Weather: &config.Weather{Provider: "open_meteo", Latitude: 59, Longitude: 18}}
	s := newForecastSiteConfig(st)
	s.Configure(cfg, nil)
	first := s.Snapshot()
	if first.HasPVScale || forecastRatedPVW(cfg.Weather) != 0 {
		t.Fatal("unknown PV capacity became a guessed rating")
	}
	s.engineVersion = "another-worker-build"
	s.Configure(cfg, nil)
	build := s.Snapshot()
	if build.LearningRevision != first.LearningRevision || build.Revision == first.Revision {
		t.Fatal("worker build must change evaluation cohort, not learned site binding")
	}

	annual := 14000.0
	noEV := false
	cfg.ForecastPriors = &config.ForecastPriors{AnnualKWh: &annual, AnnualBasis: "total_consumption", IncludesEV: &noEV}
	cfg.Weather.PVTiltDeg = 30
	cfg.Weather.HeatingWPerDegC = 180
	cfg.ForecastPriors.IncludesHeating = &noEV
	s.Configure(cfg, nil)
	prior := s.Snapshot()
	if base, _ := s.AnnualPrior(); prior.LearningRevision != build.LearningRevision || prior.Revision == build.Revision || base != annual {
		t.Fatal("owner estimates must change predictions without discarding measured learning")
	}
	cfg.ForecastPriors.Source = "corrected source label"
	s.Configure(cfg, nil)
	if s.Snapshot().Revision != prior.Revision {
		t.Fatal("source note reset prediction calibration")
	}
	cfg.Drivers[0].Config["scale"] = 2.0
	s.Configure(cfg, nil)
	scaled := s.Snapshot()
	if scaled.LearningRevision == build.LearningRevision {
		t.Fatal("meter scaling retained old learned state")
	}
	if err := os.WriteFile(script, []byte("changed measurement code"), 0600); err != nil {
		t.Fatal(err)
	}
	s.Configure(cfg, nil)
	if s.Snapshot().LearningRevision == scaled.LearningRevision {
		t.Fatal("changed measurement code retained old learned state")
	}
	copy := s.Snapshot()
	copy.Options.ExpectedFlows[0].Driver = "mutated"
	if s.Snapshot().Options.ExpectedFlows[0].Driver == "mutated" {
		t.Fatal("site snapshot aliases expected flows")
	}
	cfg.Weather.Latitude = math.NaN()
	s.Configure(cfg, nil)
	if s.Snapshot().HasLocation || s.Snapshot().Options.HouseholdInvalidReason == "" {
		t.Fatal("unserializable configuration remained qualified")
	}
}

func TestForecastScriptDigestUsesExactResolvedBytes(t *testing.T) {
	p := filepath.Join(t.TempDir(), "driver.lua")
	data := []byte("return true\n")
	if err := os.WriteFile(p, data, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := forecastScriptDigest(p)
	want := sha256.Sum256(data)
	if err != nil || got != hex.EncodeToString(want[:]) {
		t.Fatalf("digest=%s err=%v", got, err)
	}
	for _, invalid := range []string{"driver.lua", filepath.Dir(p), p + ".missing"} {
		if _, err := forecastScriptDigest(invalid); err == nil {
			t.Fatalf("invalid path accepted: %s", invalid)
		}
	}
	if err := os.WriteFile(p, make([]byte, (1<<20)+1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := forecastScriptDigest(p); err == nil {
		t.Fatal("unbounded driver source accepted")
	}
}

func TestForecastLiveIdentityDelayedSerialRestartAndReplacement(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := &config.Config{Drivers: []config.Driver{{Name: "meter", IsSiteMeter: true}}}
	// The historical row is deliberately stale; it cannot bind this process.
	_, _ = st.RegisterDevice(state.Device{DriverName: "meter", Make: "vendor", Serial: "wrong-device"})
	live := ""
	s := newForecastSiteConfig(st)
	s.identity = func(string) (string, bool) { return live, live != "" }
	s.Configure(cfg, nil)
	if !s.Snapshot().IdentityPending {
		t.Fatal("historical devices row vouched for unknown running device")
	}
	live = "vendor:serial-a"
	if !s.RefreshIdentity(time.Now()) {
		t.Fatal("delayed serial did not trigger binding")
	}
	first := s.Snapshot()
	if first.IdentityPending {
		t.Fatal("reported serial remained pending")
	}
	// Save actual legacy models with their physical binding.
	for _, p := range loadmodel.Profiles() {
		m := loadmodel.NewModel(4000)
		m.ConfigRevision = first.LearningRevision
		m.Timezone = first.Timezone
		m.Samples = 7
		encoded, err := modelstate.Wrap(loadmodel.FeatureHash(), m)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SaveConfig("loadmodel/state_utc:"+string(p), string(encoded)); err != nil {
			t.Fatal(err)
		}
	}
	_ = st.SaveConfig("loadmodel/timezone", first.Timezone)
	restarted := newForecastSiteConfig(st)
	live = "ep:tcp://meter:502"
	restarted.identity = func(string) (string, bool) { return live, live != "" }
	restarted.Configure(cfg, nil)
	restarted.RefreshIdentity(time.Now().Add(time.Minute))
	if !restarted.Snapshot().IdentityPending {
		t.Fatal("weak startup endpoint replaced confirmed serial")
	}
	model := loadmodel.NewService(st, telemetry.NewStore(), "meter", 4000, 0)
	if model.Model().Samples != 7 {
		t.Fatal("pending startup overwrote learned model")
	}
	live = "vendor:serial-a"
	restarted.RefreshIdentity(time.Now())
	same := restarted.Snapshot()
	if same.IdentityPending || same.LearningRevision != first.LearningRevision {
		t.Fatal("same final live identity changed persisted binding")
	}
	if err := model.Reconfigure(same.Meter, same.Options, same.Timezone, same.LearningRevision); err != nil {
		t.Fatal(err)
	}
	if model.Model().Samples != 7 {
		t.Fatal("same serial discarded restored learning")
	}
	live = "vendor:serial-b"
	if !restarted.RefreshIdentity(time.Now()) {
		t.Fatal("same-alias physical replacement was not detected")
	}
	next := restarted.Snapshot()
	if next.IdentityPending || next.LearningRevision == same.LearningRevision {
		t.Fatal("new serial reused old site model binding")
	}
	if err := model.Reconfigure(next.Meter, next.Options, next.Timezone, next.LearningRevision); err != nil {
		t.Fatal(err)
	}
	if model.Model().Samples != 0 {
		t.Fatal("new device inherited old household model")
	}
}

func TestForecastEndpointFallbackAndIndependentPVIdentity(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := &config.Config{Drivers: []config.Driver{{Name: "meter", Lua: "meter.lua", IsSiteMeter: true}, {Name: "pv", Lua: "pv.lua"}, {Name: "ev", Lua: "ev.lua"}}}
	catalog := []drivers.CatalogEntry{{Filename: "meter.lua", Capabilities: []string{"meter"}}, {Filename: "pv.lua", Capabilities: []string{"pv"}}, {Filename: "ev.lua", Capabilities: []string{"ev"}}}
	ids := map[string]string{"meter": "meter:sn", "pv": "pv:sn"}
	s := newForecastSiteConfig(st)
	s.identity = func(name string) (string, bool) { id := ids[name]; return id, id != "" }
	s.Configure(cfg, catalog)
	first := s.Snapshot()
	if !first.IdentityPending || first.Options.HouseholdInvalidReason == "" || first.Options.PVInvalidReason != "" {
		t.Fatal("unknown EV failed to preserve independent PV qualification")
	}
	ids["ev"] = "ep:charger-endpoint"
	s.RefreshIdentity(s.configuredAt.Add(time.Second))
	if !s.Snapshot().IdentityPending {
		t.Fatal("endpoint bypassed init grace")
	}
	s.RefreshIdentity(s.configuredAt.Add(4 * time.Second))
	ready := s.Snapshot()
	if ready.IdentityPending {
		t.Fatal("endpoint-only device can never learn")
	}
	restarted := newForecastSiteConfig(st)
	restarted.identity = s.identity
	restarted.Configure(cfg, catalog)
	restarted.RefreshIdentity(restarted.configuredAt.Add(4 * time.Second))
	if restarted.Snapshot().LearningRevision != ready.LearningRevision {
		t.Fatal("same endpoint fallback changed across restart")
	}
	ids["ev"] = "charger:new-serial"
	restarted.RefreshIdentity(time.Now())
	if restarted.Snapshot().LearningRevision == ready.LearningRevision {
		t.Fatal("stronger live identity was ignored")
	}
	ids["pv"] = ""
	restarted.RefreshIdentity(time.Now())
	if restarted.Snapshot().Options.PVInvalidReason == "" {
		t.Fatal("unknown PV identity remained eligible")
	}
}

func TestForecastLearningIgnoresChargerScriptPackaging(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dir := t.TempDir()
	meter := filepath.Join(dir, "meter.lua")
	pv := filepath.Join(dir, "pv.lua")
	ev := filepath.Join(dir, "easee.lua")
	for _, p := range []string{meter, pv, ev} {
		if err := os.WriteFile(p, []byte("measurement "+filepath.Base(p)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{
		Drivers: []config.Driver{
			{Name: "meter", Lua: meter, IsSiteMeter: true},
			{Name: "pv", Lua: pv},
			{Name: "easee", Lua: ev},
		},
		Weather: &config.Weather{Provider: "open_meteo", Latitude: 59, Longitude: 18},
	}
	catalog := []drivers.CatalogEntry{
		{Filename: "meter.lua", Path: meter, Capabilities: []string{"meter"}},
		{Filename: "pv.lua", Path: pv, Capabilities: []string{"pv"}},
		{Filename: "easee.lua", Path: ev, Capabilities: []string{"ev"}},
	}
	ids := map[string]string{"meter": "meter:sn", "pv": "pv:sn", "easee": "easee:sn"}
	s := newForecastSiteConfig(st)
	s.identity = func(name string) (string, bool) { id := ids[name]; return id, id != "" }
	s.Configure(cfg, catalog)
	s.RefreshIdentity(s.configuredAt.Add(4 * time.Second))
	first := s.Snapshot()
	if first.IdentityPending || first.LearningRevision == "" {
		t.Fatal("ready site did not bind a learning revision")
	}
	if err := os.WriteFile(ev, []byte("driver_default_mode changed, measurement unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	s.Configure(cfg, catalog)
	s.RefreshIdentity(s.configuredAt.Add(4 * time.Second))
	if s.Snapshot().LearningRevision != first.LearningRevision {
		t.Fatal("charger packaging change wiped house and PV learning")
	}
	if err := os.WriteFile(meter, []byte("changed meter scaling"), 0600); err != nil {
		t.Fatal(err)
	}
	s.Configure(cfg, catalog)
	s.RefreshIdentity(s.configuredAt.Add(4 * time.Second))
	if s.Snapshot().LearningRevision == first.LearningRevision {
		t.Fatal("meter measurement change kept the old learning identity")
	}
}

func TestForecastLearningFollowsStatedMeasurementVersion(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dir := t.TempDir()
	meter := filepath.Join(dir, "meter.lua")
	script := func(version string, measurement int, body string) []byte {
		return []byte(fmt.Sprintf("DRIVER = {\n  id = \"meter\",\n  version = %q,\n  measurement_version = %d,\n}\n%s\n", version, measurement, body))
	}
	if err := os.WriteFile(meter, script("1.0.0", 1, "-- first release"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Drivers: []config.Driver{{Name: "meter", Lua: meter, IsSiteMeter: true}},
		Weather: &config.Weather{Provider: "open_meteo", Latitude: 59, Longitude: 18},
	}
	catalog := []drivers.CatalogEntry{{Filename: "meter.lua", Path: meter, Capabilities: []string{"meter"}}}
	s := newForecastSiteConfig(st)
	s.identity = func(name string) (string, bool) { return "meter:sn", name == "meter" }
	bind := func() string {
		s.Configure(cfg, catalog)
		s.RefreshIdentity(s.configuredAt.Add(4 * time.Second))
		return s.Snapshot().LearningRevision
	}
	first := bind()
	if first == "" {
		t.Fatal("ready site did not bind a learning revision")
	}
	if err := os.WriteFile(meter, script("1.1.0", 1, "-- retries a failed read"), 0600); err != nil {
		t.Fatal(err)
	}
	if bind() != first {
		t.Fatal("a script change with the same measurement version wiped learning")
	}
	if err := os.WriteFile(meter, script("1.2.0", 2, "-- corrects the export sign"), 0600); err != nil {
		t.Fatal(err)
	}
	if bind() == first {
		t.Fatal("a raised measurement version kept the old learning identity")
	}
}

func TestForecastWeatherGenerationReceiptSurvivesRestart(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := &config.Config{Weather: &config.Weather{Provider: "open_meteo", Latitude: 59, Longitude: 18}}
	first := newForecastSiteConfig(st)
	first.Configure(cfg, nil)
	cutoff := first.Snapshot().WeatherSinceMS
	second := newForecastSiteConfig(st)
	second.Configure(cfg, nil)
	if second.Snapshot().WeatherSinceMS != cutoff {
		t.Fatal("restart changed unchanged provider cutoff")
	}
	// A prior receipt cannot qualify forecasts for a new weather location.
	second.weatherSinceMS = cutoff - 1000
	cfg.Weather.Latitude = 60
	second.Configure(cfg, nil)
	if second.Snapshot().WeatherSinceMS <= cutoff-1000 {
		t.Fatal("new location kept old weather generation")
	}
	third := newForecastSiteConfig(st)
	third.Configure(cfg, nil)
	if third.Snapshot().WeatherSinceMS != second.Snapshot().WeatherSinceMS {
		t.Fatal("new generation did not persist")
	}
}

// A native update installs the same scripts under a new release directory.
// That alone must not start the house and PV models over (#1488).
func TestForecastLearningSurvivesReleaseDirectoryMove(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	previousDir := config.DriversDirOverride
	defer func() { config.DriversDirOverride = previousDir }()
	oldRelease, newRelease := t.TempDir(), t.TempDir()
	for _, dir := range []string{oldRelease, newRelease} {
		if err := os.WriteFile(filepath.Join(dir, "meter.lua"), []byte("same measurement code"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	load := func(release string) *config.Config {
		config.DriversDirOverride = release
		cfg := &config.Config{
			Drivers: []config.Driver{{Name: "meter", Lua: "drivers/meter.lua", IsSiteMeter: true}},
			Weather: &config.Weather{Provider: "open_meteo", Latitude: 59, Longitude: 18},
		}
		cfg.ResolveDriverPaths(t.TempDir())
		return cfg
	}
	s := newForecastSiteConfig(st)
	s.identity = func(string) (string, bool) { return "meter:sn", true }
	bind := func(cfg *config.Config) forecastSite {
		s.Configure(cfg, nil)
		s.RefreshIdentity(s.configuredAt.Add(4 * time.Second))
		return s.Snapshot()
	}
	first := bind(load(oldRelease))
	if first.IdentityPending || first.LearningRevision == "" {
		t.Fatal("ready site did not bind a learning revision")
	}
	if got := bind(load(newRelease)); got.LearningRevision != first.LearningRevision {
		t.Fatal("moving identical scripts to a new release directory reset learning")
	}
	if err := os.WriteFile(filepath.Join(newRelease, "meter.lua"), []byte("changed measurement code"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := bind(load(newRelease)); got.LearningRevision == first.LearningRevision {
		t.Fatal("changed measurement code kept the old learning identity")
	}
}

// A relative drivers directory leaves the script path relative, so Core
// cannot read the script it runs. The path must then keep identifying the
// script, or new measurement code in another directory would keep old
// learning.
func TestForecastLearningWithoutScriptDigestKeepsPathIdentity(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	previousDir := config.DriversDirOverride
	defer func() { config.DriversDirOverride = previousDir }()
	load := func(release string) *config.Config {
		config.DriversDirOverride = release
		cfg := &config.Config{
			Drivers: []config.Driver{{Name: "meter", Lua: "drivers/meter.lua", IsSiteMeter: true}},
			Weather: &config.Weather{Provider: "open_meteo", Latitude: 59, Longitude: 18},
		}
		cfg.ResolveDriverPaths(t.TempDir())
		return cfg
	}
	s := newForecastSiteConfig(st)
	s.identity = func(string) (string, bool) { return "meter:sn", true }
	bind := func(cfg *config.Config) forecastSite {
		s.Configure(cfg, nil)
		s.RefreshIdentity(s.configuredAt.Add(4 * time.Second))
		return s.Snapshot()
	}
	first := bind(load("releases/a/drivers"))
	if first.IdentityPending || first.LearningRevision == "" {
		t.Fatal("ready site did not bind a learning revision")
	}
	if got := bind(load("releases/b/drivers")); got.LearningRevision == first.LearningRevision {
		t.Fatal("unreadable scripts in another directory kept the old learning identity")
	}
}

// A site whose scripts do not move (Docker, Home Assistant) accepted its
// learning ID under the resolved-path policy. The new policy keeps it.
func TestForecastLearningIDCarriesAcrossPortablePathPolicy(t *testing.T) {
	dir := t.TempDir()
	st, err := state.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	previousDir := config.DriversDirOverride
	defer func() { config.DriversDirOverride = previousDir }()
	release := t.TempDir()
	if err := os.WriteFile(filepath.Join(release, "meter.lua"), []byte("measurement code"), 0600); err != nil {
		t.Fatal(err)
	}
	config.DriversDirOverride = release
	cfg := &config.Config{
		Drivers: []config.Driver{{Name: "meter", Lua: "drivers/meter.lua", IsSiteMeter: true}},
		Weather: &config.Weather{Provider: "open_meteo", Latitude: 59, Longitude: 18},
	}
	cfg.ResolveDriverPaths(dir)

	// The receipt an earlier build wrote for this site.
	options := forecastMeasurementOptions(cfg, nil)
	v := forecastSite{Meter: cfg.SiteMeterDriver(), Timezone: localzone.Name(), Options: options}
	weather := *cfg.Weather
	learning := forecastLearningDrivers(v.Meter, v.Options.ExpectedFlows, cfg.Drivers)
	old, err := forecastResolvedPathRevision(v, &weather, learning)
	if err != nil {
		t.Fatal(err)
	}
	if current, _ := forecastStaticRevision(v, &weather, learning); current == old {
		t.Fatal("test needs the two policies to differ")
	}
	ids := map[string]string{"meter": "meter:sn"}
	receipt, _ := json.Marshal(forecastIdentityReceipt{BaseRevision: old, IDs: ids})
	if err := st.SaveConfig(forecastIdentityReceiptKey, string(receipt)); err != nil {
		t.Fatal(err)
	}

	s := newForecastSiteConfig(st)
	s.identity = func(name string) (string, bool) { return ids[name], ids[name] != "" }
	s.Configure(cfg, nil)
	s.RefreshIdentity(s.configuredAt.Add(4 * time.Second))
	got := s.Snapshot()
	if got.IdentityPending {
		t.Fatal("site stayed pending")
	}
	idsJSON, _ := json.Marshal(ids)
	if want := fmt.Sprintf("site-v2:%x", sha256.Sum256([]byte(old+"/"+string(idsJSON)))); got.LearningRevision != want {
		t.Fatalf("learning revision = %s, want the one accepted before the policy change (%s)", got.LearningRevision, want)
	}
	if s.accepted.LearningBaseRevision != old {
		t.Fatalf("receipt learning base = %q, want %q", s.accepted.LearningBaseRevision, old)
	}
}

// Error bands and baselines are scored per evaluation cohort. A Core update
// that leaves the site, the worker and the pipeline policy alone must keep
// the cohort, or the bands never leave their cold-start width (#1489).
func TestForecastEvaluationCohortSurvivesCoreUpdate(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	script := filepath.Join(t.TempDir(), "meter.lua")
	if err := os.WriteFile(script, []byte("measurement code"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Drivers: []config.Driver{{Name: "meter", Lua: script, IsSiteMeter: true}},
		Weather: &config.Weather{Provider: "open_meteo", Latitude: 59, Longitude: 18},
	}
	previous := Version
	defer func() { Version = previous }()
	s := newForecastSiteConfig(st)
	Version = "v0.138.0-beta.1"
	s.Configure(cfg, nil)
	before := s.Snapshot()
	Version = "v0.138.1-beta.1"
	s.Configure(cfg, nil)
	if got := s.Snapshot().Revision; got != before.Revision {
		t.Fatal("a Core update without forecast changes started a new evaluation cohort")
	}
	s.engineVersion = "another-worker-build"
	s.Configure(cfg, nil)
	if s.Snapshot().Revision == before.Revision {
		t.Fatal("a new forecast worker kept the old evaluation cohort")
	}
}

func TestForecastSolarPriorKeepsExistingMeasurementLearning(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := &config.Config{Drivers: []config.Driver{{Name: "meter", Lua: "meter.lua", IsSiteMeter: true}, {Name: "pv", Lua: "pv.lua"}}, Weather: &config.Weather{Provider: "open_meteo", Latitude: 59, Longitude: 18, PVRatedW: 6000}}
	catalog := []drivers.CatalogEntry{{Filename: "meter.lua", Capabilities: []string{"meter"}}, {Filename: "pv.lua", Capabilities: []string{"pv"}}}
	s := newForecastSiteConfig(st)
	s.identity = func(name string) (string, bool) { return name + ":serial", true }
	s.Configure(cfg, catalog)
	before := s.Snapshot()
	cfg.Weather.PVRatedW = 9000
	cfg.Weather.PVTiltDeg = 35
	cfg.Weather.PVAzimuthDeg = 180
	s.Configure(cfg, catalog)
	after := s.Snapshot()
	if after.IdentityPending || before.LearningRevision != after.LearningRevision || before.Revision == after.Revision {
		t.Fatal("solar estimates reset measured learning or retained old evaluation cohort")
	}
	restarted := newForecastSiteConfig(st)
	restarted.identity = s.identity
	restarted.Configure(cfg, catalog)
	if restarted.Snapshot().LearningRevision != before.LearningRevision {
		t.Fatal("solar prior discarded learning after restart")
	}
}
