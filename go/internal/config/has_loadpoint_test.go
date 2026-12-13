package config

import "testing"

func TestHasLoadpoint(t *testing.T) {
	c := &Config{Loadpoints: []Loadpoint{{ID: "garage", DriverName: "easee"}, {ID: "unbound"}}}
	for driver, want := range map[string]bool{"easee": true, "garage": false, "zaptec": false, "": false} {
		if got := c.HasLoadpoint(driver); got != want {
			t.Errorf("HasLoadpoint(%q) = %v, want %v", driver, got, want)
		}
	}
}
