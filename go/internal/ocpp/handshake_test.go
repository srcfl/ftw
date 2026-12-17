package ocpp

import (
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	ocpp16 "github.com/lorenzodonini/ocpp-go/ocpp1.6"
	"github.com/lorenzodonini/ocpp-go/ocpp1.6/types"
	"github.com/lorenzodonini/ocpp-go/ws"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

const (
	testShared = "shared-secret"
	testOwn    = "garage-only-secret"
)

// credentialServer runs the 1.6 listener, and 2.0.1 when v201 is set, with a
// shared credential and one charger, garage, that has its own.
func credentialServer(t *testing.T, v201 bool, approved ...string) *Server {
	t.Helper()
	return credentialServerWith(t, telemetry.NewStore(), v201, approved...)
}

func credentialServerWith(t *testing.T, tel *telemetry.Store, v201 bool, approved ...string) *Server {
	t.Helper()
	return startOCPP(t, Config{
		Enabled:            true,
		Bind:               "127.0.0.1",
		HeartbeatIntervalS: 60,
		Username:           "ftw",
		Password:           testShared,
		ChargerSecrets:     map[string]string{"garage": testOwn},
		ApprovedIDs:        approved,
	}, tel, v201)
}

// dialWithAddressPassword connects a 1.6 charger that has no password field:
// its owner entered ws://host:port/<password>, and it appends its own name.
func dialWithAddressPassword(t *testing.T, port int, pass, id string) error {
	t.Helper()
	_, _, err := dialChargePoint16(t, wsURL(port)+"/"+pass, id, nil, nil)
	return err
}

// httpStatus is the status a refused handshake answered with, or 0.
func httpStatus(err error) int {
	var refused ws.HttpConnectionError
	if errors.As(err, &refused) {
		return refused.HttpCode
	}
	return 0
}

// The field report: a charger with no field for the secret, whose owner put
// it in the address. The shared password admits any charger without a
// password of its own; a charger with one must carry that one.
func TestAddressPasswordAdmitsAChargerWithoutAPasswordField(t *testing.T) {
	srv := credentialServer(t, false, "garage")

	if err := dialWithAddressPassword(t, srv.cfg.Port, testShared, "carport"); err != nil {
		t.Fatalf("the shared password in the address was refused: %v", err)
	}
	if err := dialWithAddressPassword(t, srv.cfg.Port, testOwn, "garage"); err != nil {
		t.Fatalf("the charger's own password in the address was refused: %v", err)
	}
	// The Basic header form is unchanged.
	client := ws.NewClient()
	client.SetBasicAuth("ftw", testShared)
	if _, _, err := dialChargePoint16(t, wsURL(srv.cfg.Port), "shed", client, nil); err != nil {
		t.Fatalf("a Basic-auth charger at /<name> was refused: %v", err)
	}

	waitFor(t, func() bool {
		snap := srv.Handler().Snapshot()
		return snap["carport"].Online && snap["garage"].Online && snap["shed"].Online
	})
	snap := srv.Handler().Snapshot()
	if !snap["carport"].Pending {
		t.Error("an unnamed charger that carried the password in its address was not pending")
	}
	if snap["garage"].Pending {
		t.Error("a charger a loadpoint names was pending after connecting with its address password")
	}
	for id := range snap {
		if strings.Contains(id, "secret") {
			t.Errorf("a password became a charger name: %q", id)
		}
	}
}

// After the password, nothing differs: a charger that carried it in the
// address is quarantined, and reports, exactly as one that sent a header.
func TestAddressPasswordChargerIsPendingLikeABasicOne(t *testing.T) {
	tel := telemetry.NewStore()
	srv := credentialServerWith(t, tel, false)

	viaAddress, _, err := dialChargePoint16(t, wsURL(srv.cfg.Port)+"/"+testShared, "by-address", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := ws.NewClient()
	client.SetBasicAuth("ftw", testShared)
	viaHeader, _, err := dialChargePoint16(t, wsURL(srv.cfg.Port), "by-header", client, nil)
	if err != nil {
		t.Fatal(err)
	}
	mv := []types.MeterValue{{
		Timestamp:    types.NewDateTime(time.Now()),
		SampledValue: []types.SampledValue{{Value: "7200", Measurand: types.MeasurandPowerActiveImport, Unit: types.UnitOfMeasureW}},
	}}
	for _, cp := range []ocpp16.ChargePoint{viaAddress, viaHeader} {
		if _, err := cp.BootNotification("Chargestorm", "CTEK"); err != nil {
			t.Fatalf("boot: %v", err)
		}
		if _, err := cp.MeterValues(1, mv); err != nil {
			t.Fatalf("meter values: %v", err)
		}
	}

	waitFor(t, func() bool {
		snap := srv.Handler().Snapshot()
		return snap["by-address"].PowerW == 7200 && snap["by-header"].PowerW == 7200
	})
	snap := srv.Handler().Snapshot()
	a, b := snap["by-address"], snap["by-header"]
	if !a.Pending || !b.Pending {
		t.Fatalf("both should be pending: address %+v, header %+v", a, b)
	}
	if a.Online != b.Online || a.Version != b.Version || a.Vendor != b.Vendor || a.Model != b.Model {
		t.Errorf("the two chargers differ: address %+v, header %+v", a, b)
	}
	for _, id := range []string{"by-address", "by-header"} {
		if r := tel.Get(id, telemetry.DerEV); r != nil {
			t.Errorf("pending charger %s reached telemetry: %+v", id, r)
		}
	}
}

// waitFor polls cond for up to two seconds.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met within 2 s")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestAddressPasswordRefusals(t *testing.T) {
	srv := credentialServer(t, false, "garage")
	tests := []struct {
		name   string
		prefix string
		id     string
		want   int
	}{
		// A per-charger entry is the point of per-charger credentials:
		// the shared password must not buy its name, in either form.
		{name: "shared password for a charger with its own", prefix: "/" + testShared, id: "garage", want: http.StatusUnauthorized},
		{name: "wrong password", prefix: "/not-it", id: "carport", want: http.StatusUnauthorized},
		{name: "another charger's password", prefix: "/" + testOwn, id: "carport", want: http.StatusUnauthorized},
		{name: "three parts", prefix: "/ocpp/" + testShared, id: "carport", want: http.StatusNotFound},
		// A charger that does not append its name dials /<password>. That
		// must not become a pending charger named after the password.
		{name: "password where the name belongs", prefix: "", id: testShared, want: http.StatusNotFound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := ws.NewClient()
			if tc.prefix == "" {
				client.SetBasicAuth("ftw", testShared)
			}
			_, _, err := dialChargePoint16(t, wsURL(srv.cfg.Port)+tc.prefix, tc.id, client, nil)
			if got := httpStatus(err); got != tc.want {
				t.Fatalf("got status %d (%v), want %d", got, err, tc.want)
			}
		})
	}
	if _, ok := srv.Handler().Snapshot()[testShared]; ok {
		t.Error("a password became a charger name")
	}
}

// A charger that sends both a Basic header and an address password has both
// checked. Either one wrong refuses it.
func TestBasicHeaderAndAddressPasswordMustBothHold(t *testing.T) {
	srv := credentialServer(t, false)
	dial := func(t *testing.T, id, pathPass, headerPass string) error {
		t.Helper()
		client := ws.NewClient()
		client.SetBasicAuth("ftw", headerPass)
		_, stop, err := dialChargePoint16(t, wsURL(srv.cfg.Port)+"/"+pathPass, id, client, nil)
		stop()
		return err
	}
	if err := dial(t, "both-right", testShared, testShared); err != nil {
		t.Errorf("both right was refused: %v", err)
	}
	if err := dial(t, "header-wrong", testShared, "nope"); httpStatus(err) != http.StatusUnauthorized {
		t.Errorf("a wrong header behind a right address password: %v", err)
	}
	if err := dial(t, "address-wrong", "nope", testShared); httpStatus(err) != http.StatusUnauthorized {
		t.Errorf("a wrong address password in front of a right header: %v", err)
	}
}

func TestAddressPasswordOn201(t *testing.T) {
	srv := credentialServer(t, true)
	url := func(pass string) string { return fmt.Sprintf("ws://127.0.0.1:%d/%s", srv.cfg.PortV201, pass) }
	if _, _, err := dialChargingStation201(t, url(testShared), "station", nil); err != nil {
		t.Fatalf("the shared password in a 2.0.1 address was refused: %v", err)
	}
	if _, _, err := dialChargingStation201(t, url("nope"), "other", nil); httpStatus(err) != http.StatusUnauthorized {
		t.Fatalf("a wrong 2.0.1 address password: %v", err)
	}
}

// Refusals used to leave no trace. Now each says why, from where, once a
// minute — and never what the charger sent as a password.
func TestRefusedHandshakeIsLoggedOnceWithoutTheSecret(t *testing.T) {
	logs := captureLog(t)
	srv := credentialServer(t, false)

	for range 3 {
		if err := dialWithAddressPassword(t, srv.cfg.Port, "wrong-secret-123", "carport"); httpStatus(err) != http.StatusUnauthorized {
			t.Fatalf("a wrong address password: %v", err)
		}
	}
	lines := logs.refusals()
	if len(lines) != 1 {
		t.Fatalf("three refusals from one address logged %d lines, want 1:\n%s", len(lines), logs)
	}
	if !strings.Contains(lines[0], "password in the address is wrong") || !strings.Contains(lines[0], "127.0.0.1") {
		t.Errorf("the line does not say why or from where: %s", lines[0])
	}
	for _, secret := range []string{"wrong-secret-123", testShared, testOwn} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("the log holds %q:\n%s", secret, logs)
		}
	}
}

// The commonest silent failure: a charger at /<name> that sends no password.
// The line says so, and names the address form that carries one. It does not
// name the charger: the one part of the address could be an old password the
// owner typed where the name belongs.
func TestMissingBasicAuthIsLogged(t *testing.T) {
	logs := captureLog(t)
	srv := credentialServer(t, false)

	const oldPassword = "last-years-secret"
	if _, _, err := dialChargePoint16(t, wsURL(srv.cfg.Port), oldPassword, nil, nil); httpStatus(err) != http.StatusUnauthorized {
		t.Fatalf("no password at all: %v", err)
	}
	lines := logs.refusals()
	if len(lines) != 1 || !strings.Contains(lines[0], "no password sent") || !strings.Contains(lines[0], "<password>/<name>") {
		t.Fatalf("want one line naming the missing password and the address form:\n%s", logs)
	}
	if strings.Contains(logs.String(), oldPassword) {
		t.Errorf("the log quotes the address:\n%s", logs)
	}
}

// The address form changes where the password travels, not the TLS gates. With
// client certificates on, the certificate must still name the charger.
func TestAddressPasswordKeepsClientCertificates(t *testing.T) {
	bundle := issueMTLSBundle(t)
	srv := startOCPP(t, Config{
		Enabled:            true,
		Bind:               "127.0.0.1",
		HeartbeatIntervalS: 60,
		Username:           "ftw",
		Password:           testShared,
		TLS: &TLSConfig{
			CertFile:     bundle.serverCertFile,
			KeyFile:      bundle.serverKeyFile,
			ClientCAFile: bundle.clientCAFile,
		},
	}, telemetry.NewStore(), false)

	connect := func(t *testing.T, id string, cert tls.Certificate) error {
		t.Helper()
		client := ws.NewTLSClient(&tls.Config{
			MinVersion:   tls.VersionTLS12,
			RootCAs:      bundle.serverPool,
			Certificates: []tls.Certificate{cert},
			ServerName:   "127.0.0.1",
		})
		_, stop, err := dialChargePoint16(t, fmt.Sprintf("wss://127.0.0.1:%d/%s", srv.cfg.Port, testShared), id, client, nil)
		stop()
		return err
	}
	if err := connect(t, "carport", bundle.garage); err == nil {
		t.Fatal("garage's certificate connected as carport with the address password")
	}
	if err := connect(t, "garage", bundle.garage); err != nil {
		t.Fatalf("garage's own certificate with the address password was refused: %v", err)
	}
}

// Each path shape that cannot reach a charger is logged as such, without
// quoting the path.
func TestBadAddressIsLogged(t *testing.T) {
	logs := captureLog(t)
	srv := credentialServer(t, false)

	if err := dialWithAddressPassword(t, srv.cfg.Port, "ocpp/"+testShared, "carport"); httpStatus(err) != http.StatusNotFound {
		t.Fatalf("three parts: %v", err)
	}
	lines := logs.refusals()
	if len(lines) != 1 || !strings.Contains(lines[0], "3 parts") {
		t.Fatalf("want one line counting the parts:\n%s", logs)
	}
	if strings.Contains(logs.String(), testShared) || strings.Contains(logs.String(), "ocpp/") {
		t.Errorf("the log quotes the path:\n%s", logs)
	}
}

// A 2.0.1 charger dialling the 1.6 port passes every gate, and the library
// then closes it for the version it asked for.
func TestWrongOCPPVersionIsLogged(t *testing.T) {
	logs := captureLog(t)
	_, srv := startServer(t, telemetry.NewStore())

	_, stop, _ := dialChargingStation201(t, wsURL(srv.cfg.Port), "station", nil)
	stop()
	lines := logs.refusals()
	if len(lines) != 1 || !strings.Contains(lines[0], "no OCPP version this port speaks") || !strings.Contains(lines[0], "ocpp2.0.1") {
		t.Fatalf("want one line naming the version asked for:\n%s", logs)
	}
}

// A charger that redials while its old socket is still open is refused. To
// the charger that looks like a wrong password, so the log says what it is.
func TestDuplicateHandshakeIsLogged(t *testing.T) {
	logs := captureLog(t)
	srv := credentialServer(t, false, "carport")

	first := ws.NewClient()
	first.SetBasicAuth("ftw", testShared)
	if _, _, err := dialChargePoint16(t, wsURL(srv.cfg.Port), "carport", first, nil); err != nil {
		t.Fatalf("first connection: %v", err)
	}
	second := ws.NewClient()
	second.SetBasicAuth("ftw", testShared)
	if _, _, err := dialChargePoint16(t, wsURL(srv.cfg.Port), "carport", second, nil); err == nil {
		t.Fatal("a second socket for a connected charger was admitted")
	}
	lines := logs.refusals()
	if len(lines) != 1 || !strings.Contains(lines[0], "already connected on another socket") || !strings.Contains(lines[0], "carport") {
		t.Fatalf("want one line naming the open socket:\n%s", logs)
	}
}

func TestRefusalLogLimitsEachAddress(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	l := newRefusalLog()
	l.now = func() time.Time { return now }

	if _, ok := l.allow("192.168.1.50:40001"); !ok {
		t.Fatal("the first refusal was not logged")
	}
	for port := 40002; port < 40012; port++ {
		if _, ok := l.allow(fmt.Sprintf("192.168.1.50:%d", port)); ok {
			t.Fatal("a retry within the minute was logged; the port must not matter")
		}
	}
	if _, ok := l.allow("192.168.1.51:40001"); !ok {
		t.Error("another address was held back by the first")
	}
	now = now.Add(refusalLogEvery)
	repeats, ok := l.allow("192.168.1.50:40100")
	if !ok || repeats != 10 {
		t.Errorf("after a minute: logged %v with %d held back, want true and 10", ok, repeats)
	}
}

func TestSplitAddress(t *testing.T) {
	tests := []struct {
		prefix, path   string
		id, pass       string
		reasonContains string
	}{
		{prefix: "/", path: "/garage", id: "garage"},
		{prefix: "/", path: "/s3cret/garage", id: "garage", pass: "s3cret"},
		{prefix: "/ocpp/", path: "/ocpp/garage", id: "garage"},
		{prefix: "/ocpp/", path: "/ocpp/s3cret/garage", id: "garage", pass: "s3cret"},
		{prefix: "/", path: "/", reasonContains: "no charger name"},
		{prefix: "/", path: "/a/b/garage", reasonContains: "3 parts"},
		{prefix: "/", path: "/garage/", reasonContains: "empty part"},
		{prefix: "/ocpp/", path: "/garage", reasonContains: "does not start with /ocpp/"},
	}
	for _, tc := range tests {
		id, pass, reason := splitAddress(tc.prefix, tc.path)
		if id != tc.id || pass != tc.pass {
			t.Errorf("%s under %s: got id %q pass %q, want %q %q", tc.path, tc.prefix, id, pass, tc.id, tc.pass)
		}
		if (tc.reasonContains == "") != (reason == "") || !strings.Contains(reason, tc.reasonContains) {
			t.Errorf("%s under %s: reason %q, want one containing %q", tc.path, tc.prefix, reason, tc.reasonContains)
		}
		if tc.pass != "" && strings.Contains(reason, tc.pass) {
			t.Errorf("the reason quotes the password: %q", reason)
		}
	}
}

// The address password follows the Basic rules: one of its own for a charger
// that has one, the shared one for every other.
func TestPathCredentialFollowsBasicRules(t *testing.T) {
	a := newAuthorizer(&Config{Username: "ftw", Password: testShared, ChargerSecrets: map[string]string{"garage": testOwn}})
	tests := []struct {
		id, pass   string
		user, want string
		ok         bool
	}{
		{id: "garage", pass: testOwn, user: "garage", want: testOwn, ok: true},
		{id: "garage", pass: testShared},
		{id: "carport", pass: testShared, user: "ftw", want: testShared, ok: true},
		{id: "carport", pass: testOwn},
		{id: "carport", pass: "nope"},
	}
	for _, tc := range tests {
		user, pass, ok := a.pathCredential(tc.id, tc.pass)
		if ok != tc.ok || user != tc.user || pass != tc.want {
			t.Errorf("%s with %q: got %q %q %v", tc.id, tc.pass, user, pass, ok)
		}
		if ok && (!a.basicAuth(user, pass) || !a.checkClient(tc.id, requestFrom(t, user, pass, ""))) {
			t.Errorf("%s: the credential it stands for does not pass the Basic gates", tc.id)
		}
	}
	if newAuthorizer(&Config{}).isPassword("") {
		t.Error("an empty name matched an unset password")
	}
}

// logBuffer collects slog output from the server goroutines.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func (l *logBuffer) refusals() []string {
	var out []string
	for _, line := range strings.Split(l.String(), "\n") {
		if strings.Contains(line, "charger connection refused") {
			out = append(out, line)
		}
	}
	return out
}

// captureLog sends the default slog logger to a buffer until the test ends.
// slog.SetDefault also redirects the log package, so that is put back too.
func captureLog(t *testing.T) *logBuffer {
	t.Helper()
	logs := &logBuffer{}
	prev, w, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() {
		slog.SetDefault(prev)
		log.SetOutput(w)
		log.SetFlags(flags)
	})
	return logs
}
