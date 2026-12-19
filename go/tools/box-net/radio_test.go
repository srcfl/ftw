package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestArpClientsListsOnlyAnsweringPhonesOnTheBoxNetwork(t *testing.T) {
	path := filepath.Join(t.TempDir(), "arp")
	table := `IP address       HW type     Flags       HW address            Mask     Device
10.42.0.23       0x1         0x2         aa:bb:cc:dd:ee:01     *        wlan0
10.42.0.40       0x1         0x0         00:00:00:00:00:00     *        wlan0
192.168.1.1      0x1         0x2         aa:bb:cc:dd:ee:02     *        eth0
`
	if err := os.WriteFile(path, []byte(table), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := arpClients(path, "wlan0")(), "10.42.0.23 aa:bb:cc:dd:ee:01\n"; got != want {
		t.Fatalf("clients = %q, want %q", got, want)
	}
	if got := arpClients(filepath.Join(t.TempDir(), "none"), "wlan0")(); got != "" {
		t.Fatalf("missing table gave %q", got)
	}
}
