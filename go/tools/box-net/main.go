// Command ftw-box-net connects an FTW box to the home network.
//
// The box is reached by cable first. Without a network, or until FTW is set
// up, it opens its own Wi-Fi network named on the box's label, where a page
// lets the owner choose the home Wi-Fi. On the home network it answers port
// 80, so http://ftw.local leads to FTW's own page.
//
// It runs only on the FTW box image, as its own unprivileged user, and asks
// NetworkManager for every change over D-Bus.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func main() {
	listen := flag.String("listen", ":80", "address for the setup page and the redirect to FTW")
	boxFile := flag.String("box", "/boot/firmware/ftw-box.json", "the label file written when the card was made")
	core := flag.String("core", "http://127.0.0.1:8080", "FTW's local address")
	corePort := flag.Int("core-port", 8080, "port the redirect sends browsers to")
	apAddr := flag.String("ap-address", "10.42.0.1/24", "the box's address on its own network")
	lock := flag.String("setup-lock", "/run/ftw/setup.lock", "the file FTW holds while a phone sets the box up over Bluetooth (its FTW_SETUP_LOCK)")
	demo := flag.Bool("demo", false, "serve the setup page with made-up networks, for review in a browser; changes nothing")
	demoCable := flag.Bool("demo-cable", false, "with -demo: show a box that also has a cable")
	flag.Parse()

	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))

	prefix, err := netip.ParsePrefix(*apAddr)
	if err != nil {
		slog.Error("bad -ap-address", "err", err)
		os.Exit(2)
	}
	box, err := loadBox(*boxFile)
	if err != nil {
		// Still serve the redirect: the cable path works without a label.
		slog.Warn("no label file; the box will not open its own network", "err", err)
		box = nil
	}
	host, _ := os.Hostname()
	host = strings.TrimSuffix(host, ".local")
	if host == "" {
		host = "ftw"
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var ctl *Controller
	if *demo {
		// Every request counts as one from the box's own network.
		prefix = netip.MustParsePrefix("127.0.0.1/32")
		box = &Box{ID: "DEMO", WifiPassword: "demo-pass-1234"}
		host = "ftw"
		state := coreRunning
		if *demoCable {
			state = coreSetup
		}
		ctl = newController(newDemoNet(*demoCable), func(context.Context) CoreState { return state }, box, prefix, time.Now)
		ctl.startAP(ctx, "demo")
	} else {
		nmc, err := dialNM()
		if err != nil {
			slog.Error("cannot reach NetworkManager", "err", err)
			os.Exit(1)
		}
		if err := nmc.EnableWifi(ctx); err != nil {
			slog.Warn("could not switch Wi-Fi on", "err", err)
		}
		ctl = newController(nmc, coreProbe(*core), box, prefix, time.Now)
		ctl.clients = arpClients("/proc/net/arp", "wlan0")
		ctl.resetRadio = func(ctx context.Context) error { return nmc.StartUnit(ctx, wifiResetUnit) }
		ctl.phoneSetup = setupLock(*lock, time.Now)
	}
	go ctl.Run(ctx, 5*time.Second)

	handler := &server{ctl: ctl, apAddr: prefix.Addr(), apNet: prefix.Masked(), corePort: *corePort, hostname: host}
	if *demo {
		_, port, _ := net.SplitHostPort(*listen)
		handler.home = "http://127.0.0.1:" + port + "/"
	}

	srv := &http.Server{
		Addr:              *listen,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    8 << 10,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
	slog.Info("ftw-box-net running", "listen", *listen, "box", boxSSID(box), "hostname", host+".local")
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("listen", "err", err)
		os.Exit(1)
	}
}

// setupLockMost is the longest the radio is left to a phone. FTW lets go
// after half an hour itself (nearby.SetupMost); a file older than this was
// left by an FTW that hangs, and the box must still open its own network.
const setupLockMost = 40 * time.Minute

// setupLock reports whether FTW holds path: a phone is setting the box up.
func setupLock(path string, now func() time.Time) func() bool {
	return func() bool {
		info, err := os.Stat(path)
		return err == nil && now().Sub(info.ModTime()) < setupLockMost
	}
}

func boxSSID(b *Box) string {
	if b == nil {
		return ""
	}
	return b.SSID()
}

// coreProbe asks FTW whether it is new. A new box serves only the setup
// wizard, and there /api/health does not exist.
func coreProbe(base string) func(context.Context) CoreState {
	client := &http.Client{Timeout: 2 * time.Second}
	return func(ctx context.Context) CoreState {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/health", nil)
		if err != nil {
			return coreUnknown
		}
		resp, err := client.Do(req)
		if err != nil {
			return coreUnknown
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return coreSetup
		}
		return coreRunning
	}
}
