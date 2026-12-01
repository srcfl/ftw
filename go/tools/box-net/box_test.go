package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadBox(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) string {
		p := filepath.Join(dir, "ftw-box.json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	b, err := loadBox(write(`{"id":"7K3P","wifi_password":"kmpx-3rq9-tdvw","country":"SE"}`))
	if err != nil || b.SSID() != "FTW-7K3P" {
		t.Fatalf("good label: %v %+v", err, b)
	}
	for _, bad := range []string{
		`{"id":"7k3p","wifi_password":"kmpx-3rq9-tdvw"}`,
		`{"id":"7K3P","wifi_password":"short"}`,
		`{"id":"7K3P","wifi_password":""}`,
		`{"id":"7K3P","wifi_password":"kmpx-3rq9-tdvw","country":"sweden"}`,
		`{"id":"7K3P"`,
	} {
		if _, err := loadBox(write(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if _, err := loadBox(filepath.Join(dir, "missing.json")); err == nil {
		t.Error("a missing label loads")
	}
}

func TestValidPSK(t *testing.T) {
	for _, ok := range []string{"", "12345678", strings.Repeat("a", 63), strings.Repeat("ab", 32)} {
		if validPSK(ok) != nil {
			t.Errorf("refused %q", ok)
		}
	}
	for _, bad := range []string{"1234567", strings.Repeat("z", 64), "hemligt\n123", "lösenord123"} {
		if validPSK(bad) == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestJoinReason(t *testing.T) {
	for code, want := range map[uint32]string{7: reasonPassword, 8: reasonPassword, 53: reasonNotFound, 5: reasonAddress, 2: reasonOther} {
		if got := joinReason(code); got != want {
			t.Errorf("reason %d = %q, want %q", code, got, want)
		}
	}
}

func TestRadioState(t *testing.T) {
	cases := []struct {
		state uint32
		ours  bool
		want  RadioState
	}{
		{10, false, radioAbsent}, {20, false, radioIdle}, {30, false, radioIdle},
		{50, false, radioJoining}, {100, false, radioClient}, {50, true, radioAP},
		{100, true, radioAP}, {110, false, radioJoining}, {120, false, radioIdle},
	}
	for _, c := range cases {
		if got := radioState(c.state, c.ours); got != c.want {
			t.Errorf("radioState(%d, %v) = %d, want %d", c.state, c.ours, got, c.want)
		}
	}
}
