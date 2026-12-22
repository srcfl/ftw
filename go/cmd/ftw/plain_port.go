package main

import (
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/srcfl/ftw/go/internal/drivers"
)

// The address people are told is http://ftw.local, with no port. A browser
// asks port 80 for it, and FTW's page is on its own port, 8080 by default.
// Core answers port 80 with a redirect to that page, so the short address
// works. The page stays on one origin: the redirect never serves the page
// itself, and a request on port 80 reaches no route.
//
// Port 80 needs a privilege: the native service gives Core
// CAP_NET_BIND_SERVICE (deploy/ftw-native.service). Without it, or when
// another program holds the port, Core says so once and goes on.

const plainHTTPPort = 80

// plainPortWanted says whether Core should answer port 80 at all. On a card
// from the retired box image (ADR 0013) its own network program, ftw-box-net,
// answers it (ftw-box.json is its mark); keep this until those cards are
// reflashed (ADR 0007 decision 9). Home Assistant opens FTW through its own page, and a Core on port 80 has
// nothing to send on.
func plainPortWanted(apiPort int, boxFile string) bool {
	if apiPort == plainHTTPPort || apiPort <= 0 {
		return false
	}
	if os.Getenv("FTW_BUNDLE") == "home_assistant_addon" {
		return false
	}
	if boxFile != "" {
		if _, err := os.Stat(boxFile); err == nil {
			return false
		}
	}
	return true
}

var plainPortHostPattern = regexp.MustCompile(`^[A-Za-z0-9.-]{1,253}$`)

// plainPortRedirect sends a browser from port 80 to the same name on
// apiPort, path and query kept: http://ftw.local/setup becomes
// http://ftw.local:8080/setup.
func plainPortRedirect(apiPort int) http.Handler {
	port := strconv.Itoa(apiPort)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "FTW's page is on port "+port, http.StatusMethodNotAllowed)
			return
		}
		target := "http://" + net.JoinHostPort(plainPortHost(r), port) + r.URL.RequestURI()
		http.Redirect(w, r, target, http.StatusFound)
	})
}

// plainPortHost is the name the browser used, without a port. A name that
// is no host name is replaced by the address the request reached.
func plainPortHost(r *http.Request) string {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Unmap().String()
	}
	if plainPortHostPattern.MatchString(host) {
		return host
	}
	if addr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		if ap, err := netip.ParseAddrPort(addr.String()); err == nil {
			return ap.Addr().Unmap().String()
		}
	}
	return "ftw.local"
}

// startPlainPortRedirect answers port 80 when it can, and returns whether
// it does. It never stops Core.
func startPlainPortRedirect(apiPort int, boxFile string) bool {
	if !plainPortWanted(apiPort, boxFile) {
		return false
	}
	addr := ":" + strconv.Itoa(plainHTTPPort)
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		reason := "could not open port 80"
		switch {
		case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
			reason = "no permission for port 80; the page is at its own port"
		case errors.Is(err, syscall.EADDRINUSE):
			reason = "another program answers port 80"
		}
		slog.Info("http://ftw.local without a port is not answered", "reason", reason, "port", apiPort, "err", err)
		return false
	}
	srv := &http.Server{
		Handler:           plainPortRedirect(apiPort),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      5 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	go func() {
		if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Warn("port 80 redirect stopped", "err", err)
		}
	}()
	slog.Info("port 80 sends browsers to FTW's page", "port", apiPort)
	return true
}

// guardSelfPorts keeps drivers off the box's own API port and, when Core
// answers it, port 80, whose redirect leads to the same API.
func guardSelfPorts(apiPort int, plain bool) {
	if plain {
		drivers.SetSelfAPIPorts(apiPort, plainHTTPPort)
		return
	}
	drivers.SetSelfAPIPorts(apiPort)
}
