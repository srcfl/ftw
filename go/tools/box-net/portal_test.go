package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
)

func testServer(ctl *Controller) *server {
	return &server{ctl: ctl, apAddr: netip.MustParseAddr("10.42.0.1"), corePort: 8080, hostname: "ftw"}
}

// request arrives at local address local, as the real listener reports it,
// from a phone on the network local belongs to.
func request(method, target, local string, body url.Values) *http.Request {
	remote := "192.168.1.77:50000"
	if strings.HasPrefix(local, "10.42.0.") {
		remote = "10.42.0.23:50000"
	}
	return requestFrom(method, target, local, remote, body)
}

func requestFrom(method, target, local, remote string, body url.Values) *http.Request {
	var r *http.Request
	if body != nil {
		r = httptest.NewRequest(method, target, strings.NewReader(body.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	r.RemoteAddr = remote
	addr := &net.TCPAddr{IP: net.ParseIP(local), Port: 80}
	return r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, addr))
}

func TestTheHomeNetworkCannotReachThePageThroughTheBoxAddress(t *testing.T) {
	_, _, ctl := setup(Snapshot{Radio: radioIdle}, coreRunning, testBox())
	s := testServer(ctl)
	// A computer on the cable routes to 10.42.0.1 through the box.
	w := serve(s, requestFrom("POST", "http://10.42.0.1/join", "10.42.0.1", "192.168.1.66:40000",
		url.Values{"ssid": {"Angripare"}, "password": {"hemligt123"}}))
	if w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "http://10.42.0.1:8080/") {
		t.Fatalf("home network request got %d %q", w.Code, w.Header().Get("Location"))
	}
	select {
	case req := <-ctl.joins:
		t.Fatalf("a home network request queued a join: %+v", req)
	default:
	}
}

func serve(s *server, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestHomeNetworkRequestsGoToCoreUnderTheSameName(t *testing.T) {
	_, _, ctl := setup(Snapshot{}, coreRunning, testBox())
	s := testServer(ctl)
	cases := map[string]string{
		"http://ftw.local/":             "http://ftw.local:8080/",
		"http://ftw.local/setup?x=1":    "http://ftw.local:8080/setup?x=1",
		"http://192.168.1.23/":          "http://192.168.1.23:8080/",
		"http://ftw-2.local:80/history": "http://ftw-2.local:8080/history",
		"http://[fe80::1]/":             "http://[fe80::1]:8080/",
	}
	for in, want := range cases {
		w := serve(s, request("GET", in, "192.168.1.23", nil))
		if w.Code != http.StatusFound || w.Header().Get("Location") != want {
			t.Errorf("%s -> %d %q, want %q", in, w.Code, w.Header().Get("Location"), want)
		}
	}
}

func TestAStrangeHostHeaderFallsBackToTheBoxAddress(t *testing.T) {
	_, _, ctl := setup(Snapshot{}, coreRunning, testBox())
	r := request("GET", "http://ftw.local/", "192.168.1.23", nil)
	r.Host = "evil.example/@x"
	w := serve(testServer(ctl), r)
	if got := w.Header().Get("Location"); got != "http://192.168.1.23:8080/" {
		t.Fatalf("Location = %q", got)
	}
}

func TestPhoneChecksOnTheBoxNetworkLandOnThePage(t *testing.T) {
	_, _, ctl := setup(Snapshot{}, coreRunning, testBox())
	s := testServer(ctl)
	for _, probe := range []string{
		"http://captive.apple.com/hotspot-detect.html",
		"http://connectivitycheck.gstatic.com/generate_204",
		"http://www.msftconnecttest.com/connecttest.txt",
		"http://10.42.0.1/anything",
	} {
		w := serve(s, request("GET", probe, "10.42.0.1", nil))
		if w.Code != http.StatusFound || w.Header().Get("Location") != "http://10.42.0.1/" {
			t.Errorf("%s -> %d %q", probe, w.Code, w.Header().Get("Location"))
		}
	}
}

func TestThePageListsNetworksEscapedAndInTheirLanguage(t *testing.T) {
	f, c, ctl := setup(Snapshot{Radio: radioIdle}, coreRunning, testBox())
	f.networks = []Network{{SSID: `<script>alert(1)</script>`, Strength: 90, Secured: true}, {SSID: "Café", Strength: 20}}
	ctl.step(context.Background())
	c.add(bootGrace)
	ctl.step(context.Background())

	r := request("GET", "http://10.42.0.1/", "10.42.0.1", nil)
	r.Header.Set("Accept-Language", "sv-SE,sv;q=0.9,en;q=0.8")
	w := serve(testServer(ctl), r)
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, "FTW-7K3P") || !strings.Contains(body, "Välj ditt Wi-Fi") {
		t.Fatalf("page %d:\n%s", w.Code, body)
	}
	if strings.Contains(body, "<script>alert") || !strings.Contains(body, "&lt;script&gt;") {
		t.Fatal("network name is not escaped")
	}
	if !strings.Contains(body, "Café") {
		t.Fatal("second network missing")
	}
	if strings.Contains(body, "kmpx-3rq9-tdvw") {
		t.Fatal("the page shows the box's own password")
	}

	r = request("GET", "http://10.42.0.1/", "10.42.0.1", nil)
	r.Header.Set("Accept-Language", "de-DE,en;q=0.5")
	if body := serve(testServer(ctl), r).Body.String(); !strings.Contains(body, "Choose your home Wi-Fi") {
		t.Fatal("English is not the fallback")
	}
}

func TestThePageShowsTheCableAddressOnANewBox(t *testing.T) {
	_, _, ctl := setup(Snapshot{Uplinks: []Uplink{cable()}, Radio: radioIdle}, coreSetup, testBox())
	ctl.step(context.Background())
	body := serve(testServer(ctl), request("GET", "http://10.42.0.1/", "10.42.0.1", nil)).Body.String()
	for _, want := range []string{"by cable", "http://ftw.local", "http://192.168.1.23"} {
		if !strings.Contains(body, want) {
			t.Fatalf("page lacks %q:\n%s", want, body)
		}
	}
}

func TestJoinChecksTheFormBeforeItQueues(t *testing.T) {
	_, _, ctl := setup(Snapshot{Radio: radioIdle}, coreRunning, testBox())
	s := testServer(ctl)
	post := func(v url.Values) *httptest.ResponseRecorder {
		return serve(s, request("POST", "http://10.42.0.1/join", "10.42.0.1", v))
	}
	if w := post(url.Values{"password": {"hemligt123"}}); w.Code != http.StatusBadRequest {
		t.Fatalf("no network: %d", w.Code)
	}
	if w := post(url.Values{"ssid": {"Hemma"}, "password": {"kort"}}); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), "8 to 63") {
		t.Fatalf("short password: %d", w.Code)
	}
	if w := post(url.Values{"ssid": {strings.Repeat("x", 33)}, "password": {"hemligt123"}}); w.Code != http.StatusBadRequest {
		t.Fatalf("long name: %d", w.Code)
	}
	w := post(url.Values{"ssid": {""}, "other": {"  Gästnät "}, "password": {"hemligt123"}})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Gästnät") {
		t.Fatalf("join: %d\n%s", w.Code, w.Body.String())
	}
	req := <-ctl.joins
	if req.ssid != "Gästnät" || req.psk != "hemligt123" {
		t.Fatalf("queued %+v", req)
	}
	if w := post(url.Values{"ssid": {"Hemma"}, "password": {"hemligt123"}}); w.Code != http.StatusConflict {
		t.Fatalf("second join while the first runs: %d", w.Code)
	}
}

func TestAnOpenNetworkNeedsNoPassword(t *testing.T) {
	_, _, ctl := setup(Snapshot{Radio: radioIdle}, coreRunning, testBox())
	w := serve(testServer(ctl), request("POST", "http://10.42.0.1/join", "10.42.0.1", url.Values{"ssid": {"Kafé"}}))
	if w.Code != http.StatusOK {
		t.Fatalf("open network: %d", w.Code)
	}
}

func TestAFailedJoinShowsWhy(t *testing.T) {
	_, _, ctl := setup(Snapshot{Radio: radioIdle}, coreRunning, testBox())
	ctl.mu.Lock()
	ctl.lastError, ctl.lastSSID = reasonNotFound, "Hemma"
	ctl.mu.Unlock()
	r := request("GET", "http://10.42.0.1/", "10.42.0.1", nil)
	r.Header.Set("Accept-Language", "sv")
	body := serve(testServer(ctl), r).Body.String()
	if !strings.Contains(body, "Boxen hittade inte Hemma") {
		t.Fatalf("no reason on the page:\n%s", body)
	}
	ctl.mu.Lock()
	ctl.networks = []Network{{SSID: "Hemma", Strength: 70, Secured: true}, {SSID: "Annat", Strength: 50}}
	ctl.mu.Unlock()
	body = serve(testServer(ctl), r).Body.String()
	if !strings.Contains(body, `value="Hemma" checked`) || strings.Contains(body, `value="Annat" checked`) {
		t.Fatalf("the failed network is not the one picked:\n%s", body)
	}
}

func TestThePageSaysWhenTheCableHasNoInternet(t *testing.T) {
	offline := cable()
	offline.Offline = true
	_, _, ctl := setup(Snapshot{Uplinks: []Uplink{offline}, Radio: radioIdle, Cable: true}, coreRunning, testBox())
	ctl.step(context.Background())
	r := request("GET", "http://10.42.0.1/", "10.42.0.1", nil)
	r.Header.Set("Accept-Language", "sv")
	if body := serve(testServer(ctl), r).Body.String(); !strings.Contains(body, "Kabeln sitter i, men boxen når inte internet") {
		t.Fatalf("page:\n%s", body)
	}
}

// The list and the typed name are one choice: a stray character in the
// name field must not take the place of a ticked network.
func TestATickedNetworkWinsOverAStrayTypedName(t *testing.T) {
	cases := []struct {
		form url.Values
		want string
	}{
		{url.Values{"ssid": {"Hemma"}, "other": {"x"}}, "Hemma"},
		{url.Values{"ssid": {""}, "other": {" Gömt nät "}}, "Gömt nät"},
		{url.Values{"other": {"Gömt nät"}}, "Gömt nät"},
		{url.Values{"ssid": {"Hemma"}}, "Hemma"},
	}
	for _, c := range cases {
		_, _, ctl := setup(Snapshot{Radio: radioIdle}, coreRunning, testBox())
		c.form.Set("password", "hemligt123")
		w := serve(testServer(ctl), request("POST", "http://10.42.0.1/join", "10.42.0.1", c.form))
		if w.Code != http.StatusOK {
			t.Fatalf("%v: %d", c.form, w.Code)
		}
		if req := <-ctl.joins; req.ssid != c.want {
			t.Errorf("%v joined %q, want %q", c.form, req.ssid, c.want)
		}
	}
}

func TestARefusedFormKeepsWhatWasTyped(t *testing.T) {
	_, _, ctl := setup(Snapshot{Radio: radioIdle}, coreRunning, testBox())
	ctl.mu.Lock()
	ctl.networks = []Network{{SSID: "Hemma", Strength: 70, Secured: true}}
	ctl.mu.Unlock()
	s := testServer(ctl)
	post := func(v url.Values) string {
		return serve(s, request("POST", "http://10.42.0.1/join", "10.42.0.1", v)).Body.String()
	}
	body := post(url.Values{"ssid": {"Hemma"}, "password": {"kort"}})
	if !strings.Contains(body, `value="Hemma" checked`) || !strings.Contains(body, `value="kort"`) {
		t.Fatalf("a short password emptied the form:\n%s", body)
	}
	body = post(url.Values{"ssid": {""}, "other": {strings.Repeat("x", 33)}, "password": {"hemligt123"}})
	if !strings.Contains(body, `id="pick-other" checked`) || !strings.Contains(body, `value="hemligt123"`) {
		t.Fatalf("a long name emptied the form:\n%s", body)
	}
}

func TestARefusedPasswordIsStillThereWhenThePhoneComesBack(t *testing.T) {
	_, _, ctl := setup(Snapshot{Radio: radioIdle}, coreRunning, testBox())
	if !ctl.RequestJoin("Gömt nät", "fel-losen-123", false) {
		t.Fatal("join refused")
	}
	<-ctl.joins
	ctl.mu.Lock()
	ctl.joining, ctl.lastError = false, reasonPassword
	ctl.networks = []Network{{SSID: "Hemma", Strength: 70, Secured: true}}
	ctl.mu.Unlock()
	body := serve(testServer(ctl), request("GET", "http://10.42.0.1/", "10.42.0.1", nil)).Body.String()
	for _, want := range []string{`value="fel-losen-123"`, `id="pick-other" checked`, `value="Gömt nät"`, `id="show-password"`, "did not accept the password"} {
		if !strings.Contains(body, want) {
			t.Fatalf("page lacks %s:\n%s", want, body)
		}
	}
	ctl.mu.Lock()
	ctl.lastError = ""
	ctl.mu.Unlock()
	if body := serve(testServer(ctl), request("GET", "http://10.42.0.1/", "10.42.0.1", nil)).Body.String(); strings.Contains(body, "fel-losen-123") {
		t.Fatal("the page shows a password that was not refused")
	}
}

func TestTheJoiningPageSaysUpFrontWhatToDoIfItFails(t *testing.T) {
	_, _, ctl := setup(Snapshot{Radio: radioIdle}, coreRunning, testBox())
	w := serve(testServer(ctl), request("POST", "http://10.42.0.1/join", "10.42.0.1",
		url.Values{"ssid": {"Hemma"}, "password": {"hemligt123"}}))
	body := w.Body.String()
	for _, want := range []string{"If it fails", "Connect your phone to FTW-7K3P by hand", "password still filled in"} {
		if !strings.Contains(body, want) {
			t.Fatalf("joining page lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "If it does not open") {
		t.Fatal("the joining page still waits for nothing to open")
	}
}
