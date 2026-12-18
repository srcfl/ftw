package forecast

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// met.no gives precipitation for the next hour; at or below freezing it is
// read as snow, about 1 cm per mm. Rain is 0 cm, an hour without an amount
// has no snowfall.
func TestMetNoReadsSnowFromColdPrecipitation(t *testing.T) {
	body := `{"properties":{"timeseries":[
	 {"time":"2026-12-18T00:00:00Z","data":{"instant":{"details":{"air_temperature":-3}},"next_1_hours":{"details":{"precipitation_amount":1.5}}}},
	 {"time":"2026-12-18T01:00:00Z","data":{"instant":{"details":{"air_temperature":4}},"next_1_hours":{"details":{"precipitation_amount":2}}}},
	 {"time":"2026-12-18T02:00:00Z","data":{"instant":{"details":{"air_temperature":-3}}}}]}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) }))
	defer srv.Close()
	p := NewMetNo("test-ua")
	p.BaseURL = srv.URL
	rows, err := p.Fetch(context.Background(), 67.8, 20.2)
	if err != nil || len(rows) != 3 {
		t.Fatal(err, len(rows))
	}
	if rows[0].SnowCm == nil || *rows[0].SnowCm != 1.5 {
		t.Errorf("cold hour: snow %v, want 1.5 cm", rows[0].SnowCm)
	}
	if rows[1].SnowCm == nil || *rows[1].SnowCm != 0 {
		t.Errorf("rain: snow %v, want 0", rows[1].SnowCm)
	}
	if rows[2].SnowCm != nil {
		t.Errorf("no amount: snow %v, want none", *rows[2].SnowCm)
	}
}

// Open-Meteo's snowfall, like its radiation, sums the hour before its stamp.
func TestOpenMeteoReadsSnowfallForTheHourBefore(t *testing.T) {
	body := `{"hourly":{"time":["2026-12-18T12:00","2026-12-18T13:00"],
	 "shortwave_radiation":[50,40],"cloud_cover":[100,100],"temperature_2m":[-4,-4],"snowfall":[0.7,2.1]}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.RawQuery, "snowfall") {
			t.Errorf("snowfall not requested: %q", r.URL.RawQuery)
		}
		fmt.Fprint(w, body)
	}))
	defer srv.Close()
	rows, err := (&OpenMeteoProvider{Client: srv.Client(), BaseURL: srv.URL}).Fetch(context.Background(), 67.8, 20.2)
	if err != nil || len(rows) != 2 {
		t.Fatal(err, len(rows))
	}
	if rows[1].HourStart.Hour() != 12 || rows[1].SnowCm == nil || *rows[1].SnowCm != 2.1 {
		t.Errorf("12:00-13:00 snowfall %v, want 2.1 cm", rows[1].SnowCm)
	}
}
