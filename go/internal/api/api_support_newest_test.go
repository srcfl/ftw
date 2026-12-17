package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// Core writes history.db a few times an hour. A support file made in between
// holds the newest readings and energy all the same.
func TestSupportDumpBetweenTwoWritesHoldsTheNewestHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-5 * time.Minute)
	for i := range 100 {
		at := base.Add(time.Duration(i) * time.Second).UnixMilli()
		p := state.HistoryPoint{TsMs: at, GridW: 3600, JSON: "{}", Sources: &state.HistorySources{AtMS: at, Topology: "meter", GridW: 3600}}
		if err := st.EnqueueTelemetryTick(&p, []state.Sample{{Driver: "meter", Metric: "meter_w", TsMs: at, Value: float64(i)}}, nil); err != nil {
			t.Fatal(err)
		}
		if i == 50 {
			if err := st.FlushHistory(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if sm, err := st.LatestSample("meter", "meter_w"); err == nil && sm.Value == 99 {
			break
		} else if time.Now().After(deadline) {
			t.Fatal(sm, err)
		}
	}
	beside, err := state.OpenBesideCore(path)
	if err != nil {
		t.Fatal(err)
	}
	if sm, err := beside.LatestSample("meter", "meter_w"); err != nil || sm.Value != 50 {
		t.Fatalf("history.db already holds %+v, so this shows nothing: %v", sm, err)
	}
	beside.Close()

	srv := New(&Deps{
		Ctrl: control.NewState(0, 50, "meter"), CtrlMu: &sync.Mutex{},
		Tel: telemetry.NewStore(), LogRing: telemetry.NewLogRing(), Version: "test", State: st,
	})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/support/dump", nil))
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	read := func(suffix string) []byte {
		t.Helper()
		for _, f := range zr.File {
			if strings.HasSuffix(f.Name, suffix) {
				r, err := f.Open()
				if err != nil {
					t.Fatal(err)
				}
				defer r.Close()
				data, err := io.ReadAll(r)
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
		}
		t.Fatalf("no %s in the support file", suffix)
		return nil
	}
	rows := strings.Fields(string(read("telemetry/meter__meter_w.csv")))
	last := base.Add(99 * time.Second).UnixMilli()
	if !strings.HasPrefix(rows[len(rows)-1], fmt.Sprint(last)+",") {
		t.Errorf("the last reading is %s, want one at %d", rows[len(rows)-1], last)
	}
	var week struct {
		Periods []struct {
			ImportWh *float64 `json:"import_wh"`
		} `json:"periods"`
	}
	if err := json.Unmarshal(read("week/summary.json"), &week); err != nil {
		t.Fatal(err)
	}
	var bought float64
	for _, p := range week.Periods {
		if p.ImportWh != nil {
			bought += *p.ImportWh
		}
	}
	if bought < 98 || bought > 100 {
		t.Errorf("the week bought %v Wh, want 99: %s", bought, read("week/summary.json"))
	}
}
