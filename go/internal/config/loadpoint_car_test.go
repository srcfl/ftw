package config

import (
	"strings"
	"testing"
)

// A charger's car is none, a car's id or "visitors". Anything else names no
// car and could never match one, so the config refuses it rather than let
// the charger quietly follow the usual rules.
func TestLoadpointCarAcceptsAnIdOrVisitors(t *testing.T) {
	carYAML := func(car string) string {
		return minimalYAML + `
loadpoints:
  - id: garage
    driver_name: ferroamp
    car: "` + car + `"
`
	}
	for _, ok := range []string{"", "visitors", "3f2a9c1e5b7d40a8b6c2e1f09d8a7b6c"} {
		cfg, err := Parse([]byte(carYAML(ok)), t.TempDir())
		if err != nil {
			t.Fatalf("car %q refused: %v", ok, err)
		}
		if got := cfg.Loadpoints[0].Car; got != ok {
			t.Fatalf("car %q read as %q", ok, got)
		}
	}
	for _, bad := range []string{
		"Visitors", "visitor", "my car", " visitors",
		"3F2A9C1E5B7D40A8B6C2E1F09D8A7B6C", // a car id is lowercase
		"3f2a9c1e5b7d40a8b6c2e1f09d8a7b6",  // 31 digits
		"3f2a9c1e5b7d40a8b6c2e1f09d8a7b6g", // not hex
	} {
		if _, err := Parse([]byte(carYAML(bad)), t.TempDir()); err == nil || !strings.Contains(err.Error(), `charger "garage": car`) {
			t.Fatalf("car %q: err %v, want a refusal", bad, err)
		}
	}
}
