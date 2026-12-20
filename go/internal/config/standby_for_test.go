package config

import (
	"strings"
	"testing"
)

func TestStandbyForIsThePrimarysAddress(t *testing.T) {
	for _, ok := range []string{"", "http://192.168.1.40:8080", "https://primary.local", "http://primary.local:8080/"} {
		c := &Config{Site: Site{SmoothingAlpha: 0.3, StandbyFor: ok}, Fuse: Fuse{MaxAmps: 16, Phases: 3, Voltage: 230}}
		if err := c.Validate(); err != nil {
			t.Errorf("standby_for %q: %v", ok, err)
		}
	}
	for _, bad := range []string{"192.168.1.40:8080", "ftp://primary", "http://", "http://u:p@primary", "http://primary/?x=1", "http://primary/#a"} {
		c := &Config{Site: Site{SmoothingAlpha: 0.3, StandbyFor: bad}, Fuse: Fuse{MaxAmps: 16, Phases: 3, Voltage: 230}}
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "site.standby_for") {
			t.Errorf("standby_for %q: err = %v, want a site.standby_for error", bad, err)
		}
	}
}

// A box becomes a standby, or stops being one, only when it starts, so it
// always boots held.
func TestStandbyForNeedsARestart(t *testing.T) {
	old, next := baseCfg(), baseCfg()
	next.Site.StandbyFor = "http://192.168.1.40:8080"
	reasons := RestartRequiredFor(old, next)
	if len(reasons) != 1 || !strings.HasPrefix(reasons[0], "site.standby_for") {
		t.Fatalf("reasons = %v, want site.standby_for", reasons)
	}
}
