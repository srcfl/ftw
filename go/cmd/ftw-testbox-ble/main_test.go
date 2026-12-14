//go:build linux

package main

import "testing"

func TestCommandTakesTheThreeWordsAlone(t *testing.T) {
	for _, c := range []struct{ in, script, arg string }{
		{"reset", "reset", ""},
		{" RESET\n", "reset", ""},
		{"online", "online", ""},
		{"offline", "offline", "10"},
		{"offline 25", "offline", "25"},
	} {
		script, arg, err := command(c.in)
		if err != nil || script != c.script || arg != c.arg {
			t.Errorf("command(%q) = %q %q %v, want %q %q", c.in, script, arg, err, c.script, c.arg)
		}
	}
	for _, in := range []string{"", "reboot", "reset now", "offline 0", "offline 241", "offline x", "offline 5; rm -rf /", "../reset"} {
		if script, _, err := command(in); err == nil {
			t.Errorf("command(%q) = %q, want refused", in, script)
		}
	}
}
