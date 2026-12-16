package boxwifi

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

func TestAHomeNetworkIsSavedAsBoxNetSavesOne(t *testing.T) {
	s := homeSettings("wlan0", "Fjord", "correct horse", false, false)
	if s["connection"]["id"].Value() != "ftw-wifi Fjord" || s["connection"]["autoconnect"].Value() != true ||
		s["connection"]["interface-name"].Value() != "wlan0" || s["connection"]["type"].Value() != "802-11-wireless" {
		t.Fatalf("connection %v", s["connection"])
	}
	if ssid, _ := s["802-11-wireless"]["ssid"].Value().([]byte); string(ssid) != "Fjord" {
		t.Fatalf("ssid %v", s["802-11-wireless"])
	}
	if _, hidden := s["802-11-wireless"]["hidden"]; hidden {
		t.Fatal("a network that says its name marked hidden")
	}
	if s["802-11-wireless-security"]["key-mgmt"].Value() != "wpa-psk" || s["802-11-wireless-security"]["psk"].Value() != "correct horse" {
		t.Fatalf("security %v", s["802-11-wireless-security"])
	}
	if s["ipv4"]["may-fail"].Value() != false {
		t.Fatal("a network without IPv4 would count as joined")
	}

	if s := homeSettings("wlan0", "Café", "", true, false); s["802-11-wireless"]["hidden"].Value() != true {
		t.Fatalf("hidden %v", s["802-11-wireless"])
	} else if _, secured := s["802-11-wireless-security"]; secured {
		t.Fatal("an open network with a password section")
	}
	if s := homeSettings("wlan0", "Home", "a passphrase", false, true); s["802-11-wireless-security"]["key-mgmt"].Value() != "sae" {
		t.Fatalf("WPA3 only: %v", s["802-11-wireless-security"])
	}
}

func TestNetworkManagersReasonsInThePhonesWords(t *testing.T) {
	for reason, want := range map[uint32]string{
		7: ReasonPassword, 9: ReasonPassword, 11: ReasonPassword,
		53: ReasonNotFound,
		5:  ReasonAddress, 6: ReasonAddress,
		0: ReasonFailed, 36: ReasonFailed,
	} {
		if got := joinReason(reason); got != want {
			t.Fatalf("%d: %s, want %s", reason, got, want)
		}
	}
}

const routes = `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
wlan0	0001A8C0	00000000	0001	0	0	600	00FFFFFF	0	0	0
`

func TestADefaultRouteIsAWayOut(t *testing.T) {
	if defaultRoute(strings.NewReader(routes)) {
		t.Fatal("a local network alone taken for a way out")
	}
	withGateway := routes + "wlan0	00000000	0101A8C0	0003	0	0	600	00000000	0	0	0\n"
	if !defaultRoute(strings.NewReader(withGateway)) {
		t.Fatal("a default route through a gateway not taken for a way out")
	}
	down := routes + "eth0	00000000	0101A8C0	0002	0	0	100	00000000	0	0	0\n"
	if defaultRoute(strings.NewReader(down)) {
		t.Fatal("a route that is down taken for a way out")
	}
}

func TestOnlineAsksNetworkManagerFirstThenTheRoutesAndRemembersAMoment(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	reads := 0
	table := routes
	n := &Net{
		bus: func() (*dbus.Conn, error) { return nil, errors.New("no NetworkManager") },
		route: func() (io.ReadCloser, error) {
			reads++
			return io.NopCloser(strings.NewReader(table)), nil
		},
		now: func() time.Time { return now },
	}
	if n.Online() {
		t.Fatal("online without a default route")
	}
	if !n.Down() {
		t.Fatal("a box with no default route is not down")
	}
	table = routes + "eth0	00000000	0101A8C0	0003	0	0	100	00000000	0	0	0\n"
	// A phone reads twice in a second: one look at the routes.
	now = now.Add(time.Second)
	if n.Online() || reads != 1 {
		t.Fatalf("read the routes %d times inside two seconds", reads)
	}
	now = now.Add(2 * time.Second)
	if !n.Online() || reads != 2 {
		t.Fatalf("online %v after %d reads", n.Online(), reads)
	}
	if n.Down() {
		t.Fatal("down with a default route")
	}
}

func TestAJoinErrorSaysWhy(t *testing.T) {
	err := error(&JoinError{Reason: ReasonPassword, Err: errors.New("supplicant")})
	var je *JoinError
	if !errors.As(err, &je) || je.Reason != ReasonPassword || !strings.Contains(err.Error(), "supplicant") {
		t.Fatalf("%v", err)
	}
}
