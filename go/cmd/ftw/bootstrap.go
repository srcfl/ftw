package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/srcfl/ftw/go/internal/api"
	"github.com/srcfl/ftw/go/internal/arp"
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/evcloud"
	modbuscli "github.com/srcfl/ftw/go/internal/modbus"
	mqttcli "github.com/srcfl/ftw/go/internal/mqtt"
	"github.com/srcfl/ftw/go/internal/prices"
)

// runBootstrap serves the setup wizard when config.yaml does not exist yet.
func runBootstrap(configPath, webDir, driverDir string) {
	if homeAssistantIngressEnabled() {
		slog.Info("no config found — starting setup wizard", "access", "Home Assistant ingress")
	} else {
		slog.Info("no config found — starting setup wizard", "url", "http://localhost:8080/setup")
	}

	mux := http.NewServeMux()
	var initialWriteMu sync.Mutex
	// Both first-run choices share one write lock. A late wizard request must
	// not replace an assistant installation which has already started.
	saveInitial := func(cfg *config.Config, session initialSession) error {
		initialWriteMu.Lock()
		defer initialWriteMu.Unlock()
		return saveInitialConfig(configPath, cfg, session)
	}
	mux.HandleFunc("POST /api/setup/assistant", bootstrapAssistant(saveInitial, func() error { return execCurrentProcess(nil) }))
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/setup", http.StatusFound)
			return
		}
		serveStatic(w, r, webDir)
	})
	// An assistant's connection page opens /connect. A new box first starts
	// from the welcome page; the browser keeps the fragment, with the code,
	// across this redirect. Relative, so it stays under Home Assistant's
	// ingress prefix.
	mux.HandleFunc("GET /connect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "setup", http.StatusFound)
	})
	mux.HandleFunc("GET /setup", func(w http.ResponseWriter, r *http.Request) {
		path := filepath.Join(webDir, "setup.html")
		w.Header().Set("Cache-Control", "no-cache, must-revalidate")
		http.ServeFile(w, r, path)
	})
	mux.HandleFunc("GET /api/prices/zones", bootstrapPriceZones)
	mux.HandleFunc("GET /api/drivers/catalog", func(w http.ResponseWriter, _ *http.Request) {
		entries, err := drivers.LoadCatalogMulti(config.UserDriversDirOverride, driverDir)
		if err != nil {
			writeBootstrapJSON(w, http.StatusOK, map[string]any{
				"path": driverDir, "entries": []any{}, "error": err.Error(),
			})
			return
		}
		writeBootstrapJSON(w, http.StatusOK, map[string]any{"path": driverDir, "entries": entries})
	})
	// The guide names what the scan finds and tests each device as it is
	// added, before anything is saved, as Settings does.
	driverTest, scan := api.FirstRunProbes(firstRunProbeDeps(configPath, driverDir))
	mux.Handle("POST /api/drivers/test", driverTest)
	mux.Handle("GET /api/scan", scan)
	mux.HandleFunc("GET /api/ev/providers", func(w http.ResponseWriter, _ *http.Request) {
		writeBootstrapJSON(w, http.StatusOK, evcloud.Describe())
	})
	mux.HandleFunc("POST /api/ev/chargers", func(w http.ResponseWriter, r *http.Request) {
		var cfg config.EVCharger
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&cfg); err != nil {
			writeBootstrapJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
			return
		}
		cfg.Normalize()
		if cfg.Provider == "" {
			cfg.Provider = "easee"
		}
		p, err := evcloud.Get(cfg.Provider)
		if err != nil {
			writeBootstrapJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		desc := p.Describe()
		if err := cfg.Validate(); err != nil {
			writeBootstrapJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if desc.NeedsAuth && cfg.Password == "" {
			writeBootstrapJSON(w, http.StatusBadRequest, map[string]string{"error": "password required"})
			return
		}
		chargers, err := p.ListChargers(&cfg)
		if err != nil {
			writeBootstrapJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
		writeBootstrapJSON(w, http.StatusOK, chargers)
	})
	mux.HandleFunc("POST /api/config", bootstrapConfig(configPath, saveInitial, func() error { return execCurrentProcess(nil) }))

	srv := newHTTPServer(":8080", secureBootstrapMutations(mux))
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("bootstrap server", "err", err)
		os.Exit(1)
	}
}

// firstRunProbeDeps gives the guide's scan and device test the same Modbus
// and MQTT clients and the same drivers the running box uses.
func firstRunProbeDeps(configPath, driverDir string) api.Deps {
	modbusEngine := modbuscli.NewEngine()
	return api.Deps{
		ConfigPath:    configPath,
		DriverDir:     driverDir,
		UserDriverDir: config.UserDriversDirOverride,
		DriverMQTTFactory: func(name string, c *config.MQTTConfig) (drivers.MQTTCap, error) {
			return mqttcli.DialWithOptions(c.Host, c.Port, c.Username, c.Password, "ftw-"+name, c.AllowUnverifiedLocal)
		},
		DriverModbusFactory: func(name string, c *config.ModbusConfig) (drivers.ModbusCap, error) {
			return modbusEngine.Open(c.Host, c.Port, c.UnitID, c.AllowUnverifiedLocal)
		},
		DriverARPLookup: arp.Lookup,
	}
}

// bootstrapConfig saves the wizard's settings, with the house password it
// asked for, then restarts into the normal server.
func bootstrapConfig(configPath string, save func(*config.Config, initialSession) error, restart func() error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		r.Body.Close()
		if err != nil {
			writeBootstrapJSON(w, http.StatusBadRequest, map[string]string{"error": "read body: " + err.Error()})
			return
		}
		var cfg config.Config
		if err := json.Unmarshal(body, &cfg); err != nil {
			writeBootstrapJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json: " + err.Error()})
			return
		}
		if err := cfg.Validate(); err != nil {
			writeBootstrapJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
			return
		}
		if err := applyInitialHousePassword(r, body, &cfg); err != nil {
			writeBootstrapJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		session, token, err := firstSignIn(cfg.LANPasswordHash)
		if err != nil {
			writeBootstrapJSON(w, http.StatusInternalServerError, map[string]string{"error": "sign-in: " + err.Error()})
			return
		}
		if err := save(&cfg, session); err != nil {
			writeBootstrapJSON(w, http.StatusInternalServerError, map[string]string{"error": "write config: " + err.Error()})
			return
		}
		if token != "" {
			api.SetInitialLANSessionCookie(w, token)
		}
		slog.Info("config written by setup wizard — restarting", "path", configPath)
		writeBootstrapJSON(w, http.StatusOK, map[string]string{"status": "ok", "restart": "true"})
		go func() {
			if err := restart(); err != nil {
				slog.Error("bootstrap re-exec failed", "err", err)
			}
		}()
	}
}

// initialSession is the sign-in a new box keeps for the browser that chose
// its house password; empty when there is no password to sign in with.
type initialSession struct {
	digest    string
	expiresMS int64
}

// firstSignIn makes that sign-in when the first settings carry a house
// password. The token goes in the browser's cookie, the digest in the store.
func firstSignIn(passwordHash string) (initialSession, string, error) {
	if passwordHash == "" {
		return initialSession{}, "", nil
	}
	token, digest, expires, err := api.NewInitialLANSession()
	if err != nil {
		return initialSession{}, "", err
	}
	return initialSession{digest: digest, expiresMS: expires}, token, nil
}

func saveInitialConfig(path string, cfg *config.Config, session initialSession) error {
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		return fmt.Errorf("settings already exist or cannot be checked; reload the box instead of starting again")
	}
	// A lost locator is a recovery case, never a new household. Check both
	// the default working directory and the seed's directory without opening
	// or creating a database.
	for _, db := range []string{"state.db", filepath.Join(filepath.Dir(path), "state.db")} {
		if _, err := os.Lstat(db); !os.IsNotExist(err) {
			return fmt.Errorf("existing data found at %s; restore its settings locator before setup", db)
		}
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	if cfg.API.LANAuth {
		return saveInitialAssistantStorage(path, cfg, session)
	}
	return config.SaveAtomic(path, cfg)
}

func bootstrapAssistant(save func(*config.Config, initialSession) error, restart func() error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Confirmed bool   `json:"confirmed"`
			Password  string `json:"password"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&q); err != nil || !q.Confirmed {
			writeBootstrapJSON(w, http.StatusBadRequest, map[string]string{"error": "confirm starting an empty measurement installation"})
			return
		}
		if err := dec.Decode(new(any)); err != io.EOF {
			writeBootstrapJSON(w, http.StatusBadRequest, map[string]string{"error": "send one setup request"})
			return
		}
		// A house password is optional. Without one, the box has no owner
		// yet, so whoever reaches its page lets the first assistant in, as
		// they could choose the first password (firstAccess in internal/api).
		var hash string
		var err error
		if q.Password != "" && !api.HomeAssistantIngress(r) {
			hash, err = api.HashInitialLANPassword(q.Password)
		}
		if err != nil {
			writeBootstrapJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		cfg := config.NewSetup()
		cfg.API.LANAuth, cfg.LANPasswordHash = hash != "", hash
		session, token, err := firstSignIn(hash)
		if err != nil {
			writeBootstrapJSON(w, http.StatusInternalServerError, map[string]string{"error": "sign-in: " + err.Error()})
			return
		}
		if err := save(cfg, session); err != nil {
			writeBootstrapJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		if token != "" {
			api.SetInitialLANSessionCookie(w, token)
		}
		writeBootstrapJSON(w, http.StatusOK, map[string]any{"saved": true, "restart_pending": true, "next": "/connect"})
		go func() {
			if err := restart(); err != nil {
				slog.Error("assistant setup restart failed", "err", err)
			}
		}()
	}
}

// applyInitialHousePassword locks a new box with the house password the
// wizard asked for, beside its settings. Home Assistant signs its users in
// itself and sends none. A script that posts settings without one leaves the
// lock off, as before; the page asks for a password later.
func applyInitialHousePassword(r *http.Request, body []byte, cfg *config.Config) error {
	var q struct {
		HousePassword string `json:"house_password"`
	}
	if err := json.Unmarshal(body, &q); err != nil || q.HousePassword == "" || api.HomeAssistantIngress(r) {
		return nil
	}
	hash, err := api.HashInitialLANPassword(q.HousePassword)
	if err != nil {
		return err
	}
	cfg.API.LANAuth, cfg.LANPasswordHash = true, hash
	return nil
}

// Bootstrap needs the same country/zone choices before any config exists.
func bootstrapPriceZones(w http.ResponseWriter, _ *http.Request) {
	zones := prices.Zones()
	items := make([]map[string]string, 0, len(zones))
	for _, z := range zones {
		items = append(items, map[string]string{
			"code": z.Code, "country": z.Country, "currency": z.Currency, "name": z.Name(),
		})
	}
	writeBootstrapJSON(w, http.StatusOK, map[string]any{"zones": items})
}

func secureBootstrapMutations(next http.Handler) http.Handler {
	return api.WithSecurityHeaders(api.Authenticate(next, apiMutationPolicy()))
}

func serveStatic(w http.ResponseWriter, r *http.Request, webDir string) {
	clean := filepath.Clean(filepath.Join(webDir, r.URL.Path))
	absWeb, _ := filepath.Abs(webDir)
	absPath, _ := filepath.Abs(clean)
	if !strings.HasPrefix(absPath, absWeb+string(filepath.Separator)) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Cache-Control", "no-cache, must-revalidate")
	http.ServeFile(w, r, clean)
}

func writeBootstrapJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
