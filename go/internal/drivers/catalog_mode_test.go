package drivers

import "testing"

// A device that counts its modes declares them as whole numbers.
func TestDiscreteModeAsANumber(t *testing.T) {
	for input, want := range map[string]bool{
		`type = "number", min = 0, max = 2, step = 1`:         true,
		`type = "number", min = 0, max = 2`:                   false,
		`type = "number", min = 0, max = 2, step = 0.5`:       false,
		`type = "number", min = 0.5, max = 2, step = 1`:       false,
		`type = "string", options = { "economy", "comfort" }`: true,
		`type = "string", options = { "economy" }`:            false,
		`type = "boolean"`:                                    false,
	} {
		got := pickControls(`controls = { { id = "set_mode", asset = "dhw", strategy = "discrete_mode",
			device_hold_max_s = 300, input = { ` + input + ` } } }`)
		if (len(got) == 1) != want {
			t.Errorf("%s: %+v", input, got)
		}
	}
}
