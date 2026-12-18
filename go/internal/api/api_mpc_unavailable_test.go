package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/mpc"
)

func TestMPCDisabledEndpointsNameTheSkipReason(t *testing.T) {
	t.Parallel()
	// Releases default to Energyplan where the worker ships, and Energyplan
	// plans without a battery; elsewhere the default is Core DP.
	stableDefault := mpc.ReasonNoBatteryCapacity
	if config.SupportsBundledEnergyplan(runtime.GOOS, runtime.GOARCH) {
		// Config can run a planner, and this process has not built one.
		stableDefault = mpc.ReasonPlannerNotStarted
	}
	cases := []struct {
		name string
		deps *Deps
		want string
	}{
		{
			name: "planner off",
			deps: &Deps{Cfg: &config.Config{}},
			want: mpc.ReasonPlannerDisabled,
		},
		{
			name: "no price provider",
			deps: &Deps{
				Cfg: &config.Config{
					Planner: &config.Planner{Enabled: true},
					Price:   &config.Price{Provider: "none"},
				},
				Capacities: map[string]float64{"battery": 9600},
			},
			want: mpc.ReasonNoPriceProvider,
		},
		{
			name: "batteryless explicit Core in beta",
			deps: &Deps{Version: "v3.1.0-beta.1", Cfg: &config.Config{
				Planner: &config.Planner{Enabled: true, Engine: "core"},
				Price:   &config.Price{Provider: "elprisetjustnu"},
			}},
			want: mpc.ReasonNoBatteryCapacity,
		},
		{
			name: "batteryless stable default",
			deps: &Deps{Version: "v3.1.0", Cfg: &config.Config{
				Planner: &config.Planner{Enabled: true},
				Price:   &config.Price{Provider: "elprisetjustnu"},
			}},
			want: stableDefault,
		},
		{
			name: "batteryless development default",
			deps: &Deps{Cfg: &config.Config{
				Planner: &config.Planner{Enabled: true},
				Price:   &config.Price{Provider: "elprisetjustnu"},
			}},
			want: mpc.ReasonNoBatteryCapacity,
		},
		{
			name: "batteryless explicit Energyplan has no capacity gate",
			deps: &Deps{Version: "v3.1.0", Cfg: &config.Config{
				Planner: &config.Planner{Enabled: true, Engine: "energyplan"},
				Price:   &config.Price{Provider: "elprisetjustnu"},
			}},
			want: mpc.ReasonPlannerNotStarted,
		},
		{
			name: "saved price, planner not built in this process",
			deps: &Deps{Cfg: &config.Config{
				Planner: &config.Planner{Enabled: true},
				Price:   &config.Price{Provider: "sourceful", Zone: "SE4"},
			}, Capacities: map[string]float64{"battery": 15000}},
			want: mpc.ReasonPlannerNotStarted,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := New(tc.deps)
			for _, path := range []string{"/api/mpc/plan", "/api/mpc/diagnose"} {
				req := httptest.NewRequest(http.MethodGet, path, nil)
				rr := httptest.NewRecorder()
				srv.Handler().ServeHTTP(rr, req)
				if rr.Code != http.StatusOK {
					t.Fatalf("%s: status %d, body %s", path, rr.Code, rr.Body.String())
				}
				var body struct {
					Enabled bool   `json:"enabled"`
					Reason  string `json:"reason"`
				}
				if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
					t.Fatalf("%s: decode: %v", path, err)
				}
				if body.Enabled {
					t.Fatalf("%s: enabled=true, want false", path)
				}
				if body.Reason != tc.want {
					t.Fatalf("%s: reason=%q, want %q", path, body.Reason, tc.want)
				}
			}
		})
	}
}
