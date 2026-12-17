package evcloud

import "testing"

// The charger picker asks for a password, or falls back to the saved one,
// only for the providers that need it.
func TestProvidersNeedAuth(t *testing.T) {
	for name, want := range map[string]bool{
		"easee":    true,
		"zaptec":   true,
		"tesla-wc": false,
		"ctek":     false,
	} {
		p, err := Get(name)
		if err != nil {
			t.Errorf("Get(%q): %v", name, err)
			continue
		}
		if p.NeedsAuth() != want {
			t.Errorf("%s NeedsAuth = %v, want %v", name, !want, want)
		}
	}
}
