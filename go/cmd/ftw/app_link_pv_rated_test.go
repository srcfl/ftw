package main

import (
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/appproto"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

func ratings(ac map[string]float64, dc float64) pvRatings {
	return pvRatings{
		ac: func(d string) float64 { return ac[d] },
		dc: func() float64 { return dc },
	}
}

// The inverters' AC rating is what the solar can give the house, so it wins
// when every solar driver has one. A sum that misses one inverter would fill
// the meter too soon, so then the panels' DC rating is the scale instead.
func TestTheSolarScaleIsEveryInvertersACElseThePanels(t *testing.T) {
	cases := []struct {
		name    string
		drivers []string
		ac      map[string]float64
		dc      float64
		want    float64
	}{
		{"every inverter reports", []string{"a", "b"}, map[string]float64{"a": 5000, "b": 3000}, 12000, 8000},
		{"one inverter is silent", []string{"a", "b"}, map[string]float64{"a": 5000}, 12000, 12000},
		{"no inverter reports", []string{"a"}, nil, 9600, 9600},
		{"no rating at all", []string{"a"}, nil, 0, 0},
		{"no solar measured", nil, map[string]float64{"a": 5000}, 9600, 0},
	}
	for _, c := range cases {
		if got := ratings(c.ac, c.dc).rated(c.drivers); got != c.want {
			t.Errorf("%s: rated = %v, want %v", c.name, got, c.want)
		}
	}
	if got := (pvRatings{}).rated([]string{"a"}); got != 0 {
		t.Errorf("no sources: rated = %v, want 0", got)
	}
}

// The phone and FTW Cloud read the scale from the same adapter, and only
// while the box measures solar.
func TestTheSolarScaleRidesWithTheSolarReading(t *testing.T) {
	tel := telemetry.NewStore()
	ctrl := &control.State{}
	site := newAppSite(tel, ctrl, &sync.Mutex{}, &control.Revision{}, time.Minute, nil,
		ratings(map[string]float64{"inverter": 6000}, 9000))
	key := strconv.Itoa(int(appproto.FidPvRatedW))

	if got := site.Snapshot().PVRatedW; got != 0 {
		t.Fatalf("no solar measured: PVRatedW = %v, want 0", got)
	}
	if _, sent := (&cloudSite{site: site}).Live().Fields[key]; sent {
		t.Fatal("FTW Cloud sent a solar scale for a site with no solar")
	}

	tel.EnsureDriverHealth("inverter")
	tel.Update("inverter", telemetry.DerPV, -2500, nil, nil)
	if got := site.Snapshot().PVRatedW; got != 6000 {
		t.Fatalf("PVRatedW = %v, want the inverter's 6000", got)
	}
	if got := (&cloudSite{site: site}).Live().Fields[key]; got != 6000 {
		t.Fatalf("FTW Cloud's pv_rated_w = %v, want 6000", got)
	}
}
