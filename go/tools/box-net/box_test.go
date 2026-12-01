package main

import (
	"os"

	"github.com/godbus/dbus/v5"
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

func TestStateChange(t *testing.T) {
	dev := dbus.ObjectPath("/org/freedesktop/NetworkManager/Devices/3")
	sig := &dbus.Signal{Path: dev, Name: devIface + ".StateChanged", Body: []any{uint32(120), uint32(60), uint32(7)}}
	if state, reason, ok := stateChange(sig, dev); !ok || state != 120 || reason != 7 {
		t.Fatalf("stateChange = %d %d %v", state, reason, ok)
	}
	if _, _, ok := stateChange(&dbus.Signal{Path: "/other", Name: sig.Name, Body: sig.Body}, dev); ok {
		t.Fatal("a signal from another device counts")
	}
	if _, _, ok := stateChange(&dbus.Signal{Path: dev, Name: sig.Name, Body: []any{"x"}}, dev); ok {
		t.Fatal("a malformed signal counts")
	}
}

func TestHomeProfileNeedsIPv4(t *testing.T) {
	s := homeSettings("wlan0", "Hemma", "hemligt123", false)
	if v, _ := s["ipv4"]["may-fail"].Value().(bool); v {
		t.Fatal("a home network without IPv4 would count as joined")
	}
	if got := str(s, "802-11-wireless-security", "key-mgmt"); got != "wpa-psk" {
		t.Fatalf("key-mgmt = %q", got)
	}
	if _, ok := homeSettings("wlan0", "Kafé", "", false)["802-11-wireless-security"]; ok {
		t.Fatal("an open network got a security section")
	}
	if got := str(homeSettings("wlan0", "Hemma", "hemligt123", true), "802-11-wireless-security", "key-mgmt"); got != "sae" {
		t.Fatalf("WPA3-only key-mgmt = %q", got)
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
