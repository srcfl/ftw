// ftw — Home Energy Management System.
//
// Don't Panic 🐬
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	// Embed the zoneinfo database as a fallback. The image's system tree still
	// wins whenever it is present; this exists so time.Local can never silently
	// degrade to UTC and mis-time price and plan windows if a base image ships
	// without tzdata. The failure it guards against is invisible — production
	// code reads time.Local, and the tzdata tests skip rather than fail — so the
	// ~450 KB is worth it.
	_ "time/tzdata"

	"github.com/srcfl/ftw/go/internal/api"
	"github.com/srcfl/ftw/go/internal/appuplink"
	"github.com/srcfl/ftw/go/internal/arp"
	"github.com/srcfl/ftw/go/internal/backup"
	"github.com/srcfl/ftw/go/internal/battery"
	"github.com/srcfl/ftw/go/internal/cars"
	"github.com/srcfl/ftw/go/internal/communitycase"
	"github.com/srcfl/ftw/go/internal/components"
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/currency"
	"github.com/srcfl/ftw/go/internal/devtools"
	"github.com/srcfl/ftw/go/internal/drivercontrol"
	"github.com/srcfl/ftw/go/internal/driverinventory"
	"github.com/srcfl/ftw/go/internal/driverlab"
	"github.com/srcfl/ftw/go/internal/driverrepo"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/events"
	"github.com/srcfl/ftw/go/internal/fleetping"
	"github.com/srcfl/ftw/go/internal/forecast"
	"github.com/srcfl/ftw/go/internal/ftwcli"
	"github.com/srcfl/ftw/go/internal/gatewayidentity"
	"github.com/srcfl/ftw/go/internal/gridstate"
	"github.com/srcfl/ftw/go/internal/ha"
	"github.com/srcfl/ftw/go/internal/heatrun"
	"github.com/srcfl/ftw/go/internal/journal"
	"github.com/srcfl/ftw/go/internal/loadmodel"
	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/localzone"
	modbuscli "github.com/srcfl/ftw/go/internal/modbus"
	"github.com/srcfl/ftw/go/internal/mpc"
	mqttcli "github.com/srcfl/ftw/go/internal/mqtt"
	"github.com/srcfl/ftw/go/internal/notifications"
	"github.com/srcfl/ftw/go/internal/nova"
	"github.com/srcfl/ftw/go/internal/ocpp"
	"github.com/srcfl/ftw/go/internal/prices"
	"github.com/srcfl/ftw/go/internal/proxy"
	"github.com/srcfl/ftw/go/internal/pvmodel"
	"github.com/srcfl/ftw/go/internal/selftune"
	"github.com/srcfl/ftw/go/internal/selfupdate"
	"github.com/srcfl/ftw/go/internal/socfloor"
	"github.com/srcfl/ftw/go/internal/standby"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
	"github.com/srcfl/ftw/go/internal/thermaltwin"
	"github.com/srcfl/ftw/go/protocol/cloudwire"
)

// Version gets injected at build time via -ldflags. Defaults to "dev" for
// local runs.
var Version = "dev"

// CandidateTag gets injected into release container builds. It binds the
// binary to the one beta identity that produced the image manifest.
var CandidateTag = ""

// runtimeVersionFromImageTag lets one content-addressed image serve first as
// a beta candidate and then as stable without changing its bytes. Release
// images bake the stable product version into the binary. docker-compose
// supplies the immutable deployed tag. The process accepts only the stable
// identity and the exact beta identity bound into the binary at build time.
func runtimeVersionFromImageTag(baked, candidate, imageTag string) (string, bool) {
	imageTag = strings.TrimSpace(imageTag)
	if imageTag == "" {
		return baked, false
	}
	base, stable := releaseVersionBase(baked)
	if !stable || base != baked {
		return baked, false
	}
	if imageTag == baked {
		return baked, true
	}
	candidateBase, beta := releaseVersionBase(candidate)
	if !beta || candidateBase != baked || candidate == candidateBase || imageTag != candidate {
		return baked, false
	}
	return candidate, true
}

func releaseVersionBase(tag string) (string, bool) {
	if !strings.HasPrefix(tag, "v") {
		return "", false
	}
	base := tag
	if i := strings.Index(base, "-beta."); i >= 0 {
		if i+len("-beta.") == len(base) || !decimalDigits(base[i+len("-beta."):]) {
			return "", false
		}
		base = base[:i]
	} else if strings.Contains(base, "-") {
		return "", false
	}
	parts := strings.Split(strings.TrimPrefix(base, "v"), ".")
	if len(parts) != 3 {
		return "", false
	}
	for _, part := range parts {
		if part == "" || !decimalDigits(part) {
			return "", false
		}
	}
	return base, true
}

func decimalDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// siteIdentityLoad is the machine's own identity, not a user's.
//
// Bound is set when nova.key has been adopted into a hardware-protected
// binding. It outlived Home Link, which is what first needed it: the binding
// is what stops a box from quietly minting a replacement key and losing its
// Nova claim when the sidecar state is incomplete.
type siteIdentityLoad struct {
	Nova    *nova.Identity
	Bound   gatewayidentity.Identity
	Binding gatewayidentity.SoftwareBinding
}

func loadSiteIdentity(keyPath string) (siteIdentityLoad, error) {
	return loadSiteIdentityWith(
		keyPath,
		gatewayidentity.LoadBoundSoftwareIdentity,
		nova.LoadExistingIdentity,
		gatewayidentity.LoadOrCreateUnboundNovaIdentity,
	)
}

func loadSiteIdentityWith(
	keyPath string,
	loadBound func(string) (gatewayidentity.Identity, gatewayidentity.SoftwareBinding, error),
	loadNovaExisting func(string) (*nova.Identity, error),
	loadNovaUnbound func(string) (*nova.Identity, error),
) (siteIdentityLoad, error) {
	identity, binding, err := loadBound(keyPath)
	switch {
	case err == nil:
		if identity == nil {
			return siteIdentityLoad{}, errors.New("bound gateway identity is nil")
		}
		existing, loadErr := loadNovaExisting(keyPath)
		if loadErr != nil {
			return siteIdentityLoad{}, loadErr
		}
		if existing == nil {
			return siteIdentityLoad{}, errors.New("existing nova identity is nil")
		}
		publicKey := identity.PublicKey()
		if existing.PublicKeyHex() != hex.EncodeToString(publicKey) {
			return siteIdentityLoad{}, errors.New("nova and bound gateway identities use different keys")
		}
		publicHash := sha256.Sum256(publicKey)
		if binding.PublicKeySHA256 != hex.EncodeToString(publicHash[:]) {
			return siteIdentityLoad{}, errors.New("gateway binding key hash changed")
		}
		return siteIdentityLoad{
			Nova: existing, Bound: identity, Binding: binding,
		}, nil
	case errors.Is(err, gatewayidentity.ErrBindingNotAdopted),
		errors.Is(err, gatewayidentity.ErrUnsupportedBinding),
		errors.Is(err, fs.ErrNotExist):
		existing, existingErr := loadNovaExisting(keyPath)
		if existingErr == nil {
			if existing == nil {
				return siteIdentityLoad{}, errors.New("existing nova identity is nil")
			}
			return siteIdentityLoad{Nova: existing}, nil
		}
		if !errors.Is(existingErr, fs.ErrNotExist) {
			return siteIdentityLoad{}, existingErr
		}
		legacy, legacyErr := loadNovaUnbound(keyPath)
		if legacyErr != nil {
			return siteIdentityLoad{}, legacyErr
		}
		if legacy == nil {
			return siteIdentityLoad{}, errors.New("unbound nova identity is nil")
		}
		return siteIdentityLoad{Nova: legacy}, nil
	default:
		return siteIdentityLoad{}, err
	}
}

func runGatewayIdentityAdopt(args []string) {
	if err := adoptGatewayIdentity(args, os.Stdout); err != nil {
		slog.Error("gateway identity adoption failed", "err", err)
		os.Exit(2)
	}
}

func adoptGatewayIdentity(args []string, out io.Writer) error {
	return adoptGatewayIdentityWith(
		args,
		out,
		gatewayidentity.PreviewSoftwareBinding,
		gatewayidentity.ApplySoftwareBinding,
		gatewayidentity.LoadBoundSoftwareIdentity,
	)
}

// adoptGatewayIdentityWith binds an existing nova.key to this machine.
//
// The sidecar files it writes are still called nova.key.home-link.{state,json}
// and the confirmation is still domain-separated as home-link adoption. Those
// names are on disk on shipped boxes, so renaming them would orphan every
// gateway already adopted. The subcommand is not: it was only ever named after
// the first feature that needed a bound identity.
func adoptGatewayIdentityWith(
	args []string,
	out io.Writer,
	preview func(context.Context, string) (gatewayidentity.SoftwareBindingPreview, error),
	apply func(context.Context, string, string) (gatewayidentity.SoftwareBinding, error),
	load func(string) (gatewayidentity.Identity, gatewayidentity.SoftwareBinding, error),
) error {
	flags := flag.NewFlagSet("gateway-identity-adopt", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	keyPath := flags.String("key", "", "Path to the existing canonical nova.key")
	confirmation := flags.String("confirm", "", "Exact confirmation from a fresh preview")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || strings.TrimSpace(*keyPath) == "" {
		return errors.New("gateway-identity-adopt requires --key=<existing nova.key>")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if strings.TrimSpace(*confirmation) == "" {
		candidate, err := preview(ctx, *keyPath)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(
			out,
			"gateway_id=%s\nthree_word_name=%s\nkey_fingerprint_sha256=%s\nconfirmation=%s\n",
			candidate.Binding.GatewayID,
			candidate.ThreeWordName,
			candidate.KeyFingerprint,
			candidate.Confirmation,
		)
		return err
	}
	binding, err := apply(ctx, *keyPath, *confirmation)
	if err != nil {
		return err
	}
	identity, loaded, err := load(*keyPath)
	if err != nil {
		return err
	}
	if loaded != binding {
		return errors.New("adopted gateway identity changed while reopening")
	}
	if identity == nil {
		return errors.New("adopted gateway identity is nil")
	}
	name, err := gatewayidentity.ThreeWordName(binding.GatewayID)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(
		out,
		"gateway_id=%s\nthree_word_name=%s\nkey_fingerprint_sha256=%s\n",
		binding.GatewayID, name, binding.PublicKeySHA256,
	)
	return err
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == driverlab.HardwareArgument {
		if len(os.Args) != 2 || driverlab.RunHardwareWorker(os.Stdin, os.Stdout) != nil {
			os.Exit(1)
		}
		return
	}
	exitCode := 0
	reexecAfterShutdown := false
	defer func() {
		afterShutdown(reexecAfterShutdown, exitCode, syscall.Exec, os.Exit)
	}()
	imageTag := os.Getenv("FTW_IMAGE_TAG")
	builtVersion := Version
	resolvedVersion, imageTagApplied := runtimeVersionFromImageTag(builtVersion, CandidateTag, imageTag)
	Version = resolvedVersion

	// Subcommand dispatch — a bare first non-flag argument selects one
	// of the bootstrap CLIs, e.g. `ftw nova-claim --url=…`.
	// Everything else is the long-running service.
	if len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-") {
		switch os.Args[1] {
		case "gateway-identity-adopt":
			runGatewayIdentityAdopt(os.Args[2:])
			return
		case "nova-claim":
			// Shift os.Args so the subcommand's flag.FlagSet sees its own flags.
			runNovaClaim(os.Args[2:])
			return
		case "password", "claim":
			// A container has no separate ftw command, so Core's own binary
			// resets the house password or the claim: docker compose exec
			// ftw /app/ftw password reset. It asks the running Core on
			// loopback.
			exitCode = ftwcli.Run(os.Args[1:], os.Stdout, os.Stderr)
			return
		}
	}

	configPath := flag.String("config", "config.yaml", "Path to config.yaml")
	retiredShadowSocket := flag.String("ftwdb-shadow-socket", os.Getenv("FTWDB_SHADOW_SOCKET"), "Retired; DuckDB now owns time-series storage")
	webDir := flag.String("web", "web", "Path to static web UI directory")
	driverDirFlag := flag.String("drivers", "", "Path to drivers directory (default: <config-dir>/drivers)")
	boxFile := flag.String("box-file", defaultBoxFile, "Path to the box image's ftw-box.json, which may hold the box's claim code")
	userDriversDirFlag := flag.String("user-drivers", "", "Path to PERSISTENT user-drivers directory (overlay on top of -drivers). Searched first; falls back to -drivers when a file isn't found here. Designed for docker deploys.")
	// Developer utility — seeds state.db with N days of synthetic history
	// so /api/energy/daily has something to render locally. Refuses to run
	// if the target DB already holds non-synthetic rows (prod-safety gate);
	// -backfill-force bypasses that check. Exits after seeding without
	// starting the service.
	backfillDays := flag.Int("backfill", 0, "DEV ONLY: seed N days of synthetic history into state.db then exit (0 disables)")
	backfillStep := flag.Duration("backfill-step", 5*time.Second, "DEV ONLY: backfill sample interval")
	backfillSeed := flag.Int64("backfill-seed", 0, "DEV ONLY: backfill rng seed (0 = random)")
	backfillForce := flag.Bool("backfill-force", false, "DEV ONLY: bypass the non-synthetic-data safety gate")
	flag.Parse()
	nativeRoot := os.Getenv("FTW_NATIVE_SLOT_ROOT")
	// A stop that arrives while Core is still starting is deliberate too, so
	// it must not count as a crash during an update's probation. The control
	// loop takes this channel over once it runs.
	sigc := make(chan os.Signal, 1)
	signal.Notify(sigc, os.Interrupt, syscall.SIGTERM)
	bootDone := make(chan struct{})
	go func() {
		select {
		case <-sigc:
			slog.Info("stopped while starting")
			markNativeCleanExit(nativeRoot)
			os.Exit(0)
		case <-bootDone:
		}
	}()
	trial, err := beginNativeTrial(nativeRoot, os.Getenv("FTW_NATIVE_TRIAL_TAG"), Version)
	if err != nil {
		fmt.Fprintln(os.Stderr, "native release preflight:", err)
		os.Exit(1)
	}

	// Drivers default to a sibling of the config file (historical layout:
	// config.yaml + drivers/ + seed/ + state.db all under one dir). Docker
	// breaks that convention because /app/data is a host bind mount while
	// drivers are baked into the image at /app/drivers — the flag lets the
	// CMD point at the immutable image location.
	resolveDriverDir := func() string {
		if *driverDirFlag != "" {
			return *driverDirFlag
		}
		return filepath.Join(filepath.Dir(*configPath), "drivers")
	}

	// Wire a process-wide log ring so /api/drivers/{name}/logs and the
	// support-bundle endpoint can return recent activity without going
	// to disk. The ring captures every slog record AND forwards to the
	// stdout text handler so journald/podman logs/docker logs are
	// unchanged. Driver-scoped records (slog.With("driver", name)) are
	// routed into a per-driver sub-ring by the wrapping handler.
	logRing := telemetry.NewLogRing()
	stdoutHandler := slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})
	logger := slog.New(telemetry.NewLogHandler(stdoutHandler, logRing))
	slog.SetDefault(logger)
	if imageTag != "" && !imageTagApplied {
		slog.Warn("ignoring FTW_IMAGE_TAG that does not match a built release identity", "built_version", builtVersion, "built_candidate", CandidateTag, "image_tag", imageTag)
	}
	slog.Info("FTW starting", "version", Version, "config", *configPath)

	// Route "drivers/<name>.lua" path resolution through the drivers dir
	// (from -drivers). Picked up by both the initial Load below and every
	// subsequent config load.
	config.DriversDirOverride = resolveDriverDir()
	// UserDriversDirOverride is the persistent overlay — probed first.
	// Empty when -user-drivers is not supplied (back-compat).
	config.UserDriversDirOverride = *userDriversDirFlag
	api.RestoreDriverDraftFiles(*userDriversDirFlag)
	config.ManagedDriversDirOverride = filepath.Join(filepath.Dir(*configPath), "driver-repository", "active")

	// ---- Load config ----
	// Load reads settings from state.db, so heal a corrupt file first.
	settingsHeal, err := config.HealSettingsDatabase(*configPath)
	if err != nil {
		slog.Error("heal settings database", "err", err)
		os.Exit(1)
	}
	// A fix trial that ended without keep leaves its settings behind; put
	// back the ones from before it.
	if trial == nil || trial.fix == nil {
		restoreFixSettings(nativeRoot, *configPath)
	}
	cfg, err := config.Load(*configPath)
	if err != nil && isConfigMissing(*configPath) && claimLinkAtFirstStart(*boxFile, filepath.Dir(*configPath)) {
		// A new box that waits for its owner on FTW Cloud (ADR 0014)
		// starts at once, empty and with control off, as a box set up
		// with an assistant does. The welcome page still offers the wizard.
		if saveErr := startEmptyForClaim(*configPath); saveErr != nil {
			slog.Warn("could not start the new box for its claim", "err", saveErr)
		} else {
			slog.Info("new box started empty to wait for its owner on FTW Cloud")
			cfg, err = config.Load(*configPath)
		}
	}
	if err != nil {
		if isConfigMissing(*configPath) {
			runBootstrap(*configPath, *webDir, resolveDriverDir())
			return
		}
		slog.Error("load config", "err", err)
		os.Exit(1)
	}
	slog.Info("config loaded", "site", cfg.Site.Name, "drivers", len(cfg.Drivers))
	// The household clock is set before anything else reads it: every
	// goroutine from here on reads time.Local.
	useHouseholdClock(cfg.Site.TimeZone)
	// Repaired-but-wrong config: ERROR so it reaches the log ring and the
	// support report, without stopping a boot the repair made safe.
	for _, w := range cfg.LoadWarnings {
		slog.Error(w)
	}
	for _, w := range cfg.LoadpointWarnings {
		slog.Warn(w)
	}
	for _, notice := range cfg.Retired {
		slog.Warn(notice)
	}

	// ---- Open persistent state (SQLite) ----
	statePath := "state.db"
	coldDir := "cold"
	if cfg.State != nil {
		if cfg.State.Path != "" {
			statePath = cfg.State.Path
		}
		if cfg.State.ColdDir != "" {
			coldDir = cfg.State.ColdDir
		}
	}
	if cfg.ConfigDatabase != "" {
		statePath = cfg.ConfigDatabase
	}
	// Resolve to absolute so paths derived via filepath.Dir(statePath)
	// (SnapshotDir, nova.key) don't end up cwd-relative on native installs
	// where the working directory may differ from the data volume.
	if abs, err := filepath.Abs(statePath); err == nil {
		statePath = abs
	}
	dataDir := filepath.Dir(statePath)
	backupDir := filepath.Join(dataDir, "backups")
	if cfg.State != nil && cfg.State.BackupDir != "" {
		backupDir = cfg.State.BackupDir
		if !filepath.IsAbs(backupDir) {
			backupDir = filepath.Join(dataDir, backupDir)
		}
	}
	// A backup stopped with Core leaves its scratch; a large one in /dev/shm
	// sends the next backup's copy to the data disk.
	backup.RemoveStaleScratch(backupDir)
	if abs, err := filepath.Abs(coldDir); err == nil {
		coldDir = abs
	}
	dataMaintenanceMu := &sync.Mutex{}

	// Bind the API port BEFORE the potentially slow state open. A boot that
	// runs a one-time VACUUM or a full integrity check on a multi-GB DB can
	// take 25+ minutes, and an unbound port for that long makes the Docker
	// healthcheck fail and a health-gated update roll back — observed
	// 2026-07-16 in the middle of a VACUUM.
	// Until the real mux is wired, /api/health answers 200 "starting" and
	// everything else 503.
	// Closures start unbound (lan_auth off) so the boot-phase health
	// listener does not lock the box before state.db is open.
	lanAuth := &lanAuthLookups{}
	bootPolicy := apiMutationPolicy()
	bootPolicy.LANAuthEnabled = lanAuth.Enabled
	bootPolicy.VerifyLANSecret = lanAuth.Verify
	boot := newBootPhaseHandler(*webDir)
	apiHandler := newSwappableHandler(boot)
	httpSrv := newHTTPServer(
		fmt.Sprintf(":%d", cfg.API.Port),
		api.WithSecurityHeaders(api.Authenticate(apiHandler, bootPolicy)),
	)
	listener, err := net.Listen("tcp", httpSrv.Addr)
	if err != nil {
		slog.Error("http listener could not bind", "addr", httpSrv.Addr, "err", explainBindError(httpSrv.Addr, err))
		os.Exit(1)
	}
	// A driver's request from inside the box would reach the API as the box
	// itself, so drivers may not dial its port.
	if tcp, ok := listener.Addr().(*net.TCPAddr); ok {
		drivers.SetSelfAPIPorts(tcp.Port)
	}
	go func() {
		slog.Info("HTTP API listening (boot phase)", "addr", httpSrv.Addr)
		if err := httpSrv.Serve(listener); err != nil && err != http.ErrServerClosed {
			slog.Error("http server", "err", err)
			if trial != nil {
				os.Exit(1)
			}
		}
	}()

	state.RetireRawOnOpen = true
	st, err := state.OpenWithBackgroundHistory(statePath, coldDir, boot.setMigration)
	if err != nil {
		slog.Error("open state", "err", err)
		os.Exit(1)
	}
	if settingsHeal != nil {
		st.RecordHealEvent(*settingsHeal)
	}
	if err := st.EnableHistoryAggregation(); err != nil {
		slog.Error("enable history aggregation", "err", err)
		os.Exit(1)
	}
	if err := st.AbsorbColdHistory(context.Background(), coldDir); err != nil {
		slog.Error("absorb cold history", "err", err)
		os.Exit(1)
	}
	if cleared, err := st.KeepDailyZone(context.Background(), localzone.Name()); err != nil {
		slog.Warn("could not check the zone of cached daily energy", "err", err)
	} else if cleared {
		slog.Info("household zone changed; daily energy is computed again on the new clock", "zone", localzone.Name())
	}
	defer func() {
		if err := st.Close(); err != nil {
			slog.Error("state shutdown failed", "err", err)
			exitCode = 1
		}
	}()
	if *retiredShadowSocket != "" {
		slog.Warn("FTWDB shadow has been retired; remove its service and socket setting")
	}
	if cfg.RetiredCalendarEnabled {
		if err := st.RetireCalendarProfile(); err != nil {
			slog.Error("retire calendar profile", "err", err)
			os.Exit(1)
		}
	}
	cfg, err = config.InitializeStorage(*configPath, statePath, cfg, st)
	if err != nil {
		slog.Error("initialize config database", "err", err)
		os.Exit(1)
	}
	if removed, err := config.DropRetiredSettings(st, *configPath, cfg); err != nil {
		slog.Warn("could not remove retired settings", "err", err)
	} else if len(removed) > 0 {
		slog.Info("deleted the stored settings of removed features", "removed", strings.Join(removed, "; "))
	}
	if err := config.BindCredentialOwners(st, *configPath, cfg); err != nil {
		slog.Error("bind driver credential owners", "err", err)
		os.Exit(1)
	}

	if cfg.State != nil && cfg.State.ColdRetentionDays != 0 {
		slog.Warn("state.cold_retention_days is retired; fixed EMS history retention applies", "previous_days", cfg.State.ColdRetentionDays)
	}

	// The repository is entirely local on startup: existing active symlinks are
	// usable offline and remote refresh never blocks core boot.
	driverRepository := driverrepo.NewWithHostVersion(
		cfg.DeviceRepository, filepath.Dir(statePath), st, Version,
	)
	// Drivers ship with the release. Paths resolve through the managed
	// selections that run with this release's drivers; a selection this
	// release has overtaken is kept, and an older release runs it again.
	driverRepository.SetBundledDir(resolveDriverDir())
	driverRepository.ApplyBundled()
	cfg.UnresolveDriverPaths(filepath.Dir(*configPath))
	// A catalog driver the release's own driver replaces (DRIVER.replaces)
	// moves its devices over, and the saved settings follow.
	if moved := driverRepository.MigrateReplaced(cfg, *userDriversDirFlag); len(moved) > 0 {
		if err := config.SaveStored(st, *configPath, cfg); err != nil {
			slog.Warn("could not save devices moved to a replacing driver", "err", err)
		}
	}
	config.ManagedDriversDirOverride = driverRepository.EffectiveDir()
	cfg.ResolveDriverPaths(filepath.Dir(*configPath))

	// ---- Dev backfill (flag-gated, one-shot) ----
	// When -backfill N (N>0) is set, seed N days of synthetic history
	// into state.db and exit WITHOUT starting the service. Refuses if
	// the DB already holds non-synthetic rows unless -backfill-force.
	if *backfillDays > 0 {
		if err := devtools.Backfill(st, devtools.BackfillConfig{
			Days:  *backfillDays,
			Step:  *backfillStep,
			Seed:  *backfillSeed,
			Force: *backfillForce,
		}, slog.Default()); err != nil {
			slog.Error("backfill", "err", err)
			os.Exit(1)
		}
		return
	}

	// Read before this boot is recorded: an empty event log is a box on its
	// very first start (seedPlannerMode).
	firstBoot := isFirstBoot(st)
	if err := st.RecordEvent("startup"); err != nil {
		slog.Warn("failed to persist startup event", "err", err)
	}

	// ---- Telemetry store ----
	tel := telemetry.NewStore()

	// ---- Control state ----
	ctrl := newControlStateFromConfig(cfg)
	// Restore durable modes and targets. Forced Charge ends at restart;
	// the planner makes a fresh plan instead of resuming that override.
	restoreStoredMode(ctrl, st, cfg)
	// The control journal keeps each change in the box's answer to "Are we
	// in control?", and each scored plan slot, so a warning can be explained
	// after it has passed (GET /api/control/journal, events.get).
	ctrlJournal := newControlJournal(st)
	ctrl.SlotScored = func(d control.SlotDelivery) { ctrlJournal.rec.Record(journal.SlotSpan(d)) }
	storedTrust, _ := st.LoadConfig(config.StateKeyForecastTrust)
	storedExport, _ := st.LoadConfig(config.StateKeyBatteryExport)
	storedSafetyK, _ := st.LoadConfig(config.StateKeySafetyK)
	yamlTrust, yamlExport := "", ""
	var yamlK *float64
	if cfg.Planner != nil {
		yamlTrust = cfg.Planner.ForecastTrust
		yamlExport = cfg.Planner.BatteryExport
		yamlK = cfg.Planner.PVForecastSafetyK
	}
	trust, export, safetyK, missingPrefs := config.ResolvePlannerPrefs(storedTrust, storedExport, storedSafetyK, string(ctrl.Mode), yamlTrust, yamlExport, yamlK)
	stylesDone, _ := st.LoadConfig(config.StateKeyPlanningStyles)
	if k, first := config.MigrateOldDefaultSafetyK(safetyK, storedSafetyK, stylesDone); first {
		if k != safetyK {
			slog.Info("planner: old default forecast margin moved to the Balanced style", "from", safetyK, "to", k)
		}
		safetyK, trust, missingPrefs = k, config.TrustFromSafetyK(k), true
	}
	plannerPrefs := config.NewPlannerPrefs(trust, export, safetyK)
	if missingPrefs {
		if err := st.SaveConfigValues(map[string]string{
			config.StateKeySafetyK:        config.FormatSafetyK(safetyK),
			config.StateKeyForecastTrust:  string(trust),
			config.StateKeyBatteryExport:  string(export),
			config.StateKeyPlanningStyles: "1",
		}); err != nil {
			slog.Error("save planner preferences", "err", err)
			os.Exit(1)
		}
	}
	seedPlannerMode(ctrl, st, cfg, export, firstBoot)
	if ctrl.Mode == control.ModePlannerArbitrage && export != config.BatteryExportAllowed {
		ctrl.Mode = control.ModePlannerPassiveArbitrage
		if err := st.SaveConfig("mode", string(ctrl.Mode)); err != nil {
			slog.Warn("failed to persist mode after export migration", "err", err)
		}
	}
	if v, ok := st.LoadConfig("grid_target_w"); ok {
		if f, ok := restoredGridTargetW(v); ok {
			ctrl.SetGridTarget(f)
		}
	}
	if v, ok := st.LoadConfig("battery_covers_ev"); ok {
		ctrl.BatteryCoversEV = v == "true"
	}
	if v, ok := st.LoadConfig("peak_import_ceiling_w"); ok {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f >= 0 {
			ctrl.PeakImportCeilingW = f
		}
	}
	if v, ok := st.LoadConfig("peak_limit_w"); ok {
		restorePeakLimit(ctrl, v)
	}
	seedImportHour(st, ctrl, time.Now())

	// ---- Driver catalog (pure text scan, no Lua VM) ----
	// Loaded once here so the pre-flight capacity + warning logic can
	// ask the catalog "is this driver an EV charger / vehicle source?"
	// rather than sniffing filenames. The Lua DRIVER table's
	// capabilities list is the driver's self-declaration.
	driverCatalog, catErr := drivers.LoadCatalogSources(drivers.CatalogSource{Dir: *userDriversDirFlag, Source: "local"}, drivers.CatalogSource{Dir: config.ManagedDriversDirOverride, Source: "managed"}, drivers.CatalogSource{Dir: resolveDriverDir(), Source: "bundled"})
	if catErr != nil || len(driverCatalog) == 0 {
		slog.Warn("driver catalog load failed; EV-driver classification will be conservative",
			"err", catErr, "entries", len(driverCatalog))
		driverCatalog = nil
	}

	// ---- Driver capacities (site, for control + fuse guard) ----
	// Loadpoint drivers are filtered out — their battery_capacity_wh
	// is vehicle capacity, not site-battery capacity.
	cfg.PinModbusProxyOwnership()
	capacities := driverCapacitiesFrom(cfg.ModbusControlDrivers(), cfg.Loadpoints, driverCatalog, true)
	telemetryCapacities := driverCapacitiesFrom(cfg.Drivers, cfg.Loadpoints, driverCatalog, false)
	observeOnly := config.ObserveOnlyDriverSet(cfg)
	warnIfEVHasBatteryCapacity(cfg.Drivers, cfg.Loadpoints, driverCatalog)

	// ---- Battery models — restore from SQLite + ensure one per driver ----
	models := make(map[string]*battery.Model)
	if stored, err := st.LoadAllBatteryModels(); err == nil {
		for name, js := range stored {
			m := &battery.Model{}
			if err := json.Unmarshal([]byte(js), m); err == nil {
				models[name] = m
				slog.Info("restored battery model",
					"name", name, "τ", m.TimeConstantS(float64(cfg.Site.ControlIntervalS)),
					"gain", m.SteadyStateGain(), "samples", m.NSamples)
			}
		}
	}
	for name := range capacities {
		if models[name] == nil {
			models[name] = battery.New(name)
		}
	}

	// ---- Self-tune coordinator ----
	selfTune := selftune.NewCoordinator()

	// ---- Restart signal ----
	// Closing restartCh from /api/restart drops the main control loop out
	// of its select, which returns from main() so every defer (HA Stop,
	// state.Close, http.Shutdown, …) runs in normal LIFO order. The
	// first registered defer then either re-execs the binary (Home
	// Assistant add-on: Supervisor will not restart a stopped app unless
	// Watchdog is on) or os.Exit(1) so docker (`unless-stopped`) and
	// systemd (`Restart=on-failure`) bring the binary back up. SIGTERM /
	// SIGINT take the same return path with exitCode 0 and no re-exec.
	restartCh := make(chan struct{})
	var restartOnce sync.Once

	// ---- Driver registry ----
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if cfg.DeviceRepository != nil && cfg.DeviceRepository.Enabled {
		go driverRepositoryRefreshLoop(ctx, driverRepository, cfg.DeviceRepository.RefreshIntervalH)
	}
	// cfgMu guards cfg, which a config apply replaces in place.
	cfgMu := &sync.RWMutex{}
	reg := newDriverRegistry(tel, st)
	// Off-grid latch. Lives for the process, not the config: a reload that
	// restarts the inverter must not clear it. Unknown does not release it.
	offGrid := newOffGridGuard()
	// Passive standby failover guard. Boots fail-closed (Held() == true) when
	// enabled so a backup box never sends device writes while the primary box
	// is healthy on the LAN.
	var standbyGuard *standby.Guard
	if cfg.Standby != nil && cfg.Standby.Enabled {
		standbyGuard = standby.New(standby.Options{
			Enabled:       true,
			PrimaryURL:    cfg.Standby.PrimaryURL,
			TakeoverMode:  cfg.Standby.EffectiveTakeoverMode(),
			PollInterval:  time.Duration(cfg.Standby.EffectivePollIntervalS()) * time.Second,
			FailoverAfter: time.Duration(cfg.Standby.EffectiveFailoverAfterS()) * time.Second,
			RecoverAfter:  time.Duration(cfg.Standby.EffectiveRecoverAfterS()) * time.Second,
			ProbeTimeout:  time.Duration(cfg.Standby.EffectiveProbeTimeoutS()) * time.Second,
			OwnHealthy: func() bool {
				health := tel.AllHealth()
				if len(health) == 0 {
					return true
				}
				now := time.Now()
				for _, h := range health {
					if !h.DeviceFault && h.ShownStatus(now) == telemetry.StatusOk {
						return true
					}
				}
				return false
			},
			Logger: slog.Default(),
		})
		go standbyGuard.Run(ctx)
		slog.Info("standby mode enabled: starting fail-closed in passive standby",
			"primary_url", cfg.Standby.PrimaryURL,
			"takeover_mode", cfg.Standby.EffectiveTakeoverMode(),
			"poll_interval_s", cfg.Standby.EffectivePollIntervalS(),
			"failover_after_s", cfg.Standby.EffectiveFailoverAfterS(),
			"recover_after_s", cfg.Standby.EffectiveRecoverAfterS())
	}
	standbyHeld := func() bool {
		return standbyGuard != nil && standbyGuard.Held()
	}
	reg.ActuationHeld = func() bool {
		return offGrid.Held() || standbyHeld()
	}
	setupMeasurementAtBoot := cfg.MeasurementOnly()
	reg.ControlBlocked = func() bool { return setupMeasurementAtBoot }
	setupRuntimeBlockReason := func() string {
		cfgMu.RLock()
		configuredMeasurementOnly := cfg.MeasurementOnly()
		meter, expected := cfg.SiteMeterDriver(), ""
		if cfg.Setup != nil {
			expected = cfg.Setup.MeterIdentity
		}
		cfgMu.RUnlock()
		if setupMeasurementAtBoot {
			if !configuredMeasurementOnly {
				return "setup_restart_required"
			}
			return "setup_measurement_only"
		}
		if expected != "" {
			id, ok := runningDeviceID(reg, meter)
			if !ok {
				return "setup_meter_identity_unconfirmed"
			}
			if id != expected {
				return "setup_meter_identity_changed"
			}
		}
		return ""
	}
	reg.CommandBlocked = func() bool { return setupRuntimeBlockReason() != "" }
	reg.SiteLocation = func() (float64, float64, bool) {
		cfgMu.RLock()
		defer cfgMu.RUnlock()
		return siteLocation(cfg)
	}
	reg.HasLoadpoint = func(driver string) bool {
		cfgMu.RLock()
		defer cfgMu.RUnlock()
		return cfg.HasLoadpoint(driver)
	}
	reg.SetTroubleshootingMode(cfg.Site.TroubleshootingMode)
	reg.RuntimePolicyResolver = api.AssistantTrialPolicy(*userDriversDirFlag, driverRepository.RuntimePolicy)
	reg.MQTTFactory = func(name string, c *config.MQTTConfig) (drivers.MQTTCap, error) {
		return mqttcli.DialWithOptions(c.Host, c.Port, c.Username, c.Password, "ftw-"+name, c.AllowUnverifiedLocal)
	}
	modbusEngine := modbuscli.NewEngine()
	modbusEngine.SetWriteOwners(cfg.ModbusProxyWriteOwners)
	reg.ModbusFactory = func(name string, c *config.ModbusConfig) (drivers.ModbusCap, error) {
		return modbusEngine.OpenWithTimeout(c.Host, c.Port, c.UnitID, c.AllowUnverifiedLocal, time.Duration(c.TimeoutS)*time.Second)
	}
	if cfg.ModbusProxy.On() {
		binds, err := cfg.ModbusProxyBinds()
		if err != nil {
			slog.Error("modbus proxy not started", "err", err)
		} else if len(binds) == 0 {
			slog.Warn("modbus proxy enabled but no Modbus TCP drivers to expose")
		} else {
			mbBinds := make([]modbuscli.Bind, 0, len(binds))
			for _, b := range binds {
				mbBinds = append(mbBinds, modbuscli.Bind{
					Listen:               b.Listen,
					Host:                 b.Host,
					Port:                 b.Port,
					AllowUnverifiedLocal: b.AllowUnverifiedLocal,
					UnitIDs:              b.UnitIDs,
				})
			}
			proxy, err := modbusEngine.Listen(mbBinds, cfg.ModbusProxy.AllowWrite)
			if err != nil {
				slog.Error("modbus proxy listen failed", "err", err)
			} else {
				defer proxy.Close()
			}
		}
	}
	reg.SerialFactory = func(name string, c *config.SerialConfig) (drivers.SerialCap, error) {
		return drivers.OpenSerial(c)
	}
	reg.ARPLookup = arp.Lookup
	// Spawn initial drivers. config.Load has already joined relative Lua
	// paths with the config directory — nothing to resolve here.
	// WithBatterySoCBounds routes each battery's soc_min/soc_max into the
	// matching driver's config (discharge_floor_soc/charge_ceil_soc) so the
	// operator's SoC window reaches the driver, not just the planner.
	for _, d := range config.WithBatterySoCBounds(cfg.ModbusControlDrivers(), cfg.Batteries) {
		if d.Disabled {
			slog.Info("driver skipped (disabled)", "name", d.Name)
			continue
		}
		if err := reg.Add(ctx, d); err != nil {
			slog.Warn("failed to spawn driver", "name", d.Name, "err", err)
		}
	}
	defer reg.ShutdownAll()
	batteryIdentity := func(name string) (string, bool) {
		return runningDeviceID(reg, name)
	}
	ctrl.BatteryHoldTargetValid = func(name, deviceID string) bool {
		currentID, ok := batteryIdentity(name)
		if !ok || currentID != deviceID {
			return false
		}
		health := tel.DriverHealth(name)
		reading := tel.Get(name, telemetry.DerBattery)
		return health != nil && health.CanControl() && reading != nil && reading.SoC != nil
	}

	// ---- Identity bootstrap ----
	// Drivers report make/serial inside driver_init via host.set_make / set_sn,
	// and we resolved endpoint+MAC at registry-Add time. Now we wait briefly
	// for those to populate, then register each device + run the one-shot
	// migration that re-keys legacy battery_models from driver-name to
	// device_id. Subsequent runs are no-ops.
	go func() {
		time.Sleep(3 * time.Second) // let driver_init finish + first SN be reported
		registerAllDevices(st, reg)
		if migrated, err := st.MigrateBatteryModelKeys(); err != nil {
			slog.Warn("battery model key migration failed", "err", err)
		} else if migrated > 0 {
			slog.Info("battery model keys migrated to device_id", "count", migrated)
		}
	}()

	// ---- Shared mutexes for API/control/models ----
	ctrlMu := &sync.Mutex{}
	// The revision of controllable state. The app sends the revision a
	// command expected to act against and the box refuses the command when
	// they differ, so this has to move whenever the mode, the targets or the
	// ceilings do. It is derived from the state rather than incremented at
	// each mutation site, because control is written from four places and a
	// counter every one of them had to remember would be wrong within a month.
	controlRev := &control.Revision{}
	capMu := &sync.RWMutex{}
	modelsMu := &sync.Mutex{}

	// Pre-declare services that the hot-reload Applier needs to touch.
	// The Applier closure captures these by reference; they're assigned
	// further down when their packages are wired, and the Applier only
	// receives requests after the runtime is ready.
	var pvSvc *pvmodel.Service
	var forecastSvc *forecast.Service
	var forecastConfigMu sync.RWMutex
	var ocppSrv *ocpp.Server
	var priceSvc *prices.Service
	energyIdentity := func(name string) state.Device {
		if env := reg.Env(name); env != nil {
			make, serial, mac, endpoint := env.FullIdentity()
			return state.Device{DriverName: name, Make: make, Serial: serial, MAC: mac, Endpoint: endpoint}
		}
		if ocppSrv != nil {
			if ident, ok := ocppSrv.Handler().CurrentIdentity(name); ok {
				return ocppDevice(name, ident)
			}
		}
		return state.Device{}
	}
	forecastSettings := newForecastSiteConfig(st)
	liveMeasurementOptions := func() telemetry.ForecastOptions {
		site := forecastSettings.Snapshot()
		opts := site.HistoryOptions
		opts.PVDark = site.HistorySun.darkness
		return opts
	}
	forecastSettings.identity = func(name string) (string, bool) {
		if id, ok := runningDeviceID(reg, name); ok {
			return id, true
		}
		if ocppSrv != nil {
			if ident, ok := ocppSrv.Handler().CurrentIdentity(name); ok {
				dev := ocppDevice(name, ident)
				id := state.ResolveDeviceID(dev.Make, dev.Serial, "", dev.Endpoint)
				return id, id != ""
			}
		}
		return "", false
	}
	if forecastSettings.Configure(cfg, driverCatalog) {
		if err := st.InvalidateWeatherForecasts(); err != nil {
			slog.Warn("forecast cache invalidation failed", "err", err)
		}
	}
	forecastCurtail := newForecastCurtailment(reg, st)
	forecastCurtail.SetReleaseEvidence(forecastReleaseEvidenceForRegistry(cfg, driverCatalog, reg))
	defer forecastCurtail.Close()
	// Notifications: pre-declared so the hot-reload Applier can push
	// fresh config into the provider + rule engine. Constructed
	// unconditionally below so API handlers always have a live pointer.
	var notifProvider notifications.Provider
	var notifSvc *notifications.Service
	// Event bus: decouples core loops (control tick, API) from
	// cross-cutting subscribers (notifications today, audit/webhooks later).
	bus := events.NewBus()
	diskChecker := newDiskChecker(st, dataDir, bus)

	// ---- EV loadpoints ----
	// Manager is created early so the config hot-reload closure can
	// reference it; actual Load() runs against initial cfg below.
	// The planner consumes loadpoint state so battery and EV can be
	// co-optimized in one DP.
	lpMgr := loadpoint.NewManager()
	// A charger Core only reads gets no solar held back and no place in the
	// plan, and the loadpoint controller sends it nothing.
	readsOnlyCharger := chargerReadsOnly(reg)
	evWrites, err := st.NewEVControlWrites()
	if err != nil {
		slog.Error("cannot load EV restart state", "err", err)
		return
	}
	defer closeControlWrites(evWrites, "EV state")
	modelWrites := st.NewBatteryModelWrites()
	defer closeControlWrites(modelWrites, "battery models")
	lpMgr.SetSessionStore(evWrites)
	if len(cfg.Loadpoints) > 0 {
		lpMgr.Load(buildLoadpointConfigs(cfg.Loadpoints, cfg.FixedChargers()))
		slog.Info("loadpoints configured", "count", len(cfg.Loadpoints))
	}
	// Persist operator schedules in the existing state.config k/v.
	// One row per LP keyed `loadpoint_schedule:<id>`. Clearing a
	// schedule writes the empty JSON ("{}"), which HydrateSchedules
	// treats as no-config so a future reload doesn't resurrect it.
	const lpSchedKeyPrefix = "loadpoint_schedule:"
	// The cars (docs/cars.md). Declared before the savers: a goal or a
	// surplus choice set on a charger is its car's, and the car keeps it.
	// Built once the schedules are hydrated, below.
	var carsRT *cars.Runtime
	lpMgr.SetScheduleSaver(func(id string, s loadpoint.Schedule) error {
		if carsRT != nil {
			row, err := carsRT.GoalSaved(id, s)
			if err != nil || row == nil {
				return err
			}
			s = *row
		}
		key := lpSchedKeyPrefix + id
		if s.Empty() {
			return st.SaveConfig(key, "{}")
		}
		b, err := json.Marshal(s)
		if err != nil {
			return err
		}
		return st.SaveConfig(key, string(b))
	})
	if err := lpMgr.HydrateSchedules(func(id string) (loadpoint.Schedule, bool) {
		v, ok := st.LoadConfig(lpSchedKeyPrefix + id)
		if !ok || v == "" || v == "{}" {
			return loadpoint.Schedule{}, false
		}
		var s loadpoint.Schedule
		if err := json.Unmarshal([]byte(v), &s); err != nil {
			slog.Warn("failed to parse persisted loadpoint schedule",
				"lp", id, "err", err)
			return loadpoint.Schedule{}, false
		}
		return s, !s.Empty()
	}); err != nil {
		slog.Warn("could not save ready time on the household clock; it is read again at next start", "err", err)
	}
	// Persist surplus_only toggles the same way schedules persist —
	// state.config key `loadpoint_surplus_only:<id>` stores "true" or
	// "false". Operators toggle this from the dashboard EV modal, not
	// YAML, so the previous in-memory-only behaviour reverted the
	// flag on every restart.
	const lpSurplusKeyPrefix = "loadpoint_surplus_only:"
	lpMgr.SetSurplusOnlySaver(func(id string, v bool) error {
		if carsRT != nil {
			row, err := carsRT.SurplusSaved(id, v)
			if err != nil || !row {
				return err
			}
		}
		key := lpSurplusKeyPrefix + id
		val := "false"
		if v {
			val = "true"
		}
		return st.SaveConfig(key, val)
	})
	hydrateLoadpointSurplusOnly := func() {
		lpMgr.HydrateSurplusOnly(func(id string) (bool, bool) {
			v, ok := st.LoadConfig(lpSurplusKeyPrefix + id)
			if !ok || v == "" {
				return false, false
			}
			return v == "true", true
		})
	}
	hydrateLoadpointSurplusOnly()
	// Seed any recurring deadlines from boot — without this the first
	// dispatch tick would race with an empty target_time and might
	// miss the deadline penalty for ~5 s.
	lpMgr.RollSchedules(time.Now().UTC())

	// Forward-declared so the hot-reload closure below can push
	// capacity changes into the running planner. Assigned at line
	// ~450 after all its dependencies (pvSvc, loadSvc) are
	// wired up. nil until that point — the reload closure guards.
	var mpcSvc *mpc.Service

	// The cars start after the schedules and surplus choices are hydrated
	// and before the first control tick, so a restored session keeps its
	// car's capacity. On first start they are made from the loadpoints and
	// the vehicles[] profiles.
	carsRT = cars.New(cars.Deps{
		Store:      st,
		Loadpoints: lpMgr,
		Vehicles:   func() []telemetry.VehicleObservation { return telemetry.VehicleObservations(tel) },
		Identity: func(driver string) (string, string) {
			if env := reg.Env(driver); env != nil {
				make, sn, _, _ := env.FullIdentity()
				return make, sn
			}
			return "", ""
		},
		Bus: bus,
		Replan: func(reason string) {
			if mpcSvc != nil {
				mpcSvc.RequestReplan(reason)
			}
		},
	})
	carsRT.SetVehicleDrivers(configuredVehicleDrivers(cfg.Drivers))
	if err := carsRT.Start(carProfiles(cfg.Vehicles)); err != nil {
		// The runtime stays, empty and passive: each charger keeps its own
		// settings, as before cars.
		slog.Error("cars: could not start; chargers keep their own settings", "err", err)
	}
	lpMgr.SetLevelObserver(carsRT.LevelSet)

	// Pre-declared for the same reason as mpcSvc — the hot-reload
	// Applier needs to mutate loadSvc.SiteMeter when the operator
	// moves the `is_site_meter: true` flag between drivers, and
	// loadSvc itself is constructed further down (line ~619) after
	// the telemetry store + state DB are wired. Closure capture
	// works because Go closes over the variable, not its value.
	var loadSvc *loadmodel.Service
	// Likewise constructed further down; the applier hands it the zones a
	// changed configuration or driver catalog declares.
	var thermalTwins *thermaltwin.Service
	heatCat := &heatCatalog{}
	var heatSvc *heatrun.Service
	// One set of control holds for the API and the heat control, so a
	// planned value and an operator's hold share a lock and an expiry.
	controlHolds := drivercontrol.New(func() drivercontrol.Registry { return reg })

	// Caller holds forecastConfigMu for a live transition. Keep persisted state
	// intact during a short unconfirmed startup; only confirmed live bindings
	// may reset or resume models. No cfgMu acquisition occurs on this path.
	applyForecastModelBinding := func() {
		site := forecastSettings.Snapshot()
		heating, rated := forecastSettings.ModelPriors()
		if loadSvc != nil {
			loadSvc.SetForecastOptions(site.Options)
			if !site.IdentityPending {
				if err := loadSvc.Reconfigure(site.Meter, site.Options, site.Timezone, site.LearningRevision); err != nil {
					slog.Warn("loadmodel configuration not saved", "err", err)
				}
				loadSvc.SeedHeatingCoef(heating)
				annual, includesHeating := forecastSettings.AnnualPrior()
				loadSvc.SetAnnualBase(annual, includesHeating)
			}
		}
		if pvSvc != nil {
			pvSvc.SetForecastOptions(site.Options)
			if !site.IdentityPending {
				pvSvc.SetRated(rated)
				pvSvc.Reconfigure(func(t time.Time) float64 {
					if !site.HasLocation {
						return 0
					}
					return forecast.ClearSkyWm2(site.Latitude, site.Longitude, t)
				}, site.LearningRevision)
			}
		}
	}
	refreshForecastIdentity := func() {
		forecastConfigMu.Lock()
		defer forecastConfigMu.Unlock()
		if forecastSettings.RefreshIdentity(time.Now()) {
			applyForecastModelBinding()
			registerAllDevices(st, reg)
		}
	}

	// In the Home Assistant app, the app passes Home Assistant's own MQTT
	// broker, and Core asks Supervisor again if Mosquitto comes later. A site
	// that never set up the bridge then starts it with that broker; the
	// default is saved only when the owner saves settings.
	haBroker := haAppBrokerFromEnv()
	cfgMu.Lock()
	cfg.HomeAssistant = haBroker.defaultSettings(cfg.HomeAssistant)
	cfgMu.Unlock()

	// haOwner starts, reloads and stops the HA bridge, and retries a start
	// the broker did not accept. Its start closure reads the registry and
	// control wiring only when it runs.
	haOwner := newHABridgeOwner(func(c *config.HomeAssistant, names []string) (haBridgeHandle, error) {
		b, err := ha.Start(c, tel, ctrl, ctrlMu, names, haCallbacks(ctrl, ctrlMu, st, mpcSvc, plannerPrefs), mpcPlanSource(mpcSvc), haEnergySource(st), liveMeasurementOptions, Version)
		if err != nil {
			return nil, err
		}
		return b, nil
	}, func() []string { return reg.Names() })
	haOwner.broker = haBroker

	// deps is the API server's runtime dependency container. Forward-
	// declared as a *Deps so the hot-reload Applier closure can capture
	// it as a variable: the closure dereferences `deps` only after the
	// HTTP server has been wired up (deps is populated below), so
	// applier-time reads always observe the fully-constructed value.
	var deps *api.Deps
	// The site's grid state, observed every control tick (#2125).
	gridTracker := gridstate.New()

	// Forward-declared so the saved-config callback
	// can keep the loadpoint controller's per-phase EV fuse clamp in sync
	// with hot-reloaded fuse params. Assigned later (loadpoint.NewController).
	var lpController *loadpoint.Controller

	// ---- Apply saved configuration ----
	// Settings commit to SQLite before this callback applies them.
	applyConfigChange := func(newCfg, oldCfg *config.Config) {
		newCfg.ModbusProxyWriteOwners = oldCfg.ModbusProxyWriteOwners
		forecastConfigMu.Lock()
		defer forecastConfigMu.Unlock()
		// Limits first: Reload can spend seconds per changed driver, and a
		// lowered limit must not wait for that. configreload.Apply has
		// already written the battery fuse and export limits. A driver that
		// leaves the config keeps its old limits until Reload stops it.
		limits := driverLimitsFrom(newCfg.ModbusControlDrivers(), newCfg.Batteries, newCfg.Planner)
		ctrlMu.Lock()
		reloadLimits := make(map[string]control.PowerLimits, len(ctrl.DriverLimits)+len(limits))
		for name, lim := range ctrl.DriverLimits {
			reloadLimits[name] = lim
		}
		for name, lim := range limits {
			reloadLimits[name] = lim
		}
		ctrl.DriverLimits = reloadLimits
		ctrlMu.Unlock()
		// Keep the loadpoint controller's per-phase EV fuse clamp in step
		// with the battery side. SetSiteFuse takes its own lock.
		if lpController != nil {
			lpController.SetSiteFuse(loadpoint.SiteFuse{
				MaxAmps:  newCfg.Fuse.MaxAmps,
				Voltage:  newCfg.Fuse.Voltage,
				PhaseCnt: newCfg.Fuse.Phases,
			})
		}
		// Driver paths are already resolved by config.Load; no extra
		// work needed here. Re-apply the battery SoC-window → driver
		// config mapping so a hot-edited soc_max reaches the driver too.
		reg.Reload(ctx,
			config.WithBatterySoCBounds(newCfg.ModbusControlDrivers(), newCfg.Batteries),
			newCfg.Site.TroubleshootingMode)
		// Refresh capacities — mutate the existing map in place so
		// Deps.Capacities (a map header captured at init) sees the
		// update. Rebinding the local variable would orphan the
		// reference the api server still holds.
		capMu.Lock()
		for k := range capacities {
			delete(capacities, k)
		}
		for k := range telemetryCapacities {
			delete(telemetryCapacities, k)
		}
		// Re-scan the catalog so a hot-edited Lua driver's
		// capability change is picked up by the EV-classification
		// filter on the very next reload tick.
		reloadCatalog, err := drivers.LoadCatalogSources(drivers.CatalogSource{Dir: *userDriversDirFlag, Source: "local"}, drivers.CatalogSource{Dir: config.ManagedDriversDirOverride, Source: "managed"}, drivers.CatalogSource{Dir: resolveDriverDir(), Source: "bundled"})
		if err != nil || len(reloadCatalog) == 0 {
			slog.Warn("driver catalog reload failed; retaining last known catalog",
				"err", err, "entries", len(reloadCatalog))
			reloadCatalog = driverCatalog
		} else {
			driverCatalog = reloadCatalog
		}
		for k, v := range driverCapacitiesFrom(newCfg.ModbusControlDrivers(), newCfg.Loadpoints, reloadCatalog, true) {
			capacities[k] = v
		}
		for k, v := range driverCapacitiesFrom(newCfg.Drivers, newCfg.Loadpoints, reloadCatalog, false) {
			telemetryCapacities[k] = v
		}
		observeOnly = config.ObserveOnlyDriverSet(newCfg)
		capMu.Unlock()
		if thermalTwins != nil {
			thermalTwins.SetZones(thermalTwinZones(newCfg.Drivers, reloadCatalog, newCfg.Heat))
		}
		heatCat.set(newCfg.Drivers, reloadCatalog)
		warnIfEVHasBatteryCapacity(newCfg.Drivers, newCfg.Loadpoints, reloadCatalog)

		// Swap inverter-group tags (#143) and per-driver power
		// limits (#145) together. Taken under ctrlMu because
		// ComputeDispatch reads State.InverterGroups + .DriverLimits;
		// a bare replace would race with the control loop's 5 s tick.
		ctrlMu.Lock()
		ctrl.InverterGroups = inverterGroupsFrom(newCfg.Drivers)
		ctrl.SupportsPVCurtail = supportsPVCurtailFrom(newCfg.Drivers)
		ctrl.SolarFeedDrivers = solarFeedDriversFrom(newCfg.Drivers)
		ctrl.DriverLimits = limits
		// Lowering the fuse can strand a peak limit that was legal when it
		// was set. SetPeakLimit refuses to create that state; only a reload
		// can arrive at it from the other side, and it is silent — the
		// threshold simply stops being the first thing to bind. Say so
		// while the operator is still looking at the config they just saved.
		// Peak shaving only: in every other mode the threshold is unread,
		// so warning about it would be noise.
		peakCeilingW, peakDead := ctrl.PeakLimitIsDead()
		peakLimitW, peakMode := ctrl.PeakLimitW, ctrl.Mode == control.ModePeakShaving
		ctrlMu.Unlock()
		if peakDead && peakMode {
			slog.Warn("peak limit is now above the site's import ceiling and cannot bind",
				"peak_limit_w", peakLimitW, "import_ceiling_w", peakCeilingW)
		}

		// Site-meter swap propagation. The config apply callback
		// already updated ctrl.SiteMeterDriver under ctrlMu before
		// this applier ran, so the dispatch loop reads from the
		// right driver from the next tick. Two more sites cached
		// the meter at construction and need the same hot-update
		// treatment:
		//   - mpc.Service.SiteMeter — used by reactive replan to
		//     compute actual site load (grid − pv − bat).
		//   - loadmodel.Service.SiteMeter — drives twin learning;
		//     leaving it stale teaches the load model from a meter
		//     that may not even be emitting any more.
		if newCfg.SiteMeterDriver() != oldCfg.SiteMeterDriver() {
			if mpcSvc != nil {
				mpcSvc.SetSiteMeter(newCfg.SiteMeterDriver())
			}
			if loadSvc != nil {
				loadSvc.SetSiteMeter(newCfg.SiteMeterDriver())
			}
			slog.Info("site-meter hot-reloaded into mpc + loadmodel",
				"driver", newCfg.SiteMeterDriver())
		}

		// Push the new pool totals into the planner so its next
		// replan uses the right CapacityWh / MaxChargeW /
		// MaxDischargeW. Without this the MPC keeps the snapshot
		// it took at buildMPC time; SoC % and terminal credit go
		// stale after an EV loadpoint is added/removed. Codex P1
		// on PR #121.
		if mpcSvc != nil {
			fleet := mpcBatteryFleetFromConfig(newCfg, capacities)
			totalCap, maxChg, maxDis := aggregateBatteryFleetLimits(newCfg, fleet)
			mpcSvc.UpdateBatteryFleet(fleet, totalCap, maxChg, maxDis)
			slog.Info("mpc: capacity updated via hot-reload",
				"capacity_wh", totalCap, "max_charge_w", maxChg, "max_discharge_w", maxDis)
			// One locked swap: a replan already running keeps the values
			// it started with instead of mixing old and new ones. With no
			// price section every tariff input is zero, as at startup.
			economics := mpc.SiteEconomics{
				FuseMaxW:   newCfg.Fuse.MaxPowerW(),
				MaxExportW: newCfg.Site.MaxExportW,
				Timezone:   localzone.Name(),
			}
			if newCfg.Price != nil {
				economics.ExportBonusOreKwh = newCfg.Price.ExportBonusOreKwh
				economics.ExportFeeOreKwh = newCfg.Price.ExportFeeOreKwh
				economics.ExportFloorOreKwh = newCfg.Price.ExportFloorOreKwh
				economics.VATPercent = newCfg.Price.VATPercent
				economics.DemandPricePerKW = newCfg.Price.DemandPricePerKW
				economics.DemandTopN = newCfg.Price.DemandTopN
				economics.DemandNightWeight = newCfg.Price.DemandNightWeight
			}
			mpcSvc.UpdateSiteEconomics(economics)
			if newCfg.Planner != nil {
				applyPlannerScalars(mpcSvc, newCfg.Planner)
			}
			ctrlMu.Lock()
			ctrl.UseEnergyDispatch = energyDispatchEnabled(newCfg)
			ctrlMu.Unlock()
		}
		if priceSvc != nil && newCfg.Price != nil {
			vat := newCfg.Price.VATPercent
			if vat == 0 {
				vat = 25
			}
			priceSvc.SetApplier(prices.Applier{
				GridTariffOreKwh: newCfg.Price.GridTariffOreKwh,
				VATPercent:       vat,
			})
		}
		if deps != nil {
			dtS := float64(newCfg.Site.ControlIntervalS)
			if dtS <= 0 {
				dtS = 2
			}
			deps.DtS = dtS
			backup := filepath.Join(dataDir, "backups")
			if newCfg.State != nil && newCfg.State.BackupDir != "" {
				backup = newCfg.State.BackupDir
				if !filepath.IsAbs(backup) {
					backup = filepath.Join(dataDir, backup)
				}
			}
			cfgMu.Lock() // the backup schedule reads both from its own goroutine
			deps.BackupDir = backup
			deps.BackupEveryDays = newCfg.State.BackupDays()
			cfgMu.Unlock()
		}

		// Hot-reload EV loadpoints so operators can add / remove /
		// retune them without restarting. Manager preserves
		// observed state across reloads (plug status, session
		// anchor, current SoC estimate) — see loadpoint.Manager.Load.
		lpMgr.Load(buildLoadpointConfigs(newCfg.Loadpoints, newCfg.FixedChargers()))
		hydrateLoadpointSurplusOnly()
		carsRT.SetVehicleDrivers(configuredVehicleDrivers(newCfg.Drivers))
		carsRT.Reload(carProfiles(newCfg.Vehicles), loadpointSettingsChanges(oldCfg, newCfg)...)

		// The OCPP quarantine follows the loadpoints just reloaded:
		// a pending charger a new entry names is adopted on this save,
		// and one whose entry was removed goes back to pending.
		if ocppSrv != nil {
			ocppSrv.Handler().SetApprovedIDs(ocppApprovedIDs(newCfg))
			ocppSrv.Handler().SetManagedIDs(ocppStartLimitIDs(newCfg, setupMeasurementAtBoot))
			// A charger adopted by this save booted long ago and will not
			// boot again just because we changed our mind, so its device
			// row has to be written here rather than waiting for one.
			registerOCPPDevices(st, ocppSrv)
		}

		// Notifications: rebuild the provider from fresh config
		// (handles the cold-start case where the initial config
		// had no notifications: block and notifProvider was nil),
		// wire it onto the service, then reset the rule-engine
		// per-outage latch. All calls are nil-safe.
		newProv := notifications.NewProvider(newCfg.Notifications)
		notifProvider = newProv
		var newPub notifications.Publisher
		if newProv != nil {
			newPub = newProv
		}
		notifSvc.SetPublisher(newPub)
		notifSvc.Reload(newCfg.Notifications)

		// Home Assistant: start, reload or stop the bridge to match. A start
		// the broker refuses keeps retrying in the background.
		haOwner.Apply(newCfg.HomeAssistant)

		// Forecast workers consume a copied site config. A changed electrical
		// boundary or location invalidates the learned state for that boundary.
		forecastSettings.Configure(newCfg, reloadCatalog)
		// Set the new weather cutoff, then retire old in-flight provider requests
		// before any learner binds to the new site/location.
		if forecastSvc != nil && !reflect.DeepEqual(newCfg.Weather, oldCfg.Weather) {
			forecastSvc.Reconfigure(newCfg.Weather, forecastRatedPVW(newCfg.Weather), "ftw/"+Version+" github.com/srcfl/ftw")
		}
		forecastCurtail.SetReleaseEvidence(forecastReleaseEvidenceForRegistry(newCfg, reloadCatalog, reg))
		applyForecastModelBinding()

	}
	// ---- Spot prices + weather forecast (optional, nil if not configured) ----
	// ---- FX rates (ECB, daily) — harmless to run even for SE-only users ----
	fxSvc := currency.New(st)
	fxSvc.Start(ctx)
	defer fxSvc.Stop()

	priceSvc = prices.FromConfig(cfg.Price, st, fxSvc)

	if priceSvc != nil {
		priceSvc.Start(ctx)
		defer priceSvc.Stop()
		slog.Info("price service started", "zone", priceSvc.Zone, "provider", priceSvc.Provider.Name())
	}

	// An optional DC rating seeds the model. Unknown capacity stays unknown
	// until measured production establishes it; battery size is unrelated.
	ratedPVW := forecastRatedPVW(cfg.Weather)
	forecastSvc = forecast.FromConfig(cfg.Weather, ratedPVW, st,
		"ftw/"+Version+" github.com/srcfl/ftw")
	if forecastSvc != nil {
		forecastSvc.Start(ctx)
		defer forecastSvc.Stop()
		slog.Info("forecast service started", "provider", forecastSvc.Provider.Name(),
			"lat", forecastSvc.Lat, "lon", forecastSvc.Lon, "rated_pv_w", ratedPVW)
	}

	// ---- Start PV digital twin (optional, requires weather config) ----
	// pvSvc is pre-declared above so the reload Applier can update it.
	if cfg.Weather != nil && cfg.Weather.Provider != "" && cfg.Weather.Provider != "none" {
		lat, lon := cfg.Weather.Latitude, cfg.Weather.Longitude
		clearSkyFn := func(t time.Time) float64 { return forecast.ClearSkyWm2(lat, lon, t) }
		cloudFn := func(t time.Time) (float64, bool) {
			// Look up nearest forecast row covering `t`.
			nowMs := t.UnixMilli()
			rows, err := st.LoadForecasts(nowMs-2*3600*1000, nowMs+2*3600*1000)
			if err != nil || len(rows) == 0 {
				return 0, false
			}
			for _, r := range rows {
				slotLen := r.SlotLenMin
				if slotLen <= 0 {
					slotLen = 60
				}
				end := r.SlotTsMs + int64(slotLen)*60*1000
				if nowMs >= r.SlotTsMs && nowMs < end && r.CloudCoverPct != nil && usableTrainingWeather(r, t) && r.FetchedAtMs >= forecastSettings.Snapshot().WeatherSinceMS {
					return *r.CloudCoverPct, true
				}
			}
			return 0, false
		}
		pvSvc = pvmodel.NewService(st, tel, clearSkyFn, cloudFn, ratedPVW)
		pvSvc.SetForecastOptions(forecastSettings.Snapshot().Options)
		pvSvc.CurtailmentActive = forecastCurtail.Active
		if site := forecastSettings.Snapshot(); !site.IdentityPending {
			pvSvc.Reconfigure(clearSkyFn, site.LearningRevision)
		}
		pvSvc.Start(ctx)
		defer pvSvc.Stop()
		slog.Info("pvmodel started", "rated_w", ratedPVW, "quality", pvSvc.Model().Quality())
	}

	// ---- Start load digital twin ----
	// Peak load proxy: use fuse power budget × 0.5 as a sane default
	// until user configures an explicit value. Users can override by
	// setting site.load_peak_w in config once we expose it.
	loadPeakW := cfg.Fuse.MaxPowerW() * 0.5
	if loadPeakW <= 0 {
		loadPeakW = 5000
	}
	// PV and batteries can supply household demand above the grid fuse.
	// No independent gross-load ceiling is configured here.
	loadSvc = loadmodel.NewService(st, tel, cfg.SiteMeterDriver(), loadPeakW, 0)
	forecastSiteAtBoot := forecastSettings.Snapshot()
	loadSvc.SetForecastOptions(forecastSiteAtBoot.Options)
	if !forecastSiteAtBoot.IdentityPending {
		if err := loadSvc.Reconfigure(forecastSiteAtBoot.Meter, forecastSiteAtBoot.Options, forecastSiteAtBoot.Timezone, forecastSiteAtBoot.LearningRevision); err != nil {
			slog.Warn("loadmodel configuration not saved", "err", err)
		}
	}
	annualBase, _ := cfg.AnnualBaseKWh()
	loadSvc.SetAnnualBase(annualBase, cfg.AnnualPriorIncludesHeating())
	// SeedHeatingCoef — operator config is a cold-start prior. Once the
	// load model has accumulated samples in production, its
	// telemetry-fit HeatingW_per_degC survives restart and the config
	// value is ignored. See loadmodel/service.go for the rationale.
	if cfg.Weather != nil {
		loadSvc.SeedHeatingCoef(cfg.Weather.HeatingWPerDegC)
	} else {
		loadSvc.SeedHeatingCoef(0)
	}
	// Temperature source for heating-gain fit: same forecast cache.
	loadSvc.Temp = func(t time.Time) (float64, bool) {
		nowMs := t.UnixMilli()
		rows, err := st.LoadForecasts(nowMs-2*3600*1000, nowMs+2*3600*1000)
		if err != nil || len(rows) == 0 {
			return 0, false
		}
		for _, r := range rows {
			slotLen := r.SlotLenMin
			if slotLen <= 0 {
				slotLen = 60
			}
			end := r.SlotTsMs + int64(slotLen)*60*1000
			if nowMs >= r.SlotTsMs && nowMs < end && r.TempC != nil && usableTrainingWeather(r, t) && r.FetchedAtMs >= forecastSettings.Snapshot().WeatherSinceMS {
				return *r.TempC, true
			}
		}
		return 0, false
	}
	loadSvc.Start(ctx)
	defer loadSvc.Stop()
	slog.Info("loadmodel started", "peak_w", loadPeakW, "quality", loadSvc.Model().Quality())

	// ---- Thermal twins, shadow only (docs/adr/0012) ----
	// Learns each declared room sensor's inertia and heat response from the
	// same outdoor temperature as the load model. It reads and stores, and
	// nothing plans or dispatches from it.
	//
	// The zones come from the catalog already loaded for the drivers, here
	// and again whenever a saved configuration reloads it, so the service
	// reads no driver file itself.
	twinDrivers := func() []config.Driver {
		cfgMu.RLock()
		defer cfgMu.RUnlock()
		return append([]config.Driver(nil), cfg.Drivers...)
	}
	thermalTwins = thermaltwin.NewService(st, tel)
	thermalTwins.Temp = loadSvc.Temp
	thermalTwins.SetZones(thermalTwinZones(twinDrivers(), driverCatalog, func() *config.Heat { cfgMu.RLock(); defer cfgMu.RUnlock(); return cfg.Heat }()))
	thermalTwins.PowerDrivers = func() []string { return thermalTwinPowerDrivers(twinDrivers()) }
	thermalTwins.Start(ctx)
	defer thermalTwins.Stop()

	// ---- Heat control (docs/adr/0012) ----
	// Plans the owner's heat.zones every quarter. It writes nothing unless
	// heat.write is on, and then only through the shared control holds.
	heatCat.set(twinDrivers(), driverCatalog)
	heatSvc = heatrun.New(heatrun.Inputs{
		Config: func() *config.Heat {
			cfgMu.RLock()
			defer cfgMu.RUnlock()
			return cfg.Heat
		},
		Twins:  thermalTwins.Snapshot,
		Latest: tel.LatestMetric,
		Prices: heatPrices(st, func() string {
			cfgMu.RLock()
			defer cfgMu.RUnlock()
			if cfg.Price == nil {
				return ""
			}
			return cfg.Price.Zone
		}),
		Outdoor: heatOutdoor(st, func() int64 { return forecastSettings.Snapshot().WeatherSinceMS }),
		Control: heatCat.control,
		Writer:  heatrun.HoldsWriter{Holds: controlHolds},
		// Every plan and how the slot before it came out, for checking the
		// planner against the house before heat.write is trusted.
		Shadow: &heatrun.JSONLLog{Path: filepath.Join(dataDir, "heat-shadow.jsonl"), MaxBytes: 32 << 20},
		SiteFresh: func() bool {
			cfgMu.RLock()
			meter := cfg.SiteMeterDriver()
			watchdog := time.Duration(cfg.Site.WatchdogTimeoutS) * time.Second
			cfgMu.RUnlock()
			if watchdog <= 0 {
				watchdog = 60 * time.Second
			}
			return meter != "" && !tel.IsStale(meter, telemetry.DerMeter, watchdog)
		},
	})
	heatSvc.Start(ctx)
	defer heatSvc.Stop()

	// ---- Start OCPP 1.6J Central System (optional) ----
	// Chargers dial us, so there is nothing to add to cfg.Drivers and no Lua
	// driver involved. A charge point whose identity (the last segment of the
	// URL it dialed) is named by a loadpoint becomes a device in tel on its
	// first message and dispatch picks it up like any other EV reading. Any
	// other identity is quarantined as pending — visible in the UI, absent
	// from telemetry — so a device that merely knows the shared password
	// cannot inject EV load into dispatch.
	if cfg.OCPP != nil && cfg.OCPP.Enabled {
		approved := ocppApprovedIDs(cfg)
		ocppCfg := &ocpp.Config{
			Enabled:            cfg.OCPP.Enabled,
			Bind:               cfg.OCPP.Bind,
			Port:               cfg.OCPP.Port,
			PortV201:           cfg.OCPP.PortV201,
			Path:               cfg.OCPP.Path,
			Username:           cfg.OCPP.Username,
			Password:           cfg.OCPP.Password,
			HeartbeatIntervalS: cfg.OCPP.HeartbeatIntervalS,
			ChargerSecrets:     cfg.OCPP.ChargerSecrets(),
			ApprovedIDs:        approved,
			ManagedIDs:         ocppStartLimitIDs(cfg, setupMeasurementAtBoot),
		}
		if t := cfg.OCPP.TLS; t != nil {
			ocppCfg.TLS = &ocpp.TLSConfig{
				CertFile:     t.CertFile,
				KeyFile:      t.KeyFile,
				ClientCAFile: t.ClientCAFile,
			}
		}
		srv, err := ocpp.Start(ctx, ocppCfg, tel)
		if err != nil {
			// A charger that cannot reach us is a missing device, not a
			// broken site, so keep the rest of the process running.
			slog.Error("ocpp: central system failed to start", "err", err)
		} else {
			ocppSrv = srv
			defer ocppSrv.Stop()
			// Vehicle profiles: when a charging transaction identifies the
			// car (RFID idTag on 1.6, MacAddress/eMAID idToken on 2.0.1),
			// apply the matching vehicles: profile to the loadpoint bound
			// to that charger — capacity for SoC/planner sizing, plus the
			// profile's charging policy. An identity matching no profile
			// changes nothing (the visitor default); it still shows in the
			// Chargers panel so the operator can paste it into a profile.
			// An adopted charger becomes a device the moment it says what
			// it is, keyed on vendor+serial like any driver-backed one.
			ocppSrv.Handler().SetIdentityReported(func(ident ocpp.ChargerIdentity) {
				registerOCPPDevice(st, ident)
			})
			ocppSrv.Handler().SetVehicleIdentified(func(chargerID, vehicleID, source string) {
				cfgMu.RLock()
				lpID := ""
				for _, lp := range cfg.Loadpoints {
					if lp.DriverName == chargerID {
						lpID = lp.ID
						break
					}
				}
				cfgMu.RUnlock()
				if lpID == "" {
					return
				}
				// The charger's word is the first rule of the
				// identification order (docs/cars.md). An identity no car
				// lists makes the session a visitor's once some car lists
				// identifiers; while none does, it names nobody.
				slog.Info("ocpp: the charger named the car", "charger", chargerID, "lp", lpID, "source", source)
				carsRT.ChargerIdentified(lpID, vehicleID)
			})
			// Charging needs: on an ISO 15118 session the car states what
			// it wants — energy, departure, and on DC its own capacity and
			// state of charge. That is the car actually plugged in rather
			// than an operator's estimate of it, so it takes precedence for
			// the session and reverts on plug-out with everything else.
			ocppSrv.Handler().SetChargingNeeds(func(chargerID string, needs ocpp.ChargingNeeds) {
				cfgMu.RLock()
				lpID := ""
				for _, lp := range cfg.Loadpoints {
					if lp.DriverName == chargerID {
						lpID = lp.ID
						break
					}
				}
				cfgMu.RUnlock()
				if lpID == "" {
					return
				}
				// Capacity first: the SoC anchor below divides delivered
				// energy by it, so anchoring against a stale capacity would
				// re-base the session estimate on the wrong battery.
				if needs.CapacityWh > 0 {
					lpMgr.SetSessionCapacityWh(lpID, needs.CapacityWh)
				}
				if needs.PresentSoC != nil {
					lpMgr.AnchorVehicleSoC(lpID, *needs.PresentSoC)
					carsRT.ChargerReportedLevel(lpID, *needs.PresentSoC)
				}
				target, haveTarget := needs.TargetSoC()
				switch {
				case haveTarget:
					// A departure the car did not state must not erase one
					// the operator did.
					when := needs.DepartureTime
					if when.IsZero() {
						if st, ok := lpMgr.State(lpID); ok {
							when = st.TargetTime
						}
					}
					lpMgr.SetTarget(lpID, target, when)
				case !needs.DepartureTime.IsZero():
					// AC states energy without a battery size, so there is
					// no fraction to derive — but the deadline is still the
					// car's, and it belongs on the operator's own target.
					if st, ok := lpMgr.State(lpID); ok && st.TargetSoC > 0 {
						lpMgr.SetTarget(lpID, st.TargetSoC, needs.DepartureTime)
					}
				}
				slog.Info("ocpp: charging needs applied",
					"charger", chargerID, "lp", lpID,
					"mode", needs.TransferMode, "energy_wh", needs.EnergyWh,
					"capacity_wh", needs.CapacityWh,
					"departure", needs.DepartureTime,
					"target_soc", target, "target_derived", haveTarget)
			})
			slog.Info("ocpp: central system started",
				"port", ocppSrv.Port(),
				"port_v201", cfg.OCPP.PortV201,
				"path", ocppSrv.Path(),
				"note", "listener is reachable on every interface; basic auth gates the socket, and chargers no loadpoint names stay pending outside telemetry")
		}
	}
	// Snapshot hook for GET /api/ocpp/chargers. Left nil when the server is
	// disabled or failed to start, which the endpoint reports as an empty
	// list rather than an error.
	var ocppChargersFn func() map[string]ocpp.ChargerView
	if ocppSrv != nil {
		ocppChargersFn = ocppSrv.Handler().Snapshot
	}

	// Archive observations even when price planning is disabled. The Rust
	// primary forecast runs on a separate worker during replanning, outside
	// physical dispatch. The previous forecast remains its shadow and fallback.
	forecastTrackerSvc := &forecastTracker{refreshIdentity: refreshForecastIdentity, configMu: &forecastConfigMu, store: st, tele: tel, pv: pvSvc, load: loadSvc,
		site: func() forecastSite {
			site := forecastSettings.Snapshot()
			if pvSvc != nil {
				model := pvSvc.Model()
				site.HasPVScale = site.HasPVScale || model.InferredScaleKnown || model.InferredScaleW > 0
			}
			return site
		},
		curtailed: func(time.Time) bool { return forecastCurtail.Active() },
	}
	// No live occupancy source: forecasts keep the established home default.
	if energyplanSupported(runtime.GOOS, runtime.GOARCH) {
		if candidate, err := newRustForecast(st, resolveEnergyplanBinary()); err != nil {
			slog.Warn("primary forecast worker unavailable; using legacy fallback", "err", err)
		} else {
			forecastTrackerSvc.candidate = candidate
			slog.Info("forecast pipeline configured", "primary", "energyplan", "shadow", "legacy", "policy", forecastPipelinePolicy)
		}
	}
	if err := forecastTrackerSvc.Start(ctx); err != nil {
		slog.Warn("forecast archive unavailable", "err", err)
		if forecastTrackerSvc.candidate != nil {
			_ = forecastTrackerSvc.candidate.Close()
		}
		forecastTrackerSvc = nil
	} else {
		defer forecastTrackerSvc.Stop()
	}
	// The long-term archive copies the 30-day tables on its own. It starts
	// even when the tracker did not, and it never shares the tracker's queue.
	forecastLongArchiveSvc := startForecastLongArchive(ctx, st)
	defer forecastLongArchiveSvc.Stop()

	// A small live-identity poll also protects legacy learners when MPC is off.
	// Config/schema/script work stays in Configure; this only reads host identity.
	identityCtx, stopIdentity := context.WithCancel(ctx)
	identityDone := make(chan struct{})
	go func() {
		defer close(identityDone)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-identityCtx.Done():
				return
			case <-tick.C:
				refreshForecastIdentity()
			}
		}
	}()
	defer func() { stopIdentity(); <-identityDone }()

	// ---- Start MPC planner (optional) ----
	mpcSvc = buildMPC(cfg, st, tel, capacities)
	if mpcSvc != nil {
		pvProofLookup := func(name string) mpc.PVCurtailment {
			proof := reg.PVGenerationLimit(name)
			return mpc.PVCurtailment{Driver: name, Proof: proof.Token, MinW: proof.MinW, MaxW: proof.MaxW}
		}
		ctrl.PVGenerationLimit = pvProofLookup
		mpcSvc.PVExecutionAllowed = func(proof mpc.PVCurtailment) bool {
			return control.PVGenerationProofValid(tel, time.Now(), proof, pvProofLookup)
		}
		mpcSvc.PVCurtailmentProbe = func() mpc.PVCurtailment {
			options := forecastSettings.Snapshot().Options
			ctrlMu.Lock()
			defer ctrlMu.Unlock()
			return control.PlanningPVCurtailment(ctrl, tel, options)
		}
		// Plumb the site fuse so the DP joint-plans battery + EV under
		// the fuse from the start (instead of producing plans that
		// dispatch later has to scale via the joint allocator).
		mpcSvc.FuseMaxW = cfg.Fuse.MaxPowerW()
		mpcSvc.PhaseImbalanceW = func() float64 {
			cfgMu.RLock()
			timeout := time.Duration(cfg.Site.WatchdogTimeoutS) * time.Second
			cfgMu.RUnlock()
			if timeout <= 0 {
				timeout = 60 * time.Second
			}
			ctrlMu.Lock()
			defer ctrlMu.Unlock()
			return control.PhaseImbalanceW(tel, ctrl, timeout, time.Now())
		}
		// The planner keeps each clock hour under the owner's import
		// ceiling, from the budget Core's live limit counts.
		mpcSvc.ImportCeiling = func() mpc.ImportCeiling {
			ctrlMu.Lock()
			defer ctrlMu.Unlock()
			return control.PlanningImportCeiling(ctrl)
		}
		// The demand charges' hour in progress counts what the site meter
		// measured, the same counter the import ceiling uses.
		mpcSvc.HourImport = func() mpc.HourImport {
			ctrlMu.Lock()
			defer ctrlMu.Unlock()
			return control.MeasuredHourImport(ctrl)
		}
		// The planner plans each battery within the limits its model has
		// learned and trusts (srcfl/ftw#2068), at the temperature it has now.
		mpcSvc.LearnedBatteryLimits = func(driver string, tempC *float64) []battery.Plateau {
			modelsMu.Lock()
			defer modelsMu.Unlock()
			if m := models[driver]; m != nil {
				return m.Plateaus.KnownAt(tempC)
			}
			return nil
		}
		// Cap planned export below the fuse when the operator set a site
		// export ceiling, so the DP never schedules a discharge that would
		// over-export and trip an inverter (the Ferroamp 0x8030 fault).
		// A config reload refreshes it together with FuseMaxW.
		mpcSvc.MaxExportW = cfg.Site.MaxExportW
		if pvSvc != nil {
			// Use the unanchored structural predictor here: the MPC also
			// receives PVResidualCorrect, which captures the same
			// structural-vs-live bias the now-anchor would apply, so
			// wiring Predict (anchored) would double-correct and the
			// planner would see ~0 W PV on a sunny day with a heavy
			// downward residual. See pvmodel.Service.PredictStructural.
			mpcSvc.PV = pvSvc.PredictStructural
			mpcSvc.PVResidualCorrect = pvSvc.ResidualCorrect
			mpcSvc.PVUncertaintyW = pvSvc.ResidualStdW
			mpcSvc.PVRelativeUncertainty = pvSvc.RelativeUncertainty
		}
		// Downside-PV safety planning (forecast − k·σ) — replaces the old SoC
		// safety floor. k comes from the Plan card's slider (resolved above);
		// nothing stored → 1.0, k=0 → raw forecast.
		mpcSvc.PVForecastSafetyK = cfg.Planner.EffectiveSafetyK(safetyK)
		if cfg.Planner != nil {
			mpcSvc.MinArbitrageSpreadOreKwh = cfg.Planner.MinArbitrageSpreadOreKwh
		}
		mpcSvc.Load = loadSvc.Predict
		mpcSvc.SiteMeter = cfg.SiteMeterDriver()
		// The mathematical planner co-optimizes every scheduled loadpoint.
		// The service retains the first entry for its Go-DP emergency fallback.
		mpcSvc.LoadpointStates = func() []loadpoint.State {
			states := commandableLoadpoints(lpMgr.States(), readsOnlyCharger)
			if lpController != nil {
				for i := range states {
					if hold, ok := lpController.GetManualHold(states[i].ID, time.Now()); ok {
						states[i].ManualActive, states[i].ManualChargeW = true, hold.PowerW
					}
				}
			}
			return states
		}
		// The deadline reserve holds to the plan's limits. The controller
		// reads them under its own locks; it is assigned further down.
		mpcSvc.PlanningLimits = func(st loadpoint.State) (minW, maxW float64, steps []float64) {
			return lpController.PlanningLimits(st)
		}
		mpcSvc.Loadpoints = func() []*mpc.LoadpointSpec {
			specs := make([]*mpc.LoadpointSpec, 0)
			for _, st := range commandableLoadpoints(lpMgr.States(), readsOnlyCharger) {
				if !st.PluggedIn || st.ChargingDeclined {
					continue
				}
				// An active boost lease may carry a session-local EV target and
				// departure. It overrides planning inputs without mutating the
				// operator's recurring loadpoint schedule; once the lease stops,
				// the normal schedule is still exactly as it was.
				effectiveTarget := st.TargetSoC
				effectiveTargetTime := st.TargetTime
				boostActive := false
				if lpController != nil {
					if lease, status := lpController.BatteryBoost(st.ID, time.Now()); status.Active {
						boostActive = true
						if lease.EVTargetSoC > 0 {
							effectiveTarget = lease.EVTargetSoC
						}
						if !lease.DepartureAt.IsZero() {
							effectiveTargetTime = lease.DepartureAt
						}
					}
				}
				// Schedule gate: only extend the DP with an EV-SoC
				// dimension when the operator has set BOTH a target SoC
				// and a future deadline. Without a schedule the DP
				// previously planned EV charging speculatively across
				// the full 48 h horizon — drawing battery + grid budget
				// against a target the operator never asked for. With
				// no schedule, EV is left to the loadpoint controller's
				// reactive surplus-only behaviour.
				if effectiveTarget <= 0 || effectiveTargetTime.IsZero() ||
					(!effectiveTargetTime.After(time.Now()) && !st.FinishAtVehicleLimit) {
					continue
				}
				// Capacity, level and limits come from the session's car
				// (docs/cars.md). The loadpoint's state carries the car's
				// capacity, 60 kWh when nobody knows it, and its level: the
				// car's last reading plus the energy delivered to it since,
				// which the cars runtime anchors each tick. That is the
				// level the app shows. The car's charge limit caps the plan
				// only while its level is the car's own and still exact.
				car := evPlanCar(st, carsRT)
				capWh, initSoC, socSource := car.CapacityWh, car.InitialSoC, car.Source
				vehicleChargeLimit := car.ChargeLimit // 0 = unknown
				goal := st
				goal.TargetSoC = effectiveTarget
				if boostActive {
					goal.FinishAtVehicleLimit = false
				}
				targetSoC := loadpoint.PlanningTarget(goal, vehicleChargeLimit)
				maxSoC := targetSoC
				// Guard against degenerate grids: if current SoC > maxSoC
				// (already over target), grow the ceiling to current so
				// the DP can at least represent it (no charging will be
				// scheduled). The deadline penalty handles the rest.
				if initSoC > maxSoC {
					maxSoC = initSoC
				}
				// Published prices choose among feasible times. Missing later
				// prices never turn a saved deadline into a surplus-only goal.
				slog.Debug("mpc: loadpoint spec", "id", st.ID, "soc", initSoC,
					"soc_source", socSource, "target", effectiveTarget, "target_at", effectiveTargetTime,
					"max_soc", maxSoC, "vehicle_limit", vehicleChargeLimit)
				ctrlMu.Lock()
				noBatteryToEV := !(ctrl.BatteryCoversEV || boostActive)
				ctrlMu.Unlock()
				charging, chargeDuration := lpMgr.ChargingPeriod(st.ID)
				minW, maxW, steps := planningLimitsForLoadpoint(st, cfg)
				specs = append(specs, &mpc.LoadpointSpec{
					ID:               st.ID,
					CapacityWh:       capWh,
					Levels:           11,
					SoCMin:           0,
					SoCMax:           maxSoC,
					InitialSoC:       initSoC,
					PluggedIn:        true,
					TargetSoC:        targetSoC,
					TargetAt:         effectiveTargetTime,
					MinChargeW:       minW,
					MaxChargeW:       maxW,
					AllowedStepsW:    steps,
					ChargeEfficiency: loadpoint.DefaultChargeEfficiency,
					SurplusOnly:      st.SurplusOnly,
					NoBatteryToEV:    noBatteryToEV,
					Charging:         mpc.DefaultChargingPeriods(charging, chargeDuration.Seconds()),
				})
			}
			return specs
		}
		if cfg.Price != nil {
			mpcSvc.ExportBonusOreKwh = cfg.Price.ExportBonusOreKwh
			mpcSvc.ExportFeeOreKwh = cfg.Price.ExportFeeOreKwh
			mpcSvc.ExportFloorOreKwh = cfg.Price.ExportFloorOreKwh
			mpcSvc.VATPercent = cfg.Price.VATPercent
			mpcSvc.DemandPricePerKW = cfg.Price.DemandPricePerKW
			mpcSvc.DemandTopN = cfg.Price.DemandTopN
			mpcSvc.DemandNightWeight = cfg.Price.DemandNightWeight
		}
		mpcSvc.Timezone = localzone.Name()
		mpcSvc.HouseholdMeasurement = func() telemetry.ForecastReading {
			site := forecastSettings.Snapshot()
			return tel.ForecastMeasurementNow(site.Meter, site.Options)
		}
		// Persist every replan's Diagnostic so operators can inspect
		// past decisions in the planner_diagnostics table.
		mpcSvc.SaveDiag = func(d *mpc.Diagnostic, reason string) error {
			js, err := json.Marshal(d)
			if err != nil {
				return err
			}
			return st.SaveDiagnostic(d.ComputedAtMs, reason, d.Zone,
				d.TotalCostOre, d.Horizon, string(js))
		}
		if forecastTrackerSvc != nil {
			mpcSvc.ForecastSnapshot = forecastTrackerSvc.Snapshot
			forecastTrackerSvc.setReplan(mpcSvc.RequestReplan)
		}
		// If the restored control mode is a planner variant, push the
		// corresponding mpc.Mode before the first solve so the plan is built
		// with the strategy the user actually picked — not whatever
		// cfg.planner.mode says. control.PlannerMPCMode is the shared mapping
		// (same one the API and HA setters use), so the three paths can't
		// drift. The persisted plan is restored before Start as well, so the
		// first solve replaces it instead of racing it.
		if mm, ok := control.PlannerMPCMode(ctrl.Mode); ok {
			mpcSvc.Defaults.Mode = mm
		}
		restoreLatestMPCDiagnostic(st, mpcSvc, time.Now())
		mpcSvc.Start(ctx)
		defer mpcSvc.Stop()
		// Inject plan → control.State. Both callbacks are wired:
		//   PlanTarget — legacy grid-target path (grid_target_w, mode str)
		//   SlotDirective — new energy-allocation path (Wh per slot)
		// State.UseEnergyDispatch picks which one is actually used when a
		// planner mode is active.
		ctrl.PlanTarget = mpcSvc.SlotAt
		ctrl.SlotDirective = func(now time.Time) (control.SlotDirective, bool) {
			d, ok := mpcSvc.SlotDirectiveAt(now)
			if !ok {
				return control.SlotDirective{}, false
			}
			// SlotDirectiveFromMPC lives in package control so tests
			// and main share the plan→EMS field map.
			dir := control.SlotDirectiveFromMPC(d)
			return dir, control.PlanningPVDirectiveValid(ctrl, tel, dir)
		}
		// Default to the energy-allocation path. The plan is a
		// scheduler (decides WHEN each strategy applies); the EMS is
		// the regulator (decides HOW batteries react — from live
		// telemetry, not plan forecasts).
		// `planner.legacy_dispatch: true` opts back to the old
		// PI-on-grid-target path for emergency rollback. Config loading
		// has already turned the removed `use_energy_dispatch` key into
		// legacy_dispatch.
		ctrl.UseEnergyDispatch = energyDispatchEnabled(cfg)
		slog.Info("mpc planner started",
			"mode", mpcSvc.Defaults.Mode,
			"capacity_wh", mpcSvc.Defaults.CapacityWh,
			"horizon", mpcSvc.Horizon,
			"interval", mpcSvc.Interval,
			"pvtwin", pvSvc != nil)
		// Startup replan: the scheduled tick is up to mpcSvc.Interval
		// (15 min) away. Don't make the operator wait — fire one
		// immediately so /api/mpc/plan is populated as soon as
		// telemetry, prices, and forecasts have settled. Observe ctx
		// during the warm-up sleep so SIGTERM during startup doesn't
		// keep this goroutine alive past shutdown.
		firstPlanReady := planInputsReady(mpcSvc, tel, mpcSvc.Defaults.CapacityWh > 0)
		go func() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second): // give drivers a moment to seed SoC
			}
			if ctx.Err() != nil {
				return
			}
			_ = mpcSvc.ReplanWithReason(ctx, "startup")
			slog.Info("mpc: startup replan completed")
			firstPlanWhenReady(ctx, mpcSvc, firstPlanReady, firstPlanPoll, firstPlanLimit)
		}()
	}

	// One tracker for every dispatch path: storage, PV curtail and EV all
	// report refused commands here, and it walks a driver that cannot
	// actuate to its declared default. Built before the loadpoint
	// controller because that controller needs it. See
	// driver_failure_default.go.
	actuation := newDriverActuationTracker(tel)

	// An OCPP charge point is not in the driver registry — it connected to us
	// rather than being dialled — so route by name: if an online, adopted
	// charger answers to it, command it over OCPP, otherwise fall through to
	// the Lua driver registry. Periodic dispatch uses SendWithOutcome /
	// SendCycle and must take this same path; wiring those straight to the
	// registry is how planner ticks never reached an OCPP wallbox.
	evRouter := newEVCommandRouter(ocppSrv, reg.Send, reg.SendWithOutcome, reg.SendEVContinuation)
	evSend := func(ctx context.Context, name string, payload []byte) error {
		if standbyHeld() {
			return drivers.ErrActuationHeld
		}
		if offGrid.Held() && !reg.OffGridAllows(name, payload) {
			return drivers.ErrActuationHeld
		}
		if reg.ControlBlocked() || reg.CommandBlocked() && !drivers.IsEVStanddown(payload) {
			return fmt.Errorf("setup measurement mode or meter identity blocks charger commands")
		}
		return evRouter.Send(ctx, name, payload)
	}

	// ---- EV loadpoint controller ----
	// loadpoint.Controller owns per-tick EV dispatch, including the
	// energy-allocation contract, snapping and phase transitions.
	//
	// Adapters here keep loadpoint independent of mpc/telemetry
	// (mpc already imports loadpoint — the cycle must go this way).
	// lpController is forward-declared earlier so the MPC spec builder
	// closure can push grid-deferred state into it.
	{
		planAdapter := func(now time.Time) (loadpoint.Directive, bool) {
			if mpcSvc == nil {
				return loadpoint.Directive{}, false
			}
			d, ok := mpcSvc.SlotDirectiveAt(now)
			if !ok {
				return loadpoint.Directive{}, false
			}
			return d.LoadpointDirective(), true
		}
		telAdapter := func(driver string) (loadpoint.EVSample, bool) {
			cfgMu.RLock()
			watchdog := time.Duration(cfg.Site.WatchdogTimeoutS) * time.Second
			cfgMu.RUnlock()
			health := tel.DriverHealth(driver)
			if health != nil && health.WatchdogTimeoutOverride > 0 {
				watchdog = health.WatchdogTimeoutOverride
			}
			deviceID, _ := runningDeviceID(reg, driver)
			ocppOnline := ocppSrv != nil && ocppSrv.Handler().IsOnline(driver) && ocppSrv.Handler().IsApproved(driver)
			if ocppOnline {
				deviceID = currentOCPPDeviceID(ocppSrv.Handler(), driver)
			}
			return currentEVSample(tel.Get(driver, telemetry.DerEV), health, watchdog, time.Now(), ocppOnline, deviceID)
		}
		// evSend routes OCPP chargers past the driver registry; loadpoints
		// stay unaware of the difference.
		lpController = loadpoint.NewController(lpMgr, planAdapter, telAdapter, evSend)
		// A charger that answers every poll and refuses every setpoint is
		// the storage bug of #800 on the EV wire: it holds its last
		// current and the plan keeps counting the load. Only the periodic
		// ev_set_current is reported — see loadpoint.DispatchOutcomeFunc
		// for the sends that are deliberately not.
		lpController.SetOutcomeSender(func(ctx context.Context, name string, payload []byte, outcome func(error)) error {
			if standbyHeld() {
				return drivers.ErrActuationHeld
			}
			if offGrid.Held() && !reg.OffGridAllows(name, payload) {
				return drivers.ErrActuationHeld
			}
			if reg.ControlBlocked() || reg.CommandBlocked() && !drivers.IsEVStanddown(payload) {
				return fmt.Errorf("setup measurement mode or meter identity blocks charger commands")
			}
			return evRouter.SendWithOutcome(ctx, name, payload, outcome)
		})
		lpController.SetCycleSender(func(ctx context.Context, name string, payload []byte, cycleID uint64) error {
			// A pause/resume cycle is how a phase change gets sent. Off-grid
			// does not run one, not even for a forced charge; the charger
			// hold is the plain 0 W command.
			if offGrid.Held() || standbyHeld() {
				return drivers.ErrActuationHeld
			}
			if reg.ControlBlocked() || reg.CommandBlocked() && !drivers.IsEVStanddown(payload) {
				return fmt.Errorf("setup measurement mode or meter identity blocks charger commands")
			}
			return evRouter.SendCycle(ctx, name, payload, cycleID)
		})
		lpController.SetVehicleControlAllowed(reg.CanControl)
		lpController.SetOffGridForce(reg)
		lpController.SetDispatchOutcome(actuation.recordCommandOutcome)
		lpController.SetDriverOnline(loadpointDispatchGate(
			func(name string) bool {
				return ocppSrv != nil && ocppSrv.Handler().IsOnline(name) && ocppSrv.Handler().IsApproved(name)
			},
			readsOnlyCharger,
			func(name string) bool {
				health := tel.DriverHealth(name)
				return health != nil && health.IsOnline()
			},
		))
		// An observe-only or read-only charger is never offered current
		// again after a refusal; an approved OCPP charger may be.
		lpController.SetChargerControlAllowed(chargerControlAllowed(reg, func(name string) bool {
			return ocppSrv != nil && ocppSrv.Handler().IsOnline(name) && ocppSrv.Handler().IsApproved(name)
		}))
		// Wire the site fuse so the per-phase EV clamp and the
		// phase-split derivation can use the actual site voltage and
		// breaker rating instead of hard-coding 230 V × 16 A.
		lpController.SetSiteFuse(loadpoint.SiteFuse{
			MaxAmps:  cfg.Fuse.MaxAmps,
			Voltage:  cfg.Fuse.Voltage,
			PhaseCnt: cfg.Fuse.Phases,
		})
		// Wire the joint fuse-budget allocator: when battery + EV would
		// together bust the fuse, dispatch publishes a cap on EV W; the
		// loadpoint controller honours it so battery and EV cooperatively
		// share the budget instead of oscillating against the fuse guard.
		lpController.SetFuseEVMax(func() (float64, bool) {
			ctrlMu.Lock()
			defer ctrlMu.Unlock()
			// The cap is measured for the phases this tick's commands name.
			return control.EVFuseBudget(tel, ctrl, lpMgr.States(), lpController.FuseConfigs(), ctrl.SiteFuseAmps*ctrl.SiteFuseVoltage*float64(ctrl.SiteFusePhases))
		})
		lpController.SetImportLimited(func() bool {
			ctrlMu.Lock()
			defer ctrlMu.Unlock()
			return ctrl.PeakImportCeilingW > 0
		})
		lpController.SetFusePhaseRoomA(func() (float64, bool) {
			ctrlMu.Lock()
			defer ctrlMu.Unlock()
			return control.EVFusePhaseRoomA(ctrl)
		})
		lpController.SetFuseLimitReason(func() string {
			ctrlMu.Lock()
			defer ctrlMu.Unlock()
			return control.EVLimitReason(ctrl)
		})
		lpController.SetSitePhases(func() (loadpoint.SitePhases, bool) {
			ctrlMu.Lock()
			defer ctrlMu.Unlock()
			return control.SitePhases(tel, ctrl)
		})
		// Every lease is preflighted and re-evaluated on each loadpoint tick.
		// This closure owns site/battery health because those concepts belong
		// to core, not to the protocol-neutral loadpoint package.
		lpController.SetBatteryBoostSafety(func(id string, lease loadpoint.BatteryBoostLease) loadpoint.BatteryBoostStopReason {
			ctrlMu.Lock()
			mode := ctrl.Mode
			batteryHeld := holdBlocksBoost(ctrl, lease, time.Now())
			siteMeter := ctrl.SiteMeterDriver
			ctrlMu.Unlock()
			if mode == control.ModeIdle || mode == control.ModeCharge {
				return loadpoint.BatteryBoostStoppedCoreMode
			}
			if batteryHeld {
				return loadpoint.BatteryBoostStoppedBatteryHold
			}
			// A binding fuse or import limit is no reason to stop: the car's
			// limit comes from the measured meter either way, and the battery's
			// discharge is what makes room under it.
			cfgMu.RLock()
			watchdog := time.Duration(cfg.Site.WatchdogTimeoutS) * time.Second
			// The configured on-grid level is only the fallback: a level the
			// inverter reports replaces it (socfloor.OnGrid), as for dispatch.
			configFloor := make(map[string]*float64, len(cfg.Batteries))
			var plannerSoCMin *float64
			if cfg.Planner != nil {
				plannerSoCMin = cfg.Planner.SoCMin
			}
			for name, batteryCfg := range cfg.Batteries {
				configFloor[name] = batteryCfg.SoCMin
			}
			cfgMu.RUnlock()
			if watchdog <= 0 {
				watchdog = 60 * time.Second
			}
			if siteMeter == "" || tel.IsStale(siteMeter, telemetry.DerMeter, watchdog) {
				return loadpoint.BatteryBoostStoppedSiteSafety
			}
			if h := tel.DriverHealth(siteMeter); h == nil || !h.IsOnline() {
				return loadpoint.BatteryBoostStoppedSiteSafety
			}
			lpState, ok := lpMgr.State(id)
			if !ok {
				return loadpoint.BatteryBoostStoppedLoadpointDriver
			}
			lpHealth := tel.DriverHealth(lpState.DriverName)
			if lpHealth == nil || !lpHealth.IsOnline() || tel.IsStale(lpState.DriverName, telemetry.DerEV, watchdog) {
				return loadpoint.BatteryBoostStoppedLoadpointDriver
			}
			capMu.RLock()
			batteryNames := make([]string, 0, len(capacities))
			for name := range capacities {
				batteryNames = append(batteryNames, name)
			}
			capMu.RUnlock()
			usable := 0
			for _, name := range batteryNames {
				h := tel.DriverHealth(name)
				// A configured-but-never-started battery has no health row and is
				// ignored (for example a disabled config entry). Once a source
				// has participated, stale/offline/faulted state withdraws the
				// whole lease rather than silently changing its reserve basis.
				if h == nil {
					continue
				}
				r := tel.Get(name, telemetry.DerBattery)
				if !h.CanControl() || r == nil || r.SoC == nil || tel.IsStale(name, telemetry.DerBattery, watchdog) {
					return loadpoint.BatteryBoostStoppedBatteryUnavailable
				}
				usable++
				floor := lease.MinBatterySoC
				var device *float64
				if v, ok := r.SoCFloorOnGridNow(time.Now()); ok {
					device = &v
				}
				floor = batteryBoostReserveFloor(floor, device, configFloor[name], plannerSoCMin)
				if *r.SoC <= floor {
					return loadpoint.BatteryBoostStoppedBatteryReserve
				}
			}
			if usable == 0 {
				return loadpoint.BatteryBoostStoppedBatteryUnavailable
			}
			return ""
		})
		// The manager binds saved holds to charger hardware and session. The
		// controller restores only after fresh telemetry supplies those IDs.
		lpController.SetManualHoldSaver(func(id string, h loadpoint.ManualHold, cleared bool) {
			if err := lpMgr.PersistManualHold(id, h, cleared); err != nil && !errors.Is(err, state.ErrWritePending) {
				slog.Warn("failed to persist manual charging choice", "lp", id, "err", err)
			}
		})
		const lpBatteryBoostKeyPrefix = "loadpoint_battery_boost:"
		for _, lpState := range lpMgr.States() {
			key := lpBatteryBoostKeyPrefix + lpState.ID
			v, ok := evWrites.LoadConfig(key)
			if !ok || v == "" || v == "{}" {
				continue
			}
			var lease loadpoint.BatteryBoostLease
			if err := json.Unmarshal([]byte(v), &lease); err != nil ||
				!lpController.RestoreBatteryBoost(lpState.ID, lease, time.Now()) {
				_ = evWrites.SaveConfig(key, "{}")
				slog.Warn("discarded invalid persisted battery boost lease", "lp", lpState.ID, "err", err)
				continue
			}
			slog.Info("restored bounded battery boost lease", "lp", lpState.ID, "expires_at", lease.ExpiresAt)
		}
		lpController.SetBatteryBoostSaver(func(id string, lease loadpoint.BatteryBoostLease, cleared bool) {
			key := lpBatteryBoostKeyPrefix + id
			if cleared {
				if err := evWrites.SaveConfig(key, "{}"); err != nil && !errors.Is(err, state.ErrWritePending) {
					slog.Warn("failed to clear persisted battery boost lease", "lp", id, "err", err)
				}
				return
			}
			b, err := json.Marshal(lease)
			if err != nil {
				slog.Warn("failed to marshal battery boost lease", "lp", id, "err", err)
				return
			}
			if err := evWrites.SaveConfig(key, string(b)); err != nil && !errors.Is(err, state.ErrWritePending) {
				slog.Warn("failed to persist battery boost lease", "lp", id, "err", err)
			}
		})
		lpController.SetBatteryBoostStopped(func(id string, reason loadpoint.BatteryBoostStopReason) {
			if mpcSvc == nil {
				return
			}
			go mpcSvc.ReplanWithReason(context.Background(), "loadpoint_battery_boost_stopped")
			slog.Info("battery boost stopped — replan requested", "lp", id, "reason", reason)
		})
		// Wire the matched-vehicle reader for auto-wake. When the
		// loadpoint is commanding power but the matched Tesla
		// reports `Stopped` / `Disconnected` / `Complete`, the
		// controller fires a charge_start command at the vehicle
		// driver — TeslaBLEProxy translates it to BLE and re-engages
		// the session. Without this, a long pause from the surplus
		// clamp (or arbitrage-mode planning) detaches Tesla and
		// nothing software-side can wake it.
		lpController.SetVehicleStatus(func(lpID string) (string, string, bool) {
			// The session's car's own source, live. A car is woken only
			// when the box knows it is the one on this charger.
			report, ok := carsRT.LiveReport(lpID)
			if !ok {
				return "", "", false
			}
			return report.Driver, report.ChargingState, true
		})

		lpController.SetVehicleRefreshTarget(func(lpID string) (string, error) {
			lp, ok := lpMgr.State(lpID)
			if !ok || !lp.PluggedIn {
				return "", nil
			}
			cfgMu.RLock()
			defer cfgMu.RUnlock()
			return configuredVehicleRefreshDriver(cfg.Drivers, carsRT.Sources(lpID))
		})

		// At a plug-in the box cannot name, each car that could be on the
		// charger is asked to read itself now, so a reading made after the
		// plug-in arrives before the box asks (docs/cars.md, rule 2). The
		// command wakes no car and spends no wake budget.
		carsRT.SetPlugInRead(func(driver string) {
			// Off the tick: the lookup reads the driver's file.
			go func() {
				cfgMu.RLock()
				name, _ := configuredVehicleRefreshDriver(cfg.Drivers, []string{driver})
				cfgMu.RUnlock()
				if name == "" {
					return
				}
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				if err := evSend(ctx, name, []byte(`{"action":"plug_in"}`)); err != nil {
					slog.Debug("cars: plug-in read not taken", "vehicle_driver", name, "err", err)
				}
			}()
		})

		lpController.SetVehicleChargeState(func(lpID string) (loadpoint.VehicleChargeState, bool) {
			// Only the session's car can say its goal is done, from a live
			// report made during this connection.
			report, ok := carsRT.LiveReport(lpID)
			if !ok || !lpMgr.VehicleObservationApplies(lpID, report.At) {
				return loadpoint.VehicleChargeState{}, false
			}
			return loadpoint.VehicleChargeState{SoC: report.SoC, Limit: report.ChargeLimit, State: report.ChargingState}, true
		})

		// Wire the EV-available surplus computation for the
		// surplus_only clamp. We want the W of PV that exceeds house
		// load, regardless of how the home battery is currently
		// splitting it — otherwise on a sunny day with the home
		// battery absorbing all surplus the EV controller would see
		// gridW≈0 and conclude "no surplus", contradicting reality.
		//
		// Identity (using api.go's convention `loadW = gridW − batW
		// − pvW − evW`): pvSurplus = −pvW − loadW = −gridW + batW
		// + evW. We compute the right-hand form because the
		// telemetry store already publishes those three signals
		// directly. Returns (_, false) when the site meter is
		// missing — without it we can't bound grid import.
		// Wire the peak-remaining-surplus reader for the surplus_only
		// 1Φ-fallback decision. Iterates the MPC plan's remaining
		// daylight slots and returns max(−pvW − loadW). When that
		// peak can't sustain a 3Φ minimum (4140 W on a 6 A 3Φ
		// charger), surplus_only locks the loadpoint to 1Φ for the
		// day rather than pausing it forever — a slow-charging EV
		// is still better than no charging at all.
		lpController.SetPeakRemainingSurplusW(func() (float64, bool) {
			if mpcSvc == nil {
				return 0, false
			}
			plan := mpcSvc.Latest()
			if plan == nil || len(plan.Actions) == 0 {
				return 0, false
			}
			now := time.Now()
			endOfDay := time.Date(now.Year(), now.Month(), now.Day(),
				23, 59, 59, 0, now.Location())
			var peak float64
			any := false
			for _, a := range plan.Actions {
				slotEnd := time.UnixMilli(a.SlotStartMs).Add(
					time.Duration(a.SlotLenMin) * time.Minute)
				if slotEnd.Before(now) {
					continue
				}
				if time.UnixMilli(a.SlotStartMs).After(endOfDay) {
					break
				}
				surplus := -a.PVW - a.LoadW
				if !any || surplus > peak {
					peak = surplus
					any = true
				}
			}
			if !any {
				return 0, false
			}
			return peak, true
		})

		// Near-term peak surplus: same scan but capped at now + window.
		// pickSurplusSteps consults this to decide if a 3Φ window is
		// imminent enough to be worth waiting for. When near-term <
		// 3Φ minimum but day-peak is, we'd rather charge 1Φ now and
		// switch to 3Φ later than sit idle waiting.
		//
		// "Surplus" here is leftover PV after house load, minus
		// planned PV-soak battery charge. Grid-funded battery
		// charge does not consume leftover the car can take. A
		// borderline-PV day where the battery soaks 4.5 kW of a
		// 5 kW leftover would otherwise pin the gate to 3Φ based
		// on a peak the battery is about to eat.
		lpController.SetNearTermPeakSurplusW(func(window time.Duration) (float64, bool) {
			if mpcSvc == nil {
				return 0, false
			}
			plan := mpcSvc.Latest()
			if plan == nil {
				return 0, false
			}
			return mpc.PeakPlannedSurplusForEV(plan.Actions, time.Now(), window)
		})

		lpController.SetSiteSurplusForEV(func() (float64, bool) {
			meterDriver := cfg.SiteMeterDriver()
			if meterDriver == "" {
				return 0, false
			}
			// Refuse to publish a surplus when the meter is stale —
			// last-known SmoothedW lingers indefinitely after a
			// driver crash, and trusting it would silently violate
			// the surplus_only "never import" promise. The watchdog
			// timeout matches what the control loop uses elsewhere
			// for site-meter staleness.
			watchdog := time.Duration(cfg.Site.WatchdogTimeoutS) * time.Second
			if watchdog <= 0 {
				watchdog = 60 * time.Second
			}
			if tel.IsStale(meterDriver, telemetry.DerMeter, watchdog) {
				return 0, false
			}
			meter := tel.Get(meterDriver, telemetry.DerMeter)
			if meter == nil {
				return 0, false
			}
			gridW := meter.SmoothedW
			// Sum battery only over drivers that are currently online.
			// A crashed battery driver leaves SmoothedW at last-known
			// (e.g. +5 kW from a sunny moment) which would inflate
			// surplus indefinitely.
			var batW float64
			for _, r := range tel.ReadingsByType(telemetry.DerBattery) {
				if h := tel.DriverHealth(r.Driver); h == nil || h.Status == telemetry.StatusOffline {
					continue
				}
				batW += r.SmoothedW
			}
			evW := tel.SumOnlineEVW()
			// Surplus-only EV may take leftover PV after house load.
			// When the battery is soaking PV, that charge is not offered
			// this tick (EV dispatch runs first). When the battery is
			// already importing, leftover PV is the car's — surplus-only
			// is an EV policy, not a site import ban. See
			// loadpoint.SurplusAvailableForEVW.
			surplusOnlyActive := false
			if lpController != nil && lpController.AnyLoadpointSurplusActive() {
				surplusOnlyActive = true
			}
			return loadpoint.SurplusAvailableForEVW(gridW, batW, evW, surplusOnlyActive), true
		})

		// Bat-SoC surplus-unlock: feed the controller a live home-battery
		// SoC reading so a loadpoint with a `surplus_unlock_bat_soc_pct`
		// schedule can flip into surplus-snap mode when the battery is
		// already comfortable. Sums online battery readings; (_, false)
		// when no battery driver is online so the controller leaves the
		// arm state untouched (hysteresis preserved across blips).
		lpController.SetBatSoCProvider(func() (float64, bool) {
			var total, count float64
			for _, r := range tel.ReadingsByType(telemetry.DerBattery) {
				if h := tel.DriverHealth(r.Driver); h == nil || h.Status == telemetry.StatusOffline {
					continue
				}
				if r.SoC == nil || *r.SoC <= 0 {
					continue
				}
				total += *r.SoC
				count++
			}
			if count == 0 {
				return 0, false
			}
			return total / count, true
		})
	}

	// ---- Self-update checker ----
	// Probes the GitHub Releases API in the background; the ftw command and
	// the UI read the cached result via /api/version/check. Only Core started
	// by the launcher from its release slots updates itself (ADR 0007): a
	// native install, or Docker from deploy/docker. Balena changes
	// FTW_VERSION and redeploys, and the Home Assistant app follows
	// Supervisor. Deps.SelfUpdate stays nil there,
	// which makes every /api/version/* handler return 503; the UI then says
	// who updates FTW instead of offering an update.
	var selfUpdater *selfupdate.Checker
	if nativeRoot != "" {
		// FTW_SELFUPDATE_CURRENT_VERSION overrides what the checker thinks
		// it's running so dev / QA can force update_available=true without
		// rebuilding with a fake -ldflags Version. Scoped to the checker
		// only — /api/status, User-Agent, HA discovery keep reporting the
		// real build version. Unset in production; logged loudly when set.
		current := Version
		if v, ok := os.LookupEnv("FTW_SELFUPDATE_CURRENT_VERSION"); ok && v != "" {
			current = v
			slog.Warn("selfupdate: CurrentVersion overridden for testing",
				"real_version", Version, "reported_version", current,
				"env", "FTW_SELFUPDATE_CURRENT_VERSION")
		}
		// FTW_RELEASE_MIRROR serves the release list at /releases and the
		// packages at /download/<tag>/, as GitHub does. It exists to test the
		// native chain with releases that are not published; leave it unset.
		var releasesURL, nativeReleaseURL, fixReleaseURL string
		if mirror := strings.TrimRight(os.Getenv("FTW_RELEASE_MIRROR"), "/"); mirror != "" {
			releasesURL, nativeReleaseURL = mirror+"/releases", mirror+"/download"
			slog.Warn("selfupdate: native releases come from a mirror", "url", mirror)
		}
		// FTW_FIX_MIRROR serves fix builds at /download/<tag>/ to test fix
		// trials without publishing; leave it unset.
		if mirror := strings.TrimRight(os.Getenv("FTW_FIX_MIRROR"), "/"); mirror != "" {
			fixReleaseURL = mirror + "/download"
			slog.Warn("selfupdate: fix builds come from a mirror", "url", mirror)
		}
		selfUpdater = selfupdate.New(selfupdate.Config{
			CurrentVersion:     current,
			CurrentStateSchema: state.SchemaVersion,
			StatusPath:         filepath.Join(nativeRoot, "update-status.json"),
			NativeRoot:         nativeRoot,
			NativeTrialTimeout: nativeTrialTimeout,
			ReleasesURL:        releasesURL,
			NativeReleaseURL:   nativeReleaseURL,
			FixReleaseURL:      fixReleaseURL,
			FixTrials:          fixTrialsHere(),
			CurrentCommit:      selfupdate.BuildCommit(),
			FixSettings:        func(tag string) error { return saveFixSettings(nativeRoot, *configPath, tag) },
			NativeRestart: func() error {
				restartOnce.Do(func() {
					reexecAfterShutdown, exitCode = false, 1
					close(restartCh)
				})
				return nil
			},
			// Publish events.UpdateAvailable when a new release lands so
			// the notifications service (or any other subscriber) can act
			// without polling the checker directly.
			Bus: bus,
		}, st)
		selfUpdater.Start(ctx)
		slog.Info("selfupdate enabled", "native_root", nativeRoot,
			"channel", selfUpdater.Info().Channel)
		trial.armFixWindow(func() {
			restartOnce.Do(func() {
				reexecAfterShutdown, exitCode = false, 1
				close(restartCh)
			})
		})
	}

	// ---- Start HTTP API ----
	// Self-sovereign site identity: always generated on first boot, Nova-
	// format (P-256 PEM) so federation can reuse it, but never dependent on
	// Nova being enabled. Canonical path is the same nova.key default so
	// existing federated gateways keep their claimed key.
	identityKeyPath := filepath.Join(filepath.Dir(statePath), "nova.key")
	if cfg.Nova != nil && cfg.Nova.KeyPath != "" {
		identityKeyPath = cfg.Nova.KeyPath
	}
	identityState, identityErr := loadSiteIdentity(identityKeyPath)
	switch {
	case identityErr != nil:
		// Binding and platform checks fail closed. Never create a replacement
		// key when state is incomplete or this host cannot protect it.
		slog.Warn("site identity disabled", "err", identityErr, "path", identityKeyPath)
	case identityState.Bound != nil:
		slog.Info("site identity ready (hardware-bound)",
			"gateway_id", identityState.Binding.GatewayID,
		)
	case identityState.Nova != nil:
		slog.Info("site identity ready", "pubkey_prefix", identityState.Nova.PublicKeyHex()[:16])
	}

	// The web-push provider, built before the uplink because the dead man's
	// rows carry its VAPID signature. Engine-owned, keyed by stored
	// subscriptions rather than by config, so a household using ntfy loses
	// nothing when the app enables it. Its VAPID key is the box's own,
	// generated on first run beside state.db exactly as nova.key is, and it
	// signs VAPID tokens and nothing else. Wired into the notifications
	// engine and the API further down, once those exist.
	var webPush *notifications.WebPush
	if st != nil {
		vapidPath := filepath.Join(filepath.Dir(statePath), "webpush.key")
		if vapidKey, err := nova.LoadOrCreateIdentity(vapidPath); err != nil {
			slog.Warn("web push disabled — VAPID key unavailable", "err", err, "path", vapidPath)
		} else if wp, err := notifications.NewWebPush(vapidKey, pushSubscriptionSource{st: st}); err != nil {
			slog.Warn("web push disabled", "err", err)
		} else {
			webPush = wp
		}
	}

	// The FTW app's uplink. It speaks the app's own protocol end to end and
	// reaches the box through the encrypted FTW Cloud tunnel.
	appLinkWatchdog := time.Duration(cfg.Site.WatchdogTimeoutS) * time.Second
	if appLinkWatchdog <= 0 {
		appLinkWatchdog = 60 * time.Second
	}
	boxID := ""
	if identityState.Nova != nil {
		boxID = identityState.Nova.PublicKeyHex()[:16]
	}
	// The app's window onto this box's own HTTP API. Handed to the uplink
	// now and filled in below, once the API server exists.
	appAPI := &lateAPI{}
	// FTW Cloud as app sessions see it, bound below once the link exists.
	appCloud := &cloudSession{}
	// Owners hear about agents through the notification service, bound
	// below once it exists, as FTW Cloud's grant notices are.
	cloudNotify := &cloudNotices{}
	agents := &agentPorts{logs: logRing, cfg: cfg, cfgMu: cfgMu, st: st, notices: cloudNotify, cars: carsRT}
	// The solar meter's scale: each solar driver's rated AC power, else the
	// panels' rated DC power from the config as it stands.
	pvRated := pvRatings{
		ac: func(driver string) float64 {
			if env := reg.Env(driver); env != nil {
				return env.RatedPowerW()
			}
			return 0
		},
		dc: func() float64 {
			cfgMu.RLock()
			defer cfgMu.RUnlock()
			return forecastRatedPVW(cfg.Weather)
		},
	}
	appEnroll, appUplink, appLinkEnabled, appLinkErr := startAppLink(
		ctx, cfg, identityKeyPath, boxID, Version,
		st, tel, mpcSvc, heatSvc, lpMgr, lpController, carsRT, priceSvc, ctrl, ctrlMu, plannerPrefs,
		controlRev, appLinkWatchdog, liveMeasurementOptions, appAPI, appCloud, agents, pvRated,
	)
	// The house password's lock, the one answer to whether it is on: Core
	// asks for it, and a box with it on has an owner (ADR 0014).
	houseLockOn := func() bool {
		cfgMu.RLock()
		defer cfgMu.RUnlock()
		return cfg.API.LANAuth
	}
	// The claim code, before FTW Cloud's first roster can list it.
	setUpClaim(appEnroll, *boxFile, filepath.Dir(*configPath), houseLockOn)
	switch {
	case appLinkErr != nil:
		slog.Warn("app link unavailable", "err", appLinkErr)
	case appLinkEnabled:
		slog.Info("app link ready", "transport", "cloud",
			"paired_devices", appEnroll.AuthorisedCount())
	default:
		slog.Info("app link disabled — set app_link.enabled to turn it on")
	}
	// A kind only an owner may hear skips the browsers of phones that are
	// no longer owners.
	if webPush != nil && appEnroll != nil {
		webPush.SetOwners(ownerByDevice(appEnroll))
	}

	// FTW Cloud: the phones' own sessions with the box, carried as
	// ciphertext the service cannot read, from the first pairing on; and a
	// signed, readable copy of the house, off until an owner turns it on.
	// Both use the one FTW Cloud connection.
	var appTunnel *appuplink.Tunnel
	var appExchange *appuplink.Exchange
	if appUplink != nil {
		appTunnel = appUplink.Tunnel()
		appExchange = appUplink.Exchange()
	}
	cloudLink := startCloudLink(ctx, statePath, Version, st, appEnroll,
		tel, ctrl, ctrlMu, controlRev, appLinkWatchdog, liveMeasurementOptions, priceSvc, appAPI, cloudNotify, appTunnel, appExchange, carsRT, webPush, pvRated)
	appCloud.bind(cloudLink)
	if cloudLink != nil {
		agents.home = cloudLink.Home
		agents.notice = cloudLink.Notice
	}

	// The anonymous fleet ping: how many boxes, which versions, which drivers.
	// Its separate Cloud HTTP route keeps daily totals; the encrypted app path
	// stays opaque and stores no routed traffic.
	// The bundled drivers dir is deliberately not passed: which drivers this
	// build ships with is compiled in, not discovered on disk. See
	// fleetCatalogue for what that buys.
	retireLocalStatistics(st, cloudLink)
	answer := statsAnswer{link: cloudLink}
	fleetPinger, fleetPingErr := startFleetPing(
		ctx, cfg, cfgMu, st, answer, tel, selfUpdater, Version, config.ManagedDriversDirOverride,
	)
	if fleetPingErr != nil {
		slog.Warn("fleet ping unavailable", "err", fleetPingErr)
	}
	// The daily energy report, under the same answer. It goes straight to
	// FTW Cloud's /v1/energy; Settings shows what it carries.
	energyReport := startEnergyReport(ctx, cfg, cfgMu, st, answer)
	// Research sharing: the owner's own yes, off until Settings turns it on.
	researchSharer := startResearch(ctx, cfg, cfgMu, st, Version)

	mutationPolicy := apiMutationPolicy()
	mutationPolicy.LANAuthEnabled = houseLockOn
	mutationPolicy.VerifyLANSecret = func(secret string) bool {
		return api.VerifyStoredLANSecret(st, secret)
	}
	lanAuth.Bind(mutationPolicy.LANAuthEnabled, mutationPolicy.VerifyLANSecret)

	bundle := components.BundleFromEnv()
	var caseBox *communitycase.Box
	var caseSigner communitycase.Signer
	if cloudLink != nil {
		caseSigner = cloudLink.SignCommunityCase
	}
	caseService, caseErr := communitycase.NewService(os.Getenv("FTW_COMMUNITY_CASES_URL"))
	if caseErr == nil {
		caseBox, caseErr = communitycase.Open(filepath.Join(dataDir, "community-cases"), caseService, caseSigner)
	}
	if caseErr != nil {
		slog.Warn("FTW community cases unavailable")
	}
	caseRuntime := "unknown"
	if nativeRoot != "" {
		caseRuntime = "native"
	}
	if homeAssistantIngressEnabled() {
		caseRuntime = "home_assistant"
	}
	deps = &api.Deps{
		CommunityCases:   caseBox,
		CommunityRuntime: caseRuntime,
		GridState:        gridTracker,
		OffGridHeld:      offGrid.Held,
		OffGridForce:     reg,
		MutationPolicy:   mutationPolicy,
		Tel:              tel, LogRing: logRing, Ctrl: ctrl, CtrlMu: ctrlMu,
		State: st,
		CapMu: capMu, Capacities: capacities, TelemetryCapacities: telemetryCapacities,
		BatteryIdentity: batteryIdentity,
		AppEnroll:       appEnrollForAPI(appEnroll, appUplink, st, appLinkEnabled, agents),
		Agents:          agentsForAPI(agents),
		Claim:           claimForAPI(appEnroll, agents, cloudLink),
		FleetPing:       fleetPinger,
		DriverUsage:     fleetping.NewUsage(cfg.FleetPing.Resolved(), answer.shares),
		EnergyReport:    energyReport,
		Research:        researchSharer,
		Cloud:           cloudForAPI(cloudLink),
		CfgMu:           cfgMu, Cfg: cfg, ConfigPath: *configPath,
		ConfigApplier:       applyConfigChange,
		DriverDir:           resolveDriverDir(),
		UserDriverDir:       *userDriversDirFlag,
		DriverMQTTFactory:   reg.MQTTFactory,
		DriverModbusFactory: reg.ModbusFactory,
		DriverARPLookup:     reg.ARPLookup,
		Models:              models, ModelsMu: modelsMu, ModelWrites: modelWrites,
		SelfTune: selfTune,
		DtS:      float64(cfg.Site.ControlIntervalS),
		SaveConfig: func(path string, cfg *config.Config) error {
			err := config.SaveStored(st, path, cfg)
			if err == nil && appEnroll != nil {
				// A house password set or removed changes whether the
				// box waits for its owner.
				appEnroll.RecheckClaim()
			}
			return err
		},
		WebDir:            *webDir,
		ColdDir:           coldDir,
		DataDir:           dataDir,
		StatePath:         statePath,
		BackupDir:         backupDir,
		BackupEveryDays:   cfg.State.BackupDays(),
		DataMaintenanceMu: dataMaintenanceMu,
		DiskCheck:         diskChecker.Report,
		StandbyStatus: func() standby.Status {
			if standbyGuard == nil {
				return standby.Status{State: standby.StateDisabled}
			}
			return standbyGuard.Snapshot()
		},
		StandbyTakeover: func() (standby.Status, error) {
			if standbyGuard == nil {
				return standby.Status{State: standby.StateDisabled}, standby.ErrStandbyDisabled
			}
			return standbyGuard.Takeover()
		},
		StandbyRelease: func() (standby.Status, error) {
			if standbyGuard == nil {
				return standby.Status{State: standby.StateDisabled}, standby.ErrStandbyDisabled
			}
			return standbyGuard.Release()
		},
		// Rollback points an older Docker Core left beside state.db. They
		// are listed and deleted, never taken or restored.
		SnapshotDir:      filepath.Join(filepath.Dir(statePath), "snapshots"),
		Prices:           priceSvc,
		Forecast:         forecastSvc,
		MPC:              mpcSvc,
		PlannerPrefs:     plannerPrefs,
		PVModel:          pvSvc,
		LoadModel:        loadSvc,
		ThermalTwin:      thermalTwins,
		HeatPlan:         heatSvc,
		ControlHolds:     controlHolds,
		ForecastLearning: forecastTrackerSvc,
		Loadpoints:       lpMgr,
		Cars:             carsRT,
		LoadpointCtrl:    lpController,
		OCPPChargers:     ocppChargersFn,
		EVSend:           evSend,
		SiteDispatchBlocked: func() string {
			if reason := setupRuntimeBlockReason(); reason != "" {
				return reason
			}
			return siteDispatchNow(tel, cfg, cfgMu, ctrl, ctrlMu, time.Now()).offGrid(offGrid.Held()).Reason
		},
		SetupRuntimeMeasurementOnly: func() bool { return setupMeasurementAtBoot },
		SetupMeterIdentity:          func(name string) (string, bool) { return runningDeviceID(reg, name) },
		SetupControlReady: func(candidate *config.Config) error {
			if err := candidate.Validate(); err != nil {
				return err
			}
			meter := candidate.SiteMeterDriver()
			cfgMu.RLock()
			same := sameSetupMeterConfiguration(cfg, candidate)
			cfgMu.RUnlock()
			if !same {
				return fmt.Errorf("save and measure the selected site meter before enabling control")
			}
			id, ok := runningDeviceID(reg, meter)
			if !ok || candidate.Setup == nil || id != candidate.Setup.MeterIdentity {
				return fmt.Errorf("the selected site meter has not confirmed this device identity")
			}
			timeout := time.Duration(candidate.Site.WatchdogTimeoutS) * time.Second
			if timeout <= 0 {
				timeout = 60 * time.Second
			}
			ctrlMu.Lock()
			gate := siteMeterGateLocked(tel, ctrl, meter, candidate.Fuse.MaxAmps, candidate.Fuse.Phases, timeout, time.Now())
			ctrlMu.Unlock()
			if !gate.Allowed() {
				return fmt.Errorf("measure before enabling control: %s", gate.Reason)
			}
			return nil
		},
		HistoryMeasurementSources: liveMeasurementOptions,
		SiteMeasurementSources: func() telemetry.ForecastOptions {
			return forecastSettings.Snapshot().Options
		},
		HA:               haOwner.Bridge,
		HABroker:         haOwner.BrokerFor,
		Registry:         reg,
		DriverRepository: driverRepository,
		Events:           bus,
		Notifications:    notifSvc,
		SelfUpdate:       selfUpdater,
		Restart: func(context.Context) error {
			// Drop the main control loop out of its select so every defer
			// (HA Stop, st.Close, http.Shutdown, …) runs cleanly. The
			// first defer then re-execs or os.Exit(1) per restartPlan.
			restartOnce.Do(func() {
				reexecAfterShutdown, exitCode = restartPlan(bundle)
				close(restartCh)
			})
			return nil
		},
		Bundle:  bundle,
		Version: Version,
	}
	srv := api.New(deps)
	srv.StartCommunityCases(ctx)
	// From here an app session reaches the same handler the LAN does, with
	// the same trust boundary, carrying the enrolled device's identity.
	appAPI.bind(srv)
	// Dev-mode proxy: when FTW_PROXY_UPSTREAM is set (e.g.
	// http://192.168.1.139:8080), /api/* is forwarded to that instance so
	// the local UI renders live data without owning the control loop.
	// Unset / empty = proxy disabled, /api/* served locally as normal.
	// Read-only by default — writes (POST/PUT/…) come back as 403 so a
	// stray Save in the dev UI can't mutate the real instance. Set
	// FTW_PROXY_READONLY=0 if you explicitly need to exercise write paths.
	handler := srv.Handler()
	if up := os.Getenv("FTW_PROXY_UPSTREAM"); up != "" {
		u, err := url.Parse(up)
		if err != nil || u.Scheme == "" || u.Host == "" {
			slog.Error("FTW_PROXY_UPSTREAM invalid — must be like http://host:port", "value", up, "err", err)
			return
		}
		readOnly := true
		if v, ok := os.LookupEnv("FTW_PROXY_READONLY"); ok {
			switch strings.ToLower(v) {
			case "0", "false", "no", "off":
				readOnly = false
			}
		}
		handler = proxy.Wrap(handler, proxy.Config{Upstream: u, ReadOnly: readOnly})
		slog.Warn("proxy enabled — /api/* forwards upstream",
			"upstream", u.String(),
			"read_only", readOnly)
	}
	// Swap the boot-phase handler for the fully wired mux — the listener
	// bound at startup stays; no port gap for healthcheck probes.
	apiHandler.Swap(handler)
	slog.Info("HTTP API ready", "addr", httpSrv.Addr)
	if trial == nil {
		reconcileNativeFallback(nativeRoot, Version, selfUpdater)
	}

	defer func() {
		shutdownCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	// ---- Notifications (always constructed so API + applier hold live refs) ----
	// Provider selection uses the strategy registry in internal/notifications;
	// only "ntfy" is registered today, but adding a new one is drop-in.
	notifProvider = notifications.NewProvider(cfg.Notifications)
	var notifPub notifications.Publisher
	if notifProvider != nil {
		notifPub = notifProvider
	}
	notifSvc = notifications.New(cfg.Notifications, notifPub, func(name string) (string, string, string, bool) {
		dev := st.LookupDeviceByDriverName(name)
		if dev == nil {
			return "", "", "", false
		}
		return dev.DeviceID, dev.Make, dev.Serial, true
	})
	// The control.not_following rule reads the box's own answer to "Are we
	// in control?", the one GET /api/status serves.
	notifSvc.SetControlReader(srv.ControlStates)
	ctrlJournal.start(ctx, srv.JournalVerdicts, st)
	// Warning and error counts per hour, so the support file covers a week
	// of them after the log ring has turned over or the box has restarted.
	go runLogDigest(ctx, logRing, st)
	// FuseReader: on each HealthTick the fuse_over_limit rule reads
	// the site meter's live per-phase currents from telemetry and
	// compares against cfg.Fuse.MaxAmps. Closes over cfg + cfgMu so
	// hot-reloaded fuse changes take effect without restart; closes
	// over tel so new metric emits are picked up immediately.
	notifSvc.SetFuseReader(func() (map[string]float64, float64, bool) {
		cfgMu.RLock()
		siteMeter := cfg.SiteMeterDriver()
		limitA := cfg.Fuse.MaxAmps
		cfgMu.RUnlock()
		if siteMeter == "" || limitA <= 0 {
			return nil, 0, false
		}
		amps := map[string]float64{}
		for _, phase := range []string{"l1", "l2", "l3"} {
			if v, _, ok := tel.LatestMetric(siteMeter, "meter_"+phase+"_a"); ok {
				amps[strings.ToUpper(phase)] = v
			}
		}
		if len(amps) == 0 {
			return nil, limitA, false
		}
		return amps, limitA, true
	})
	notifSvc.Subscribe(bus)
	cloudNotify.svc.Store(notifSvc)
	// Persist every dispatch to state.notification_log via a bus
	// subscriber so the notifications package stays free of storage
	// logic. The UI reads this table through /api/notifications/history.
	bus.Subscribe(events.KindNotificationDispatched, func(e events.Event) {
		ev, ok := e.(events.NotificationDispatched)
		if !ok {
			return
		}
		entry := state.NotificationEntry{
			TsMs:      ev.Time.UnixMilli(),
			EventType: ev.EventType,
			Driver:    ev.Driver,
			Title:     ev.Title,
			Body:      ev.Body,
			Priority:  ev.Priority,
			Status:    ev.Status,
			Error:     ev.Error,
		}
		recordWithRetry("notification_log", func() error { return st.RecordNotification(entry) })
	})
	// Web push runs beside whatever provider the config names. The provider
	// itself was built before the uplink (the dead man's rows carry its
	// signature); here it joins the engine and the API.
	if webPush != nil {
		notifSvc.AddPublisher(webPush)
		deps.WebPush = webPush
	}
	// FTW Cloud carries the catalogue's events to the owners' phones,
	// signed, when the grant includes them. The publisher only queues.
	if cloudLink != nil {
		notifSvc.AddPublisher(notifications.CloudPublisher{Queue: cloudEventQueue(cloudLink)})
	}
	notifSvc.SetChargingFacts(func(id string) (notifications.ChargingFacts, bool) {
		lp, ok := lpMgr.State(id)
		if !ok {
			return notifications.ChargingFacts{}, false
		}
		return notifications.ChargingFacts{
			Plugged: lp.PluggedIn, LevelKnown: lp.PluggedIn && lp.SoCSource != "assumed", HasGoal: lp.TargetSoC > 0,
		}, true
	})
	if cloudLink != nil {
		deps.PushResync = cloudLink.RosterChanged
	}
	// The loadpoint manager publishes its session latches (completion,
	// interruption) on the same bus the engine listens to.
	if lpMgr != nil {
		lpMgr.SetBus(bus)
	}
	replanOnPlugIn(bus, mpcSvc)
	// Late-bind onto the Deps literal that was built earlier with a nil
	// notifSvc (the deps struct is assembled before this block runs).
	deps.Notifications = notifSvc
	if cfg.Notifications != nil && cfg.Notifications.Enabled {
		name := "webpush"
		if notifProvider != nil {
			name = notifProvider.Name()
		}
		slog.Info("notifications enabled", "provider", name)
	}

	// ---- HA MQTT bridge (optional) ----
	haOwner.Apply(cfg.HomeAssistant)
	defer haOwner.Stop()

	// ---- Nova Core federation (optional) ----
	// Publishes telemetry to Sourceful Nova Core's MQTT broker (NATS
	// MQTT adapter). Requires a one-time `ftw nova-claim`
	// bootstrap to register the gateway's ES256 key and provision
	// device/DER records under an org. When disabled or unconfigured,
	// this block is a no-op.
	if cfg.Nova != nil && cfg.Nova.Enabled {
		// Reuse the startup result. A failed or adopted Home Link binding
		// must never reach a create-if-missing key path later in boot.
		if identityState.Nova == nil {
			slog.Warn("nova federation disabled — canonical identity unavailable", "path", identityKeyPath)
		} else if pub, err := nova.Start(cfg.Nova, identityState.Nova, st, tel,
			nova.WithDriverInventory(func(now time.Time) (driverinventory.Snapshot, error) {
				cfgMu.RLock()
				driverCfg := append([]config.Driver(nil), cfg.Drivers...)
				cfgMu.RUnlock()
				return driverinventory.Build(now, driverinventory.Input{
					HostVersion:       Version,
					Drivers:           driverCfg,
					RunningNames:      reg.Names(),
					Health:            tel.AllHealth(),
					UserDriverDir:     *userDriversDirFlag,
					ManagedDriverDir:  driverRepository.EffectiveDir(),
					BundledDriverDir:  resolveDriverDir(),
					RepositoryDrivers: inventoryRepositoryArtifacts(driverRepository),
				})
			}),
		); err != nil {
			slog.Warn("nova publisher failed to start", "err", err)
		} else if pub != nil {
			defer pub.Stop()
			slog.Info("nova federation enabled",
				"mqtt", fmt.Sprintf("%s:%d", cfg.Nova.MQTTHost, cfg.Nova.MQTTPort),
				"gateway_serial", cfg.Nova.GatewaySerial,
				"schema_mode", cfg.Nova.SchemaMode)
		}
	}

	// ---- Background: SQLite history retention (hourly) ----
	go rolloffLoop(ctx, st, coldDir, dataMaintenanceMu)

	// ---- Background: daily state.db recovery snapshot ----
	go snapshotLoop(ctx, st)

	// ---- Background: nightly check for silent disk damage ----
	go diskChecker.Run(ctx)

	// ---- Background: full backups on another disk ----
	go srv.RunBackupSchedule(ctx)

	// ---- Control loop ----
	controlInterval := time.Duration(cfg.Site.ControlIntervalS) * time.Second
	if controlInterval <= 0 {
		controlInterval = 2 * time.Second // same guard as the tick
	}
	// fuseMaxW is recomputed per tick from ctrl.SiteFuse* under ctrlMu —
	// the config apply callback updates those fields directly, so a
	// startup snapshot here would go stale on the first hot-reload.
	dtS := controlInterval.Seconds()
	// Every dispatch command carries its own deadline — see
	// driverCommandTimeout for the stall it bounds.
	driverCmdTimeout := driverCommandTimeout(controlInterval)
	if lpController != nil {
		lpController.SetCommandTimeout(driverCmdTimeout)
	}

	// Graceful shutdown: the loop below now handles the stop signals.
	close(bootDone)

	ticker := time.NewTicker(controlInterval)
	defer ticker.Stop()
	var saveCount uint64
	var lastMissingPlanReplan time.Time
	const missingPlanReplanCooldown = 5 * time.Second
	// One-shot replan when the FIRST DerVehicle reading arrives. The
	// startup replan ran with whatever fallback SoC was available; once
	// the Tesla / vehicle driver gets ground truth from the car, the
	// plan should incorporate it (especially for EV target deadlines).
	// Per-loadpoint last observed draw for the EV-stop edge replan.
	// A falling edge (was >100 W, now <50 W while still plugged in)
	// signals the EV finished or paused itself — the slot's plan no
	// longer reflects reality (battery may have been held at 0 to leave
	// room for the EV; with EV gone the freed PV should be re-allocated).
	// Cooldown shares the fuse-replan cooldown to keep per-second flap
	// from spamming the optimizer.
	evDrawPrev := map[string]float64{}
	// declinedPrev is each plugged-in car's refusal latch on the last tick;
	// declineReplanReason replans when it moves.
	declinedPrev := map[string]bool{}
	var lastEVStopReplan time.Time
	const evStopReplanCooldown = 60 * time.Second
	var staleDefaults staleSiteDefaultTracker
	solarFeed := newSolarFeedSender()
	// Every path out of a tick calls tickDone. The first one commits a native
	// trial, so a release that cannot run its control loop is never committed.
	// A tick blocked by a stale meter or by setup still counts.
	tickSup := newTickSupervisor(time.Now(), controlInterval)
	trialPending := true
	tickDone := func() {
		tickSup.beat(time.Now(), controlInterval)
		if !trialPending {
			return
		}
		trialPending = false
		if err := trial.complete(selfUpdater); err != nil {
			slog.Error("native trial readiness commit failed", "err", err)
			os.Exit(1)
		}
	}
	supCtx, stopSup := context.WithCancel(ctx)
	defer stopSup()
	go tickSup.run(supCtx, time.Second, time.Now, func() {
		if offGrid.Held() || standbyHeld() {
			return
		}
		capMu.RLock()
		observeOnlySnap := observeOnly
		capMu.RUnlock()
		sendDefaultsInParallel(reg.Names(), func(name string) {
			sendDriverDefault(supCtx, srv, name, "control_tick_stalled", observeOnlySnap)
		})
	}, func() { os.Exit(1) })
	for {
		select {
		case <-sigc:
			slog.Info("shutting down")
			cloudLink.Bye(cloudwire.ByeShutdown, cloudByeWait)
			markNativeCleanExit(nativeRoot)
			ctrlJournal.shutdown()
			flushLogDigest(context.Background(), logRing, st, time.Now())
			flushHistoryOnStop(st)
			if err := st.RecordEvent("shutdown"); err != nil {
				slog.Warn("failed to persist shutdown event", "err", err)
			}
			return
		case <-restartCh:
			if reexecAfterShutdown {
				slog.Info("restart requested via API — shutting down to re-exec in-process")
			} else {
				slog.Info("restart requested via API — exiting cleanly so the supervisor brings us back")
			}
			// A restart the box chose, an update among them: FTW Cloud holds
			// back "box out of reach" until the box is back.
			cloudLink.Bye(cloudwire.ByeUpdate, cloudByeWait)
			markNativeCleanExit(nativeRoot)
			ctrlJournal.shutdown()
			flushLogDigest(context.Background(), logRing, st, time.Now())
			flushHistoryOnStop(st)
			if err := st.RecordEvent("restart"); err != nil {
				slog.Warn("failed to persist restart event", "err", err)
			}
			return
		case <-ticker.C:
			cfgMu.RLock()
			nextInterval := time.Duration(cfg.Site.ControlIntervalS) * time.Second
			cfgMu.RUnlock()
			if nextInterval <= 0 {
				nextInterval = 2 * time.Second
			}
			if nextInterval != controlInterval {
				ticker.Reset(nextInterval)
				controlInterval = nextInterval
				dtS = nextInterval.Seconds()
				if lpController != nil {
					lpController.SetCommandTimeout(driverCommandTimeout(nextInterval))
				}
				slog.Info("control interval updated", "interval", nextInterval)
			}
			tickNow := time.Now()
			nowMs := tickNow.UnixMilli()

			// ---- Grid state: on grid or islanded, from the inverters ----
			var gridDrivers []string
			for name := range tel.AllHealth() {
				gridDrivers = append(gridDrivers, name)
			}
			gs, gridChanged := gridTracker.Observe(tickNow, gridstate.Reports(tel, gridDrivers, tickNow))
			if gridChanged {
				slog.Info("grid state changed", "state", gs.State, "since", time.UnixMilli(gs.SinceMs).UTC(), "reports", gs.Reports)
			}
			held, gridHoldChanged := offGrid.Observe(gs)
			if gridHoldChanged {
				if held {
					slog.Warn("off-grid: FTW is observing and will not actuate", "grid", gs.State)
				} else {
					slog.Info("on-grid: FTW may actuate again", "grid", gs.State)
				}
			}
			// A band's minimum and maximum are both released while actuation
			// is held, and the next plan on either side of that edge is
			// made without or with the band. FTW still sends nothing off
			// the grid.
			if mpcSvc != nil {
				mpcSvc.SetSiteOffGrid(held)
				if gridHoldChanged {
					mpcSvc.RequestReplan("grid_state")
				}
			}
			// A forced charge lasts its session or the outage, whichever
			// ends first; the next outage starts at 0 W again.
			if !offGrid.Held() {
				reg.EndOffGridForces()
			} else {
				endUnpluggedV2XForces(reg, tel)
			}

			// ---- Continuous learning: feed (last_command, actual) per battery ----
			// Skip while self-tune is active — the override would corrupt RLS.
			if !selfTune.Status().Active {
				modelsMu.Lock()
				ctrlMu.Lock()
				lastTargets := append([]control.DispatchTarget{}, ctrl.LastTargets...)
				ctrlMu.Unlock()
				for _, t := range lastTargets {
					r := tel.Get(t.Driver, telemetry.DerBattery)
					if r == nil {
						continue
					}
					m, ok := models[t.Driver]
					if !ok {
						continue
					}
					soc := 0.5
					if r.SoC != nil {
						soc = *r.SoC
					}
					m.Update(t.TargetW, r.SmoothedW, soc, dtS, nowMs)
				}
				modelsMu.Unlock()
			}

			// ---- Self-tune tick ----
			if selfTune.Status().Active {
				modelsMu.Lock()
				selfTune.Tick(func(name string) (float64, float64, bool) {
					r := tel.Get(name, telemetry.DerBattery)
					if r == nil {
						return 0, 0, false
					}
					soc := 0.5
					if r.SoC != nil {
						soc = *r.SoC
					}
					return r.SmoothedW, soc, true
				}, models, dtS, nowMs)
				modelsMu.Unlock()
			}

			// ---- Watchdog: mark stale drivers offline, revert them to autonomous ----
			cfgMu.RLock()
			watchdogTimeout := time.Duration(cfg.Site.WatchdogTimeoutS) * time.Second
			troubleshootingMode := cfg.Site.TroubleshootingMode
			measurementOnly := setupMeasurementAtBoot
			cfgMu.RUnlock()
			if measurementOnly {
				// Keep the record and telemetry alive without watchdog defaults,
				// charger standdowns, self-tuning or normal physical dispatch.
				lpMgr.RollSchedules(tickNow.UTC())
				carsRT.Tick()
				if _, err := persistTelemetryTick(st, tel, snapshotTickPersistControl(ctrl, ctrlMu), nowMs, watchdogTimeout, energyIdentity, forecastSettings.Snapshot()); err != nil {
					slog.Warn("setup measurement persistence failed", "err", err)
				}
				tickDone()
				continue
			}
			if watchdogTimeout <= 0 {
				watchdogTimeout = 60 * time.Second
			}
			capMu.RLock()
			observeOnlySnap := observeOnly
			capMu.RUnlock()
			watchdogDefaulted := make(map[string]struct{})
			for _, tr := range tel.WatchdogScan(watchdogTimeout) {
				if !tr.Online {
					slog.Warn("driver telemetry stale — marking offline + reverting to autonomous",
						"name", tr.Name, "timeout", watchdogTimeout)
					if offGrid.Held() || standbyHeld() {
						slog.Info("actuation held: not sending watchdog default", "name", tr.Name)
					} else {
						sendDriverDefault(ctx, srv, tr.Name, "watchdog", observeOnlySnap)
					}
					watchdogDefaulted[tr.Name] = struct{}{}
					bus.Publish(events.DriverLost{Driver: tr.Name, At: time.Now()})
				} else {
					slog.Info("driver telemetry recovered — back online", "name", tr.Name)
					bus.Publish(events.DriverRecovered{Driver: tr.Name, At: time.Now()})
				}
			}
			// Same law for a driver that is answering but cannot actuate,
			// whether it says so itself or core found out by having its
			// commands refused. Joins watchdogDefaulted so the freshness
			// gate below doesn't send it a second default this tick. See
			// driver_failure_default.go.
			for _, name := range actuation.update(tickNow, observeOnlySnap) {
				if offGrid.Held() || standbyHeld() {
					slog.Info("actuation held: not sending fault default", "name", name)
				} else {
					sendDriverDefault(ctx, srv, name, driverCannotActuateReason, observeOnlySnap)
				}
				watchdogDefaulted[name] = struct{}{}
			}
			// Fire a HealthTick so subscribers that track user-level
			// thresholds (e.g. notifications) can evaluate their own
			// rules without the control loop knowing about them.
			bus.Publish(events.HealthTick{Health: tel.AllHealth(), Now: time.Now()})

			// ---- Shared pre-dispatch freshness boundary ----
			// Compute one verdict before any normal EV/storage/PV command.
			// A stale site meter, or stale phase currents once that fuse
			// telemetry exists, closes every physical dispatch path. Safe
			// standdown/default commands remain permitted.
			ctrlMu.Lock()
			ctrl.ObserveSiteImport(tel)
			freshness := siteDispatchGateLocked(tel, ctrl, watchdogTimeout, tickNow)
			siteMeterDriver := ctrl.SiteMeterDriver
			forecastIntent := forecastCurtailmentActive(ctrl, tickNow)
			ctrlMu.Unlock()
			forecastCurtail.ObserveIntent(forecastIntent)
			if reason := setupRuntimeBlockReason(); reason != "" {
				freshness.Reason = reason
			}
			offGridHeld := offGrid.Held()
			standbyPassive := standbyHeld()
			freshness = freshness.offGrid(offGridHeld)
			if standbyPassive {
				freshness.Reason = "standby_passive"
			}
			pendingDefaults, enteredStale, recovered := staleDefaults.update(
				freshness.owesDefaults(offGridHeld || standbyPassive), siteMeterDriver, reg.Names(),
			)
			if enteredStale {
				slog.Warn("site dispatch inhibited — reverting controllable drivers to autonomous",
					"site_meter", siteMeterDriver, "reason", freshness.Reason,
					"timeout", watchdogTimeout)
				if troubleshootingMode {
					slog.Info("troubleshooting: site dispatch inhibited",
						"site_meter", siteMeterDriver, "reason", freshness.Reason,
						"timeout", watchdogTimeout)
				}
			}
			if recovered {
				slog.Info("site dispatch freshness recovered", "site_meter", siteMeterDriver)
			}
			for _, name := range pendingDefaults {
				if _, alreadyDefaulted := watchdogDefaulted[name]; alreadyDefaulted {
					continue
				}
				sendDriverDefault(ctx, srv, name, freshness.Reason, observeOnlySnap)
			}

			// Loadpoint observation and schedule rolling stay live while the
			// gate is closed. TickWithDispatch sends an explicit 0 W standdown
			// instead of executing a schedule or persistent manual hold. Off
			// grid that stand-down is the only charger write, apart from a
			// charge the operator forced on one charger.
			lpMgr.RollSchedules(tickNow.UTC())
			if lpController != nil && !standbyPassive {
				lpController.SetStandDownReason(freshness.Reason)
				lpController.SetOffGridHold(offGridHeld)
				lpController.TickWithDispatch(ctx, tickNow, freshness.Allowed())
			}

			// The cars follow the chargers just observed: plug-ins and
			// unplugs, which car each session is, and each car's own
			// readings, which anchor the session it is on (docs/cars.md).
			// Runs after Tick's Observe so a reading wins over that tick's
			// inference.
			carsRT.Tick()

			if !freshness.Allowed() {
				// Clear before persisting: persistTelemetryTick snapshots
				// ctrl, so the stored tick has to show the hold already
				// released rather than one the blocked tick never executed.
				clearBatteryManualHoldForDispatchBlock(ctrl, ctrlMu)
				sampleCount, err := persistTelemetryTick(st, tel, snapshotTickPersistControl(ctrl, ctrlMu), nowMs, watchdogTimeout, energyIdentity, forecastSettings.Snapshot())
				if err != nil {
					slog.Warn("tick persistence failed", "samples", sampleCount, "err", err)
				}
				tickDone()
				continue
			}

			// ---- Compute dispatch ----
			capMu.RLock()
			capsSnap := make(map[string]float64, len(capacities))
			for k, v := range capacities {
				capsSnap[k] = v
			}
			capMu.RUnlock()

			// Surplus-only EV reserve: aggregate PV headroom to leave
			// for surplus_only loadpoints. Per LP, reserves
			// min(MaxChargeW, CurrentPowerW + EVRampHeadroomW) so the
			// figure tracks the EV's actual draw rather than its
			// theoretical max — when an EV is physically holding at
			// e.g. 2.5 kW (1Φ × 11 A under phase hysteresis), the prior
			// "reserve = MaxChargeW = 11 kW" form ate ~8.5 kW of the
			// available surplus and starved the battery on
			// over-forecast PV slots even when the plan said charge.
			// Result is injected into ctrl.EVSurplusOnlyReserveW and
			// consumed by dispatch.go in both the energy and the
			// legacy/reactive paths. Computed every tick so toggling
			// surplus_only, plugging/unplugging, or an EV ramp picks
			// up immediately.
			// Build the wake-kick-active set so the reserve calc can
			// hold the floor for an LP whose wallbox is actively
			// offering current to a still-ramping EV. Without this,
			// the home battery would snatch the freed surplus during
			// the brief gap before the EV's contactor settles.
			lpStatesSnapshot := lpMgr.States()
			var wakeKickActiveIDs map[string]bool
			if lpController != nil {
				now := time.Now()
				for i := range lpStatesSnapshot {
					st := &lpStatesSnapshot[i]
					// Populate ManualActive on the dispatch-path snapshot
					// (lpMgr.States() doesn't set it — only the API does) so
					// SurplusReserveW can drop the reserve for a force-charging
					// LP. Without this the manual/schedule override in
					// SurplusReserveW never sees a manual hold and the
					// no-discharge floor flaps the battery support.
					if _, ok := lpController.GetManualHold(st.ID, now); ok {
						st.ManualActive = true
					}
					st.BatteryBoosted = lpController.HasActiveBatteryBoost([]loadpoint.State{*st}, now)
					if !st.PluggedIn || !st.SurplusOnly {
						continue
					}
					if lpController.IsWakeKickActive(st.ID, now) {
						if wakeKickActiveIDs == nil {
							wakeKickActiveIDs = map[string]bool{}
						}
						wakeKickActiveIDs[st.ID] = true
					}
				}
			}
			// The curtail-side reserve is more permissive than the dispatch
			// reserve: it counts plugged-but-stopped EVs with SoC headroom so
			// PV isn't cut when a vehicle could resume charging.
			evReserveW, evCurtailHeadroomW := evSurplusReservesW(lpStatesSnapshot, readsOnlyCharger, wakeKickActiveIDs)
			// Keep the protected EVs' actual draw separate from aggregate EV
			// power. A regular loadpoint must stay coverable when another LP is
			// surplus-only.
			evSurplusOnlyChargingW := loadpoint.SurplusChargingW(lpStatesSnapshot)
			boostEVW, boostReserveSoC := activeBatteryBoostTotals(lpController, lpStatesSnapshot, tickNow)
			boostActive := lpController != nil && lpController.HasActiveBatteryBoost(lpStatesSnapshot, tickNow)
			var evFuseDemands []loadpoint.FuseDemand
			if lpController != nil {
				evFuseDemands = lpController.FuseDemands()
			}

			var fuseMaxW float64
			var targets []control.DispatchTarget
			var planMissingNow bool
			var mode control.Mode
			withCtrlLock(ctrlMu, func() {
				ctrl.EVSurplusOnlyReserveW = evReserveW
				ctrl.EVSurplusOnlyChargingW = evSurplusOnlyChargingW
				ctrl.EVCurtailHeadroomW = evCurtailHeadroomW
				ctrl.BatteryBoostEVChargingW = boostEVW
				ctrl.BatteryBoostReserveSoC = boostReserveSoC
				if mpcSvc != nil {
					ctrl.BackupReserveSoC = mpcSvc.BackupReserveFloorSoC()
					ctrl.SocBandFloorSoC = mpcSvc.SocBandFloorSoC(tickNow)
					ctrl.SocBandCeilingSoC = mpcSvc.SocBandCeilingSoC(tickNow)
				}
				ctrl.BatteryBoostActive = boostActive
				ctrl.SetEVCommanded(lpStatesSnapshot)
				ctrl.SetEVFuseDemands(evFuseDemands)
				fuseMaxW = ctrl.SiteFuseAmps * ctrl.SiteFuseVoltage * float64(ctrl.SiteFusePhases)
				targets = control.ComputeDispatch(tel, ctrl, capsSnap, fuseMaxW)
				planMissingNow = ctrl.Mode.IsPlannerMode() && ctrl.PlanStale
				mode = ctrl.Mode
			})

			// ---- Self-tune override: step one battery, hold its siblings at 0 ----
			// Only the controllable battery pool is commanded, and the step
			// still passes the fuse guard, fuse-saver and power/SoC clamps.
			finalTargets := targets
			selfTuneName, selfTuneCmd, selfTuneActive := selfTune.CurrentCommand()
			if selfTuneActive {
				withCtrlLock(ctrlMu, func() {
					finalTargets = control.SelfTuneDispatch(tel, ctrl, capsSnap, fuseMaxW, selfTuneName, selfTuneCmd)
				})
			}
			if troubleshootingMode {
				gridW, haveGrid := troubleshootingGridW(tel, siteMeterDriver)
				pvW := troubleshootingSumOnlineW(tel, telemetry.DerPV)
				batW := troubleshootingSumOnlineW(tel, telemetry.DerBattery)
				evW := tel.SumOnlineEVW()
				v2xW := tel.SumOnlineV2XW()
				live := tel.LiveMeasurementNow(siteMeterDriver, liveMeasurementOptions())
				attrs := []any{
					"mode", mode,
					"plan_stale", planMissingNow,
					"site_meter", siteMeterDriver,
					"grid_known", haveGrid,
					"grid_w", gridW,
					"pv_w", pvW,
					"bat_w", batW,
					"ev_w", evW,
					"v2x_w", v2xW,
					"load_valid", live.Valid,
					"load_quality", live.LoadQuality,
					"load_reason", live.LoadReason,
					"self_tune_active", selfTuneActive,
					"self_tune_driver", selfTuneName,
					"self_tune_command_w", selfTuneCmd,
					"targets", targets,
					"final_targets", finalTargets,
				}
				if live.Valid {
					attrs = append(attrs, "load_w", live.HouseholdW)
				} else {
					attrs = append(attrs, "load_reason", live.Reason)
				}
				slog.Info("troubleshooting: dispatch decision", attrs...)
			}

			// ---- Dispatch to drivers ----
			for _, t := range finalTargets {
				if observeOnlySnap[t.Driver] {
					continue
				}
				payload, _ := json.Marshal(map[string]any{"action": "battery", "power_w": t.TargetW})
				actuation.dispatchCommand(ctx, reg, "driver send", t.Driver, payload, driverCmdTimeout, tickNow)
			}

			// ---- PV curtailment dispatch ----
			// MPC's annotateCurtailment sets pv_limit_w on slots where
			// exporting more PV would lose money (negative spot, no
			// positive feed-in tariff). ComputePVCurtail picks the
			// drivers that opted in via supports_pv_curtail and emits
			// either a `curtail` command (limit > 0) or a one-shot
			// `curtail_disable` when a previously-curtailed driver
			// drops out of the active set.
			pendingPV := forecastCurtail.PendingDrivers(reg.Names())
			ctrlMu.Lock()
			for _, name := range pendingPV {
				if ctrl.LastCurtailedDrivers == nil {
					ctrl.LastCurtailedDrivers = make(map[string]bool)
				}
				ctrl.LastCurtailedDrivers[name] = true
			}
			curtailTargets := control.ComputePVCurtail(ctrl, tel)
			ctrlMu.Unlock()
			// The cap is a dispatch command and its outcome is counted; the
			// release is not. See pv_curtail_dispatch.go.
			dispatchPVCurtail(ctx, forecastCurtail, actuation, curtailTargets, driverCmdTimeout, tickNow)

			// ---- Solar-surplus feed dispatch ----
			// Per-tick hint to drivers whose operator armed a `solar_pv`
			// write path (NIBE Solar PV surplus feed, #537): the live
			// solar-attributable export, site-signed. Sent every tick —
			// repetition is what feeds the driver's dead-man switch; the
			// driver deadbands and rate-limits the actual device writes.
			// Runs only on freshness-allowed ticks (the stale path above
			// `continue`s), and a stale entry already walks every driver
			// to its default mode, which clears the device-side feed.
			ctrlMu.Lock()
			feedTargets := control.ComputeSolarFeed(ctrl, tel)
			ctrlMu.Unlock()
			for _, f := range feedTargets {
				if observeOnlySnap[f.Driver] {
					continue
				}
				payload, _ := json.Marshal(map[string]any{"action": "solar_pv", "power_w": f.PowerW})
				solarFeed.send(ctx, reg, f.Driver, payload, driverCmdTimeout)
			}

			// LP dispatch ran at the top of this tick — see the
			// "EV dispatch first" block above.

			// Missing-plan retry: plans are in-memory only, so after an
			// update/restart the first dispatch cycles can see nil/stale
			// planner state. That must not wait for the normal 15 min
			// interval; rebuild immediately, retrying briefly if prices /
			// forecasts / telemetry were not ready during startup.
			if missingPlanRetryDue(mpcSvc, planMissingNow, lastMissingPlanReplan, missingPlanReplanCooldown) {
				lastMissingPlanReplan = time.Now()
				go mpcSvc.ReplanWithReason(ctx, "missing_plan_retry")
				slog.Info("missing MPC plan → replan triggered")
			}

			// EV-stop edge replan trigger: when an LP's draw drops
			// from a clearly-charging value to ~0 while still plugged,
			// the current plan slot's allocation (e.g. "idle, the EV
			// takes the surplus") is stale — fire a replan so the DP
			// re-routes the freed PV. Unplug edges are NOT a trigger:
			// the plug-out itself toggles plugged_in→false which the
			// scheduled replan path picks up, and chaining a replan
			// there would race with the LP manager. Cooldown bounded
			// to one replan per evStopReplanCooldown so a hardware
			// flap doesn't storm the optimizer.
			if mpcSvc != nil {
				fired := false
				for _, lp := range lpMgr.States() {
					prev := evDrawPrev[lp.ID]
					curr := lp.CurrentPowerW
					if evStopNeedsReplan(lp, prev) &&
						time.Since(lastEVStopReplan) > evStopReplanCooldown && !fired {
						lastEVStopReplan = time.Now()
						fired = true
						go mpcSvc.ReplanWithReason(ctx, "loadpoint_ev_stopped")
						command, _ := tel.CommandEvidence(lp.DriverName, "ev")
						slog.Info("loadpoint EV stopped → MPC replan triggered",
							"lp", lp.ID, "prev_w", prev, "curr_w", curr,
							"commanded_known", lp.CommandedKnown, "commanded_w", lp.CommandedW,
							"commanded_reason", lp.CommandedReason, "command_result", command.Result,
							"command_at", command.At, "power_at_ms", lp.PowerUpdatedAtMs,
							"power_unavailable", lp.PowerUnavailable)
					}
					evDrawPrev[lp.ID] = curr
					if reason := declineReplanReason(lp, declinedPrev[lp.ID]); reason != "" {
						mpcSvc.RequestReplan(reason)
					}
					declinedPrev[lp.ID] = lp.PluggedIn && lp.ChargingDeclined
				}
			}

			// A car whose plan cannot make its goal: the loadpoint manager
			// tells the household once per plug-in, from a plan that is
			// neither being remade nor out of date.
			if mpcSvc != nil {
				if snap := mpcSvc.PlanSnapshot(); snap.Plan != nil && !snap.Pending && !snap.Outdated {
					lpMgr.ObservePlanShortfall(snap.Plan.LoadpointShortfallWh, tickNow)
				}
			}

			// ---- Persist the tick: history snapshot + flushed metrics ----
			// One transaction for both — separate commits doubled the WAL
			// commit rate for no isolation benefit (SD-card wear).
			sampleCount, err := persistTelemetryTick(st, tel, snapshotTickPersistControl(ctrl, ctrlMu), nowMs, watchdogTimeout, energyIdentity, forecastSettings.Snapshot())
			if err != nil {
				slog.Warn("tick persistence failed", "samples", sampleCount, "err", err)
			}

			// ---- Periodic battery-model persistence (every 12 cycles ≈ 60s) ----
			saveCount++
			if saveCount%12 == 0 {
				modelsMu.Lock()
				for name, m := range models {
					if data, err := json.Marshal(m); err == nil {
						key := name
						if id, ok := batteryIdentity(name); ok {
							key = id
						}
						if err := modelWrites.SaveConfig(key, string(data)); err != nil && !errors.Is(err, state.ErrWritePending) {
							slog.Warn("failed to persist battery model", "battery", name, "err", err)
						}
					}
				}
				modelsMu.Unlock()
			}
			tickDone()
		}
	}
}

func inventoryRepositoryArtifacts(manager *driverrepo.Manager) []driverinventory.RepositoryArtifact {
	if manager == nil {
		return nil
	}
	active := manager.Status().Active
	out := make([]driverinventory.RepositoryArtifact, 0, len(active))
	for _, installed := range active {
		out = append(out, driverinventory.RepositoryArtifact{
			LogicalPath:   installed.LogicalPath,
			InstalledPath: installed.InstalledPath,
			DriverID:      installed.DriverID,
			Version:       installed.Version,
			SHA256:        installed.SHA256,
			RepositoryID:  installed.RepoID,
		})
	}
	return out
}

// snapshotLoop writes a recovery snapshot of state.db daily and once on
// shutdown. The snapshot is the restore source if state.db corrupts (see
// state.openChecked). cache.db needs none — it's re-fetchable. Daily (not
// hourly) keeps SD-card write-wear low while bounding worst-case loss of
// precious data to one day.
func snapshotLoop(ctx context.Context, st *state.Store) {
	// Initial snapshot shortly after boot so a fresh install gets one fast.
	first := time.NewTimer(2 * time.Minute)
	defer first.Stop()
	tick := time.NewTicker(24 * time.Hour)
	defer tick.Stop()
	doSnap := func() {
		if err := st.SnapshotState(); err != nil {
			slog.Warn("state snapshot failed", "err", err)
		} else {
			slog.Info("state snapshot written")
		}
	}
	for {
		select {
		case <-ctx.Done():
			doSnap() // best-effort on graceful shutdown
			return
		case <-first.C:
			doSnap()
		case <-tick.C:
			doSnap()
		}
	}
}

// rolloffLoop applies history and diagnostic retention inside SQLite hourly
// and warns when the data disk runs low.
func rolloffLoop(ctx context.Context, st *state.Store, coldDir string, dataMaintenanceMu *sync.Mutex) {
	tick := time.NewTicker(1 * time.Hour)
	defer tick.Stop()
	var lastDiskWarn time.Time
	run := func() {
		if dataMaintenanceMu != nil {
			dataMaintenanceMu.Lock()
			defer dataMaintenanceMu.Unlock()
		}
		if err := st.MaintainPlainHistory(ctx, time.Now()); err != nil {
			slog.Warn("history maintenance incomplete", "err", err)
		}
		tick.Reset(time.Hour)
		st.CheckpointWAL()

		// Disk watch: an SD card that fills up takes SQLite down with it.
		// Warn loudly (log + event feed) at most once per day.
		if avail, err := state.DiskAvail(coldDir); err == nil {
			const lowWater = 500 << 20 // 500 MB
			if avail < lowWater && time.Since(lastDiskWarn) > 24*time.Hour {
				lastDiskWarn = time.Now()
				slog.Error("disk space low — database writes are at risk",
					"avail_mb", avail>>20)
				if err := st.RecordEvent(fmt.Sprintf(
					"disk space low: %d MB available; review storage health and move verified backups to another disk", avail>>20)); err != nil {
					slog.Warn("record disk-low event failed", "err", err)
				}
			}
		}
	}
	// Run once at startup so a fresh boot catches any backlog.
	run()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			run()
		}
	}
}

// seedImportHour gives the import ceiling the clock hour's import that
// state.db recorded before this start, so a restart keeps it.
// useHouseholdClock runs Core on the site's stored zone, or the host's when
// none is stored.
func useHouseholdClock(stored string) {
	if err := localzone.Use(stored); err != nil {
		slog.Error("site.time_zone does not load; the box keeps the host's zone", "err", err)
	}
	slog.Info("household clock", "zone", localzone.Name(), "stored", localzone.Stored() != "")
}

func seedImportHour(st *state.Store, ctrl *control.State, now time.Time) {
	start := control.ImportHourStart(now)
	wh, covered, err := st.ImportWhIntervals(context.Background(), [][2]int64{{start.UnixMilli(), now.UnixMilli()}})
	if err != nil || len(wh) != 1 || len(covered) != 1 {
		slog.Warn("import ceiling: the hour's recorded import is unavailable; it counts at the ceiling", "err", err)
		return
	}
	ctrl.SeedHourImport(now, wh[0], time.Duration(covered[0])*time.Millisecond)
}

func flushHistoryOnStop(st *state.Store) {
	if err := st.StopHistory(); err != nil {
		slog.Warn("history flush on shutdown", "err", err)
	}
}

// registerOCPPDevice writes one charge point's row in the device registry.
//
// A charger is not in the driver registry — it dialled us, so there is no
// driver, no endpoint we chose and no HostEnv identity to read. What it does
// have is a BootNotification, and vendor+serial out of that is a
// hardware-stable key exactly like a driver's. The name it dialled with is
// not: an installer typed it and the charger's own web page can change it, so
// it is recorded as the endpoint and only becomes the key when the charger
// reports no serial at all.
func registerOCPPDevice(st *state.Store, ident ocpp.ChargerIdentity) {
	if st == nil || ident.ID == "" {
		return
	}
	dev := state.Device{
		DriverName: ident.ID,
		Make:       ident.Vendor,
		Serial:     ident.Serial,
		Endpoint:   "ocpp://" + ident.ID,
	}
	id, err := st.RegisterDevice(dev)
	if err != nil {
		slog.Warn("ocpp: could not register charger as a device",
			"charger", ident.ID, "err", err)
		return
	}
	slog.Info("ocpp: charger registered as a device",
		"charger", ident.ID, "device_id", id,
		"vendor", ident.Vendor, "model", ident.Model, "serial", ident.Serial)
}

// registerOCPPDevices catches up every adopted charger that has already
// booted. Adoption usually happens long after a BootNotification — an
// operator sees a pending charger in the UI and binds it to a loadpoint — and
// the charger will not boot again just because we changed our mind about it.
func registerOCPPDevices(st *state.Store, srv *ocpp.Server) {
	if st == nil || srv == nil {
		return
	}
	for _, ident := range srv.Handler().Identities() {
		registerOCPPDevice(st, ident)
	}
}

// registerAllDevices snapshots the identity HostEnv has gathered for each
// running driver and upserts a row in the devices table. Idempotent.
// Called periodically because some drivers (notably MQTT) only learn their
// serial after the first message from the device.
func registerAllDevices(st *state.Store, reg *drivers.Registry) {
	for _, name := range reg.Names() {
		env := reg.Env(name)
		if env == nil {
			continue
		}
		make, sn, mac, ep := env.FullIdentity()
		dev := state.Device{
			DriverName: name,
			Make:       make,
			Serial:     sn,
			MAC:        mac,
			Endpoint:   ep,
		}
		if id, err := st.RegisterDevice(dev); err == nil && id != "" {
			slog.Debug("device registered", "name", name, "device_id", id, "make", make, "sn", sn, "mac", mac)
		}
	}
}

func runningDeviceID(reg *drivers.Registry, name string) (string, bool) {
	if reg == nil || name == "" {
		return "", false
	}
	env := reg.Env(name)
	if env == nil {
		return "", false
	}
	makeName, serial, mac, endpoint := env.FullIdentity()
	id := state.ResolveDeviceID(makeName, serial, mac, endpoint)
	return id, id != ""
}

func clearBatteryManualHoldForDispatchBlock(ctrl *control.State, ctrlMu *sync.Mutex) {
	if ctrl == nil || ctrlMu == nil {
		return
	}
	ctrlMu.Lock()
	ctrl.ClearBatteryManualHold()
	ctrlMu.Unlock()
}

const driverDefaultTimeout = 2 * time.Second

func sendDriverDefault(ctx context.Context, srv *api.Server, name, reason string, observeOnly map[string]bool) {
	if observeOnly[name] {
		return
	}
	cmdCtx, cancel := context.WithTimeout(ctx, driverDefaultTimeout)
	defer cancel()
	err := srv.SendDriverDefault(cmdCtx, name)
	if err != nil {
		slog.Warn("driver default command failed",
			"name", name, "reason", reason, "timeout", driverDefaultTimeout, "err", err)
	}
}

// driverCapacitiesFrom builds the driver-name → battery-capacity map
// the MPC sums into Params.CapacityWh and the control layer uses for
// fuse-guard / peak-shave sizing.
//
// When controllableOnly is true, drivers with observe_only or
// battery_telemetry_only are omitted — they still emit battery telemetry
// for the UI and site-balance math but must not receive dispatch
// commands or land in the planner pool.
//
// Critically: drivers that are referenced by a loadpoint entry are
// EV chargers, not home batteries — their `battery_capacity_wh`
// represents VEHICLE capacity and must NOT land in the MPC battery
// pool (doing so inflates SoC %, terminal-value credit, and the
// discharge-headroom DP arithmetic). Found live on Fredrik's Pi: his
// Easee entry had battery_capacity_wh=75000, which combined with
// Ferroamp (15.2 kWh) + Sungrow (9.6 kWh) gave a fantasy 99.8 kWh
// battery pool.
//
// Filtering here rather than at config-parse time means the vehicle
// capacity is still available for EV-side logic (loadpoint manager)
// without a schema migration.
func driverCapacitiesFrom(drvList []config.Driver, loadpoints []config.Loadpoint, catalog []drivers.CatalogEntry, controllableOnly bool) map[string]float64 {
	evDrivers := make(map[string]struct{}, len(loadpoints))
	for _, lp := range loadpoints {
		// Only treat a loadpoint row as authoritative when it's
		// valid enough for loadpoint.Manager to actually load it.
		// An entry with an empty id is rejected by the manager (see
		// loadpoint.Manager.Load) — accepting it here would silently
		// drop a real battery from the MPC pool on nothing but
		// config noise.
		if lp.ID == "" || lp.DriverName == "" {
			continue
		}
		evDrivers[lp.DriverName] = struct{}{}
	}
	out := make(map[string]float64, len(drvList))
	for _, d := range drvList {
		if d.BatteryCapacityWh <= 0 {
			continue
		}
		if controllableOnly && d.ObserveOnly {
			continue
		}
		if controllableOnly && (d.BatteryTelemetryOnly || drivers.IsReadOnlyDriver(catalog, d.Lua)) {
			// A telemetry gateway must never enter MPC/dispatch even if an old
			// or hand-written config also carries a battery capacity.
			continue
		}
		if _, isEV := evDrivers[d.Name]; isEV {
			// Don't count EV vehicle capacity as battery capacity.
			// (Value remains in cfg.Drivers for any driver-side use.)
			continue
		}
		// Fallback detection for operators who haven't migrated to a
		// `loadpoints:` config block: ask the catalog whether the
		// driver self-declares an EV or vehicle capability. Source of
		// truth is the Lua DRIVER table; Go matches on what the
		// driver says it is, not what its filename happens to look
		// like.
		if drivers.IsEVOrVehicleDriver(catalog, d.Lua) {
			continue
		}
		out[d.Name] = d.BatteryCapacityWh
	}
	return out
}

// batteryBoostReserveFloor is the charge level a battery boost must not take
// the battery below: the lease's own floor, raised to the battery's on-grid
// minimum. That minimum is the inverter's own when its driver reports one,
// else the config's (socfloor.OnGrid). With neither, only the lease's floor
// applies, as before the inverter's level was read.
func batteryBoostReserveFloor(leaseMin float64, device, batteryCfg, plannerMin *float64) float64 {
	if on := socfloor.OnGrid(device, batteryCfg, plannerMin); on.Known() && on.Fract > leaseMin {
		return on.Fract
	}
	return leaseMin
}

// driverLimitsFrom gives dispatch the same per-driver power limits and charge
// ceilings as the planner. Each battery's soc_max overrides the planner's.
// The SoC floor is the higher of the battery's and the running planner's
// soc_min, with the planner's 10 % default.
// A planner floor the owner chose holds under Core's own 5 % too.
func driverLimitsFrom(drivers []config.Driver, batteries map[string]config.Battery, planner *config.Planner) map[string]control.PowerLimits {
	ceiling := 1.0
	if planner != nil && planner.SoCMax > 0 {
		ceiling = planner.SoCMax
	}
	floor, floorChosen := 0.0, false
	if planner != nil && planner.Enabled {
		floor, floorChosen = planner.SoCFloor()
	}
	out := map[string]control.PowerLimits{}
	for _, d := range drivers {
		if !d.ObserveOnly {
			limits := batteryPowerLimits(d, batteries[d.Name])
			limits.SoCMax = ceiling
			if b := batteries[d.Name]; b.SoCMax != nil {
				limits.SoCMax = *b.SoCMax
				limits.SoCMaxSet = true
			}
			limits.SoCMin, limits.SoCMinSet = floor, floorChosen
			if b := batteries[d.Name]; b.SoCMin != nil && *b.SoCMin > floor {
				limits.SoCMin = *b.SoCMin
			}
			out[d.Name] = limits
		}
	}
	return out
}

// inverterGroupsFrom builds the driver-name → inverter-group map used by
// control.State for DC-local charge routing (see issue #143). Only
// drivers that set an explicit `inverter_group` make the map; untagged
// drivers inherit today's capacity-proportional behaviour.
//
// A PV-only driver and a battery driver on the same physical inverter
// should both set the same group (e.g. both `inverter_group: ferroamp`)
// so distributeProportional can link PV output to the co-located
// battery's charge target. Config-reload calls this again and swaps the
// map atomically in the control state.
func inverterGroupsFrom(drivers []config.Driver) map[string]string {
	out := map[string]string{}
	for _, d := range drivers {
		if d.InverterGroup == "" {
			continue
		}
		out[d.Name] = d.InverterGroup
	}
	return out
}

// supportsPVCurtailFrom builds the per-driver opt-in map used by
// ComputePVCurtail. Operators set `supports_pv_curtail: true` on
// each driver whose lua handles the `curtail` / `curtail_disable`
// actions (sungrow, ferroamp, deye, huawei, solis ship with it).
// Drivers not in the map are silently skipped by the curtail
// dispatcher — no risk of an EV charger receiving a curtail payload.
func supportsPVCurtailFrom(drivers []config.Driver) map[string]bool {
	out := map[string]bool{}
	for _, d := range drivers {
		if d.SupportsPVCurtail {
			out[d.Name] = true
		}
	}
	return out
}

// warnIfEVHasBatteryCapacity surfaces operator mis-config where an EV
// driver's YAML entry still carries battery_capacity_wh. The value is
// now ignored for MPC battery-pool purposes, but we log at WARN so the
// operator moves it to the loadpoint's vehicle_capacity_wh (where it
// serves the DP's EV SoC inference) rather than leaving it as a
// silent no-op.
//
// catalog is the parsed driver catalog (Lua DRIVER tables); the
// detection consults it for self-declared "ev" / "vehicle" capability
// rather than sniffing filenames or vendor names.
func warnIfEVHasBatteryCapacity(drvList []config.Driver, loadpoints []config.Loadpoint, catalog []drivers.CatalogEntry) {
	evDrivers := make(map[string]struct{}, len(loadpoints))
	for _, lp := range loadpoints {
		if lp.ID == "" || lp.DriverName == "" {
			continue
		}
		evDrivers[lp.DriverName] = struct{}{}
	}
	for _, d := range drvList {
		if d.BatteryCapacityWh <= 0 {
			continue
		}
		_, isEVByLoadpoint := evDrivers[d.Name]
		isEVByCatalog := drivers.IsEVOrVehicleDriver(catalog, d.Lua)
		if !isEVByLoadpoint && !isEVByCatalog {
			continue
		}
		reason := "driver is referenced by a loadpoint"
		if !isEVByLoadpoint && isEVByCatalog {
			reason = "driver self-declares ev/vehicle capability in its Lua DRIVER table"
		}
		slog.Warn(reason+" — battery_capacity_wh is being ignored for MPC "+
			"battery-pool sizing. Move the value to "+
			"loadpoints[].vehicle_capacity_wh to keep EV SoC inference "+
			"working.",
			"driver", d.Name,
			"lua", d.Lua,
			"battery_capacity_wh", d.BatteryCapacityWh)
	}
}

// activeBatteryBoostTotals keeps the core dispatch tick safe when the optional
// planner is disabled. The loadpoint controller currently shares the planner's
// lifecycle, so no controller means there can be no active boost permission.
func activeBatteryBoostTotals(controller *loadpoint.Controller, states []loadpoint.State, now time.Time) (float64, float64) {
	if controller == nil {
		return 0, 0
	}
	return controller.ActiveBatteryBoostTotals(states, now)
}

// buildLoadpointConfigs adapts YAML-facing config.Loadpoint entries
// into the internal loadpoint.Config shape. Shared between initial
// boot and config saves so the two paths cannot drift. fixed is the drivers
// that only start and stop (config.FixedChargers).
func buildLoadpointConfigs(src []config.Loadpoint, fixed map[string]config.FixedCharger) []loadpoint.Config {
	out := make([]loadpoint.Config, 0, len(src))
	for _, lp := range src {
		var ownBalancing bool
		var fuseStartW float64
		if f, ok := fixed[lp.DriverName]; ok {
			ownBalancing, fuseStartW = f.OwnBalancing, f.FuseStartW(lp)
		}
		out = append(out, loadpoint.Config{
			ID:                lp.ID,
			DriverName:        lp.DriverName,
			MinChargeW:        lp.MinChargeW,
			MaxChargeW:        lp.MaxChargeW,
			AllowedStepsW:     lp.AllowedStepsW,
			VehicleCapacityWh: lp.VehicleCapacityWh,
			PluginSoC:         lp.PluginSoC,
			PhaseMode:         lp.PhaseMode,
			PhaseSplitW:       lp.PhaseSplitW,
			MinPhaseHoldS:     lp.MinPhaseHoldS,
			SurplusOnly:       lp.SurplusOnly,
			Car:               lp.Car,
			OwnBalancing:      ownBalancing,
			FuseStartW:        fuseStartW,
		})
	}
	return out
}

func mpcBatteryFleetFromConfig(cfg *config.Config, capacities map[string]float64) []mpc.BatteryFleetMember {
	fleet := make([]mpc.BatteryFleetMember, 0, len(capacities))
	for _, d := range cfg.Drivers {
		cap := capacities[d.Name]
		if cap <= 0 {
			continue
		}
		limits := batteryPowerLimits(d, cfg.Batteries[d.Name])
		fleet = append(fleet, mpc.BatteryFleetMember{
			Driver:        d.Name,
			CapacityWh:    cap,
			MaxChargeW:    limits.MaxChargeW,
			MaxDischargeW: limits.MaxDischargeW,
		})
	}
	return fleet
}

// aggregateBatteryLimits sums capacity + max charge/discharge across
// battery drivers the MPC should plan for, applying fuse-capacity
// clamps. Returned values are what buildMPC used to compute inline at
// startup — hoisted into a helper so the config-reload path can call
// it and push the new totals into an already-running mpc.Service.
func aggregateBatteryLimits(cfg *config.Config, capacities map[string]float64) (totalCap, maxChg, maxDis float64) {
	return aggregateBatteryFleetLimits(cfg, mpcBatteryFleetFromConfig(cfg, capacities))
}

func aggregateBatteryFleetLimits(cfg *config.Config, fleet []mpc.BatteryFleetMember) (totalCap, maxChg, maxDis float64) {
	for _, b := range fleet {
		totalCap += b.CapacityWh
		maxChg += b.MaxChargeW
		maxDis += b.MaxDischargeW
	}
	// Clamp aggregate charge/discharge to the grid fuse capacity. The
	// control loop's fuse guard enforces this per-tick anyway, but a
	// planner that schedules 45 kW of charge through a 16 A fuse (11 kW)
	// produces SoC projections that can never be realised — the optimiser
	// "charges" to 100% in the plan while the battery barely budges in
	// reality, and every downstream decision (when to discharge, when to
	// idle, what the total cost looks like) is based on that fantasy.
	// Cheaper to keep the plan feasible up-front.
	if fuseMaxW := cfg.Fuse.MaxPowerW(); fuseMaxW > 0 {
		if maxChg > fuseMaxW {
			slog.Info("mpc: clamping MaxChargeW to fuse capacity",
				"requested_w", maxChg, "fuse_w", fuseMaxW)
			maxChg = fuseMaxW
		}
		if maxDis > fuseMaxW {
			slog.Info("mpc: clamping MaxDischargeW to fuse capacity",
				"requested_w", maxDis, "fuse_w", fuseMaxW)
			maxDis = fuseMaxW
		}
	}
	return totalCap, maxChg, maxDis
}

// buildMPC constructs a planner from config. Returns nil if disabled,
// or if prices aren't configured. Energyplan also supports sites without storage.
// The skip reason is the same vocabulary /api/mpc/diagnose exposes.
func buildMPC(cfg *config.Config, st *state.Store, tel *telemetry.Store, capacities map[string]float64) *mpc.Service {
	plannerOn := cfg.Planner != nil && cfg.Planner.Enabled
	priceProvider := ""
	if cfg.Price != nil {
		priceProvider = cfg.Price.Provider
	}
	fleet := mpcBatteryFleetFromConfig(cfg, capacities)
	totalCap, maxChg, maxDis := aggregateBatteryFleetLimits(cfg, fleet)
	engine := plannerEngine(cfg.Planner, Version)
	switch mpc.UnavailableReason(plannerOn, priceProvider, totalCap, engine == config.PlannerEngineEnergyplan) {
	case mpc.ReasonPlannerDisabled:
		return nil
	case mpc.ReasonNoPriceProvider:
		slog.Warn("mpc requires price provider — skipping")
		return nil
	case mpc.ReasonNoBatteryCapacity:
		slog.Warn("mpc: no battery capacity — skipping")
		return nil
	}
	pl := cfg.Planner
	zone := "SE3"
	if cfg.Price != nil && cfg.Price.Zone != "" {
		zone = cfg.Price.Zone
	}
	mode := mpc.Mode(pl.Mode)
	if mode == "" {
		mode = mpc.ModeSelfConsumption
	}
	socMin, _ := pl.SoCFloor()
	socMax := pl.SoCMax
	if socMax <= 0 || socMax > 1 {
		socMax = 0.95
	}
	if pl.SoCSafetyFloorPct != 0 || pl.SafetyFloorPenaltyOreKwhHour != 0 {
		slog.Warn("config: soc_safety_floor_pct / safety_floor_penalty_ore_kwh_hour are deprecated and ignored — forecast-risk reserve is now handled by pv_forecast_safety_k (downside-PV planning)")
	}
	pvBonus := pl.PVChargeBonusOreKwh
	if pvBonus < 0 {
		pvBonus = 0
	}
	chgEff := pl.ChargeEfficiency
	if chgEff <= 0 {
		chgEff = 0.95
	}
	disEff := pl.DischargeEfficiency
	if disEff <= 0 {
		disEff = 0.95
	}
	params := mpc.Params{
		Mode:                mode,
		SoCLevels:           201,
		CapacityWh:          totalCap,
		SoCMin:              socMin,
		SoCMax:              socMax,
		PVChargeBonusOreKwh: pvBonus,
		InitialSoC:          0.50,
		// Coarse action grids lose borderline-PV slots: at 21 levels
		// (900 W step on a ±9 kW range) or 41 (450 W), the smallest
		// legal charge action on a 273 W net surplus overshoots
		// ModeSelfConsumption's no-battery-export rule (gridW ends up
		// positive past tolerance) and the DP falls back to idle and
		// exports the surplus. 81 levels (225 W) was the first grid
		// that could land inside that slot; it is still the floor
		// pinned by self_consumption_horizon_test.go.
		//
		// Discretization is now the last measured gap to the external
		// MILP (−72 öre per 48 h plan, terminal-corrected, on the
		// 12-snapshot replay bench), so the grid is sized to the solve
		// budget rather than to one slot. DP complexity is
		// O(N×S×A×EL×EA): 193 slots × 201 SoC × 401 actions ≈ 15.6M
		// evaluations, ~100 ms-scale on a Pi 5 — the same bench
		// measured 3–6 ms at 41×81 — well inside the seconds budget.
		// An active EV loadpoint multiplies this grid, so service.go
		// derates it to 101×201 for those replans; see
		// derateResolutionForLoadpoint.
		ActionLevels:        401,
		MaxChargeW:          maxChg,
		MaxDischargeW:       maxDis,
		ChargeEfficiency:    chgEff,
		DischargeEfficiency: disEff,
		ExportOrePerKWh:     pl.ExportOrePerKWh,
	}
	if totalCap == 0 {
		params.InitialSoC = 0
	}
	svc := mpc.New(st, tel, zone, params)
	svc.UpdateBatteryFleet(fleet, totalCap, maxChg, maxDis)
	// The owner's backup reserve is a durable goal: it holds from the first
	// plan after a restart.
	if st != nil {
		svc.SetBackupReserve(api.LoadBackupReserve(st.LoadConfig))
		svc.SetSocBands(api.LoadSocBands(st.LoadConfig, time.Now()))
	}
	// Release defaults select the beta worker. An explicit engine wins;
	// Core DP remains available as an explicit choice and as fallback.
	if engine == config.PlannerEngineEnergyplan {
		binary := resolveEnergyplanBinary()
		ext, err := mpc.NewEnergyplanOptimizer(binary)
		if err != nil {
			slog.Error("mpc: configure Energyplan failed", "err", err)
		} else {
			svc.Optimizer = ext
			slog.Info("mpc: Energyplan primary with Core DP shadow and fallback", "binary", binary)
		}
	} else {
		slog.Info("mpc: Core DP planner")
	}
	applyPlannerScalars(svc, pl)
	return svc
}

// applyPlannerScalars pushes SoC window, efficiency, export value, base
// load, horizon and replan interval into a running planner. Engine and
// optimizer path stay a restart; these fields are read on the next replan.
func applyPlannerScalars(svc *mpc.Service, pl *config.Planner) {
	if svc == nil || pl == nil {
		return
	}
	socMin, _ := pl.SoCFloor()
	socMax := pl.SoCMax
	if socMax <= 0 || socMax > 1 {
		socMax = 0.95
	}
	chgEff := pl.ChargeEfficiency
	if chgEff <= 0 {
		chgEff = 0.95
	}
	disEff := pl.DischargeEfficiency
	if disEff <= 0 {
		disEff = 0.95
	}
	pvBonus := pl.PVChargeBonusOreKwh
	if pvBonus < 0 {
		pvBonus = 0
	}
	horizon := 48 * time.Hour
	if pl.HorizonHours > 0 {
		horizon = time.Duration(pl.HorizonHours) * time.Hour
	}
	interval := 15 * time.Minute
	if pl.IntervalMin > 0 {
		interval = time.Duration(pl.IntervalMin) * time.Minute
	}
	svc.UpdatePlannerScalars(mpc.Params{
		SoCMin:                   socMin,
		SoCMax:                   socMax,
		ChargeEfficiency:         chgEff,
		DischargeEfficiency:      disEff,
		PVChargeBonusOreKwh:      pvBonus,
		ExportOrePerKWh:          pl.ExportOrePerKWh,
		MinArbitrageSpreadOreKwh: pl.MinArbitrageSpreadOreKwh,
		BatteryWearOreKwh:        pl.BatteryWearOreKwh,
	}, pl.BaseLoadW, horizon, interval)
}

// A box often starts before its network is up. Waiting a whole interval after
// a failed refresh would hide new drivers in the signed channel for a day.
const (
	driverRepositoryFirstRetry = time.Minute
	driverRepositoryMaxRetry   = time.Hour
)

func driverRepositoryRefreshLoop(ctx context.Context, repository *driverrepo.Manager, intervalHours int) {
	if intervalHours <= 0 {
		intervalHours = 24
	}
	runDriverRepositoryRefresh(ctx, func(ctx context.Context) error {
		refreshCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return repository.Refresh(refreshCtx, "")
	}, time.Duration(intervalHours)*time.Hour, driverRepositoryFirstRetry, driverRepositoryMaxRetry)
}

// runDriverRepositoryRefresh refreshes now and then every interval. After a
// failure it tries again after firstRetry, doubling the wait up to maxRetry,
// and never waits longer than interval. A success returns to the interval.
func runDriverRepositoryRefresh(ctx context.Context, refresh func(context.Context) error, interval, firstRetry, maxRetry time.Duration) {
	retry := firstRetry
	for {
		next := interval
		if err := refresh(ctx); err != nil {
			next = min(retry, maxRetry, interval)
			retry = min(retry*2, maxRetry)
			slog.Warn("driver repository refresh failed; keeping last-good cache", "err", err, "retry_in", next)
		} else {
			retry = firstRetry
		}
		timer := time.NewTimer(next)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// Only a missing seed starts setup. A missing SQLite authority is a recovery
// error and must never offer a new household configuration over existing data.
func isConfigMissing(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

// tickPersistControl is what tick persistence reads from control.State,
// copied under ctrlMu. A config reload rewrites SiteMeterDriver from an HTTP
// goroutine, so persistence must never read ctrl directly.
type tickPersistControl struct {
	SiteMeterDriver string
	LastTargets     []control.DispatchTarget
}

func snapshotTickPersistControl(ctrl *control.State, ctrlMu *sync.Mutex) tickPersistControl {
	ctrlMu.Lock()
	defer ctrlMu.Unlock()
	return tickPersistControl{
		SiteMeterDriver: ctrl.SiteMeterDriver,
		LastTargets:     append([]control.DispatchTarget(nil), ctrl.LastTargets...),
	}
}

func persistTelemetryTick(st *state.Store, tel *telemetry.Store, ctrl tickPersistControl, nowMs int64, historyMaxAge time.Duration, identity energyIdentityLookup, site ...forecastSite) (int, error) {
	var options telemetry.ForecastOptions
	var sun historySun
	if len(site) > 0 {
		options, sun = site[0].HistoryOptions, site[0].HistorySun
	}
	hp, historyAvailable := buildHistoryPoint(tel, ctrl, nowMs, historyMaxAge, options)
	dark := darkPV(hp.Sources, sun)
	optionalPVUnread(hp.Sources, tel, options.OptionalFlows, sun)
	if hp.Sources != nil {
		// Live Load is not an energy observation. The source interval writer
		// owns historical Load; the chart placeholder stays explicitly unknown.
		hp.LoadW = 0
		hp.Missing |= state.MissingLoad
		var detail map[string]any
		if json.Unmarshal([]byte(hp.JSON), &detail) == nil {
			detail["load_house_w"] = nil
			detail["forecast_measurement_quality"] = "source_interval_pending"
			if raw, err := json.Marshal(detail); err == nil {
				hp.JSON = string(raw)
			}
		}
	}
	samples := tel.FlushSamples()
	stSamples := make([]state.Sample, len(samples))
	for i, sm := range samples {
		stSamples[i] = state.Sample{
			Driver: sm.Driver, Metric: sm.Metric, TsMs: sm.TsMs,
			Value: sm.Value, Unit: sm.Unit,
		}
	}
	// Display load: the live balance exactly as clients show it. A record of
	// what was on screen, never a training label; models read the household
	// energy intervals the source writer closes (HouseholdIntervals).
	if display, ok := displayLoadSample(tel, ctrl.SiteMeterDriver, nowMs, options, sun); ok {
		stSamples = append(stSamples, display)
	}
	energyObservations := buildEnergyObservations(st, tel, ctrl, hp, identity)
	if hp.Sources != nil {
		hp.Sources.Topology += historyDevices(st, tel, identity, energyObservations, dark)
	}
	filtered := energyObservations[:0]
	for _, observation := range energyObservations {
		if (!historyAvailable || hp.Sources != nil || hp.Missing&state.MissingLoad != 0) && observation.AssetKind == state.AssetObservedConsumer {
			continue
		}
		if observation.AssetKind != state.AssetObservedConsumer {
			h := tel.DriverHealth(observation.Label)
			maxAge := historyMaxAge
			if h == nil || h.Status == telemetry.StatusOffline {
				continue
			}
			if h.WatchdogTimeoutOverride > 0 {
				maxAge = h.WatchdogTimeoutOverride
			}
			if maxAge > 0 && time.UnixMilli(nowMs).Sub(time.UnixMilli(observation.AtMs)) > maxAge {
				continue
			}
		}
		filtered = append(filtered, observation)
	}
	energyObservations = filtered
	var historyPoint *state.HistoryPoint
	if historyAvailable {
		historyPoint = &hp
	}
	return len(samples), st.EnqueueTelemetryTick(historyPoint, stSamples, energyObservations)
}

func buildHistoryPoint(tel *telemetry.Store, ctrl tickPersistControl, nowMs int64, historyMaxAge time.Duration, options ...telemetry.ForecastOptions) (state.HistoryPoint, bool) {
	if tel == nil {
		return state.HistoryPoint{TsMs: nowMs}, false
	}
	opts := telemetry.ForecastOptions{MaxAge: historyMaxAge}
	if len(options) > 0 {
		opts = options[0]
		opts.MaxAge = historyMaxAge
	}
	opts.UseWatchdogTimeout = true
	balance := tel.ForecastMeasurementNow(ctrl.SiteMeterDriver, opts)
	p := state.HistoryPoint{TsMs: nowMs, GridW: balance.GridW, PVW: balance.PVW, BatW: balance.BatteryW, LoadW: balance.HouseholdW}
	for kind, flag := range map[telemetry.DerType]state.HistoryMissing{telemetry.DerMeter: state.MissingGrid, telemetry.DerPV: state.MissingPV, telemetry.DerBattery: state.MissingBattery, telemetry.DerEV: state.MissingEV, telemetry.DerV2X: state.MissingV2X} {
		if !balance.Known[kind] {
			p.Missing |= flag
		}
	}
	if opts.PVInvalidReason != "" {
		p.Missing |= state.MissingPV
	}
	if !balance.Valid {
		p.Missing |= state.MissingLoad
	}
	if balance.Reason == "invalid_balance" || strings.HasPrefix(balance.Reason, "duplicate_") || strings.HasPrefix(balance.Reason, "invalid_sign:") || balance.Reason == "time_skew" {
		p.Missing |= state.BalanceMismatch
	}
	perDriver := map[string]map[string]any{}
	var socSum float64
	var batteries, socCount int
	var hasPower bool
	for _, source := range balance.Sources {
		hasPower = hasPower || source.PowerW != nil
		name := source.Flow.Driver
		if name == "" {
			continue
		}
		row := perDriver[name]
		if row == nil {
			row = map[string]any{}
			perDriver[name] = row
		}
		field := map[telemetry.DerType]string{telemetry.DerMeter: "meter_w", telemetry.DerPV: "pv_w", telemetry.DerBattery: "bat_w", telemetry.DerEV: "ev_w", telemetry.DerV2X: "v2x_w"}[source.Flow.DerType]
		if field != "" {
			row[field] = source.PowerW
		}
		if source.Flow.DerType == telemetry.DerBattery {
			batteries++
			row["soc"] = source.SoC
			if source.SoC != nil {
				socSum += *source.SoC
				socCount++
			}
		}
		if source.Flow.DerType == telemetry.DerV2X {
			row["v2x_vehicle_soc"] = source.SoC
		}
	}
	if socCount > 0 && socCount == batteries {
		p.BatSoC = socSum / float64(socCount)
	} else {
		p.Missing |= state.MissingSoC
	}
	// Numeric storage remains finite. The durable mask, never these placeholders,
	// decides whether a chart or energy total is known.
	p.ClearMissingValues()
	targets := map[string]float64{}
	for _, t := range ctrl.LastTargets {
		targets[t.Driver] = t.TargetW
	}
	quality := "incomplete_measurement"
	if balance.Valid {
		quality = "complete_instantaneous_balance_v1"
	}
	blob, _ := json.Marshal(map[string]any{"drivers": perDriver, "targets": targets, "ev_w": p.Missing.Value(state.MissingEV, balance.EVW), "v2x_w": p.Missing.Value(state.MissingV2X, balance.V2XW), "load_house_w": p.LoadW, "forecast_measurement_quality": quality, "history_reason": balance.Reason})
	p.JSON = string(blob)
	liveSources := tel.LiveMeasurementNow(ctrl.SiteMeterDriver, opts)
	p.Sources = historySources(liveSources)
	p.Sources.Topology += "\nsettings:" + strconv.FormatInt(opts.HistoryRevision, 10)
	for _, source := range liveSources.Sources {
		hasPower = hasPower || source.PowerW != nil
	}
	return p, hasPower
}

func historySources(reading telemetry.ForecastReading) *state.HistorySources {
	p := &state.HistorySources{AtMS: reading.At.UnixMilli(), GridW: reading.GridW, PVW: reading.PVW, BatteryW: reading.BatteryW, EVW: reading.EVW, V2XW: reading.V2XW}
	var flows []string
	for _, source := range reading.Sources {
		flows = append(flows, source.Flow.Driver+":"+source.Flow.DerType.String()+":"+source.Flow.FlowID)
	}
	sort.Strings(flows)
	p.Topology = strings.Join(flows, "\n")
	for kind, flag := range map[telemetry.DerType]state.HistoryMissing{telemetry.DerMeter: state.MissingGrid, telemetry.DerPV: state.MissingPV, telemetry.DerBattery: state.MissingBattery, telemetry.DerEV: state.MissingEV, telemetry.DerV2X: state.MissingV2X} {
		if !reading.Known[kind] {
			p.Missing |= flag
		}
	}
	// A negative instantaneous residual does not invalidate its independent
	// sources. Missing configuration and duplicate electrical flows do. A
	// failed source is unknown on its own flag, so history may hold it.
	if reading.Reason != "" && reading.Reason != "invalid_balance" && !telemetry.SourceFailure(reading.Reason) {
		p.Missing |= state.MissingLoad
	}
	for flag, w := range map[state.HistoryMissing]*float64{state.MissingGrid: &p.GridW, state.MissingPV: &p.PVW, state.MissingBattery: &p.BatteryW, state.MissingEV: &p.EVW, state.MissingV2X: &p.V2XW} {
		if math.IsNaN(*w) || math.IsInf(*w, 0) {
			p.Missing |= flag
		}
		if p.Missing&flag != 0 {
			*w = 0
		}
	}
	return p
}

func restoreLatestMPCDiagnostic(st *state.Store, svc *mpc.Service, now time.Time) {
	if st == nil || svc == nil {
		return
	}
	row, err := st.LoadDiagnosticAt(now.UnixMilli())
	if err != nil {
		slog.Warn("mpc: load persisted diagnostic failed", "err", err)
		return
	}
	if row == nil || row.JSON == "" {
		return
	}
	var d mpc.Diagnostic
	if err := json.Unmarshal([]byte(row.JSON), &d); err != nil {
		slog.Warn("mpc: decode persisted diagnostic failed", "ts_ms", row.TsMs, "err", err)
		return
	}
	if svc.RestoreDiagnostic(&d, now, "restored_diagnostic") {
		slog.Info("mpc: restored active plan from persisted diagnostic",
			"ts_ms", row.TsMs,
			"mode", d.Params.Mode,
			"horizon", d.Horizon,
			"reason", row.Reason)
	}
}

// haCallbacks builds the bridge's command-callback set. Extracted so
// the boot-time ha.Start path and the configreload "disabled → enabled"
// path can share the exact same wiring — drift between them would mean
// HA commands behave one way after boot and a different way after a
// hot-reload, which is the kind of silent skew that's hardest to debug.
func haCallbacks(ctrl *control.State, ctrlMu *sync.Mutex, st *state.Store, mpcSvc *mpc.Service, prefs *config.PlannerPrefs) ha.CommandCallbacks {
	modes := &appModes{ctrl: ctrl, ctrlMu: ctrlMu, state: st, mpc: mpcSvc, prefs: prefs}
	return ha.CommandCallbacks{
		// Home Assistant changes the mode through the app's door:
		// control.ApplyMode, which accepts exactly the set the HA discovery
		// `select` advertises, then the saved mode, the export preference
		// and a replan that does not hold up the MQTT handler.
		SetMode: func(m string) error {
			// The mode is applied at once; the replan runs in the background.
			return modes.SetMode(context.Background(), control.Mode(m))
		},
		SetGridTarget: func(w float64) error {
			ctrlMu.Lock()
			defer ctrlMu.Unlock()
			ctrl.SetGridTarget(w)
			return st.SaveConfig("grid_target_w", strconv.FormatFloat(w, 'f', 1, 64))
		},
		// Same validation as POST /api/peak_limit — an HA number can be
		// dragged past the site's fuse just as easily as an API caller can
		// post past it, and the two setters must not diverge (#mode-drift
		// again, one field down). The returned error reaches the bridge,
		// which logs it; HA's own state topic republishes the value FTW
		// actually holds, so the operator sees the number snap back.
		SetPeakLimit: func(w float64) error {
			ctrlMu.Lock()
			defer ctrlMu.Unlock()
			if err := ctrl.CheckPeakLimit(w); err != nil {
				return err
			}
			// Save before applying, so the box never runs a limit that a
			// restart would undo.
			if err := st.SaveConfig("peak_limit_w", strconv.FormatFloat(w, 'f', 1, 64)); err != nil {
				return err
			}
			return ctrl.SetPeakLimit(w)
		},
		SetEVCharging: func(w float64, active bool) error {
			ctrlMu.Lock()
			defer ctrlMu.Unlock()
			ctrl.SetManualEVCharging(w, active)
			return nil
		},
		SetBatteryCoversEV: func(enabled bool) error {
			ctrlMu.Lock()
			ctrl.BatteryCoversEV = enabled
			ctrlMu.Unlock()
			val := "false"
			if enabled {
				val = "true"
			}
			return st.SaveConfig("battery_covers_ev", val)
		},
	}
}

// mpcPlanBridge adapts *mpc.Service to ha.PlanSource without creating an
// import cycle between ha and mpc.
type mpcPlanBridge struct{ svc *mpc.Service }

func (b mpcPlanBridge) LatestPlan() ha.Plan {
	if b.svc == nil {
		return ha.Plan{}
	}
	plan := b.svc.Latest()
	if plan == nil {
		return ha.Plan{}
	}
	out := ha.Plan{GeneratedAtMs: plan.GeneratedAtMs, Actions: make([]ha.PlanAction, len(plan.Actions))}
	if bl := plan.Baselines; bl != nil {
		out.Baselines = &ha.PlanBaselines{
			NoBatteryOre:       bl.NoBatteryOre,
			SelfConsumptionOre: bl.SelfConsumptionOre,
			FlatAvgOre:         bl.FlatAvgOre,
			AvgPriceOre:        bl.AvgPriceOre,
			NetKWh:             bl.NetKWh,
		}
	}
	for i, a := range plan.Actions {
		out.Actions[i] = ha.PlanAction{
			SlotStartMs:   a.SlotStartMs,
			SlotLenMin:    a.SlotLenMin,
			BatteryW:      a.BatteryW,
			GridW:         a.GridW,
			SoCPct:        a.SoC * 100,
			PriceOre:      a.PriceOre,
			SpotOre:       a.SpotOre,
			CostOre:       a.CostOre,
			Reason:        a.Reason,
			EMSMode:       a.EMSMode,
			PVW:           a.PVW,
			LoadW:         a.LoadW,
			ForecastPVW:   a.ForecastPVW,
			ForecastLoadW: a.ForecastLoadW,
		}
	}
	return out
}

func mpcPlanSource(svc *mpc.Service) ha.PlanSource {
	if svc == nil {
		return nil
	}
	return mpcPlanBridge{svc: svc}
}

// stateEnergyBridge adapts *state.Store to ha.EnergySource.
type stateEnergyBridge struct{ st *state.Store }

func (b stateEnergyBridge) TodayEnergy() (ha.EnergyTotals, bool) {
	now := time.Now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	d, err := b.st.DailyEnergy(midnight.UnixMilli(), now.UnixMilli())
	if err != nil {
		return ha.EnergyTotals{}, false
	}
	return ha.EnergyTotals{
		ImportWh:        d.ImportWh,
		ExportWh:        d.ExportWh,
		PVWh:            d.PVWh,
		BatChargedWh:    d.BatChargedWh,
		BatDischargedWh: d.BatDischargedWh,
		LoadWh:          d.LoadWh,
	}, d.Intervals > 0
}

// LifetimeEnergy reads the stored history's lifetime totals. Until they are
// known, Home Assistant gets no value rather than a low one.
func (b stateEnergyBridge) LifetimeEnergy() (ha.EnergyTotals, bool) {
	l, ok, err := b.st.LifetimeEnergy(time.Now())
	if err != nil {
		slog.Debug("HA lifetime energy unavailable", "err", err)
		return ha.EnergyTotals{}, false
	}
	return ha.EnergyTotals{
		ImportWh:        l.ImportWh,
		ExportWh:        l.ExportWh,
		PVWh:            l.PVWh,
		BatChargedWh:    l.BatChargedWh,
		BatDischargedWh: l.BatDischargedWh,
		LoadWh:          l.LoadWh,
	}, ok
}

func haEnergySource(st *state.Store) ha.EnergySource {
	if st == nil {
		return nil
	}
	return stateEnergyBridge{st: st}
}

func troubleshootingGridW(tel *telemetry.Store, siteMeterDriver string) (float64, bool) {
	if siteMeterDriver == "" {
		return 0, false
	}
	r := tel.Get(siteMeterDriver, telemetry.DerMeter)
	if r == nil {
		return 0, false
	}
	return r.SmoothedW, true
}

func troubleshootingSumOnlineW(tel *telemetry.Store, typ telemetry.DerType) float64 {
	var sum float64
	for _, r := range tel.ReadingsByType(typ) {
		h := tel.DriverHealth(r.Driver)
		if h == nil || !h.IsOnline() {
			continue
		}
		sum += r.SmoothedW
	}
	return sum
}
