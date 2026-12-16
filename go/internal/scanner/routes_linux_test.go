//go:build linux

package scanner

import "testing"

func TestParseProcNetRoute(t *testing.T) {
	const table = `Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT
eth0 00000000 0101A8C0 0003 0 0 0 00000000 0 0 0
eth0 0001A8C0 00000000 0001 0 0 0 00FFFFFF 0 0 0
eth0 0032A8C0 0101A8C0 0003 0 0 0 00FFFFFF 0 0 0
eth0 0042A8C0 00000000 0000 0 0 0 00FFFFFF 0 0 0
`
	routes := parseProcNetRoute(table)
	if len(routes) != 3 {
		t.Fatalf("routes = %v, want three up routes", routes)
	}
	if got := routes[2].String(); got != "192.168.50.0/24" {
		t.Fatalf("static route = %s, want 192.168.50.0/24", got)
	}
}

// A balenaOS device's routing table: the home's LAN on wlan0, and the
// device's own bridge, supervisor network and VPN, which are left out.
func TestRoutesIntoTheComputersOwnContainersAreLeftOut(t *testing.T) {
	const table = `Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT
wlan0 00000000 0101A8C0 0003 0 0 600 00000000 0 0 0
wlan0 0001A8C0 00000000 0001 0 0 600 00FFFFFF 0 0 0
balena0 0065720A 00000000 0001 0 0 0 00FFFFFF 0 0 0
supervisor0 0068720A 00000000 0001 0 0 0 80FFFFFF 0 0 0
resin-vpn 0000F00A 00000000 0001 0 0 0 0000FFFF 0 0 0
`
	got := map[string]bool{}
	for _, subnet := range parseProcNetRoute(table) {
		got[subnet.String()] = true
	}
	if !got["192.168.1.0/24"] {
		t.Errorf("the home's LAN is missing: %v", got)
	}
	for _, own := range []string{"10.114.101.0/24", "10.114.104.0/25", "10.240.0.0/16"} {
		if got[own] {
			t.Errorf("%s is the device's own network and was kept: %v", own, got)
		}
	}
}
