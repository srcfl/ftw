package main

import (
	"sync"
	"testing"

	"github.com/srcfl/ftw/go/internal/config"
)

// The map's starting pin would place every home that never moved it in
// central Stockholm.
func TestResearchSharesOnlyAPlaceTheOwnerSet(t *testing.T) {
	for _, tc := range []struct {
		name string
		w    *config.Weather
		ok   bool
	}{
		{"no weather", nil, false},
		{"0,0", &config.Weather{}, false},
		{"the untouched pin", &config.Weather{Latitude: 59.3293, Longitude: 18.0686}, false},
		{"a pin someone set", &config.Weather{Latitude: 59.6099, Longitude: 16.5448}, true},
	} {
		sh := researchSiteShape(&config.Config{Weather: tc.w}, &sync.RWMutex{})
		if sh.HasLocation != tc.ok || (tc.ok && (sh.Latitude != tc.w.Latitude || sh.Longitude != tc.w.Longitude)) {
			t.Errorf("%s: %v,%v %v", tc.name, sh.Latitude, sh.Longitude, sh.HasLocation)
		}
	}
}
