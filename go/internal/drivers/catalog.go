package drivers

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// CatalogEntry describes one available driver discovered in the drivers
// directory. Populated from the DRIVER={…} table each .lua file declares
// at the top. Missing fields are left empty.
type CatalogEntry struct {
	Path         string `json:"path"`     // portable config lua path
	Filename     string `json:"filename"` // e.g. "ferroamp.lua"
	ID           string `json:"id"`
	Name         string `json:"name"`
	Manufacturer string `json:"manufacturer,omitempty"`
	Version      string `json:"version,omitempty"`
	// MeasurementVersion is the version of what the driver measures: the
	// scale, sign and meaning of its readings. A driver raises it only when
	// one of those changes. Forecast learning keys on it in place of the
	// script bytes, so a release that leaves the readings alone keeps the
	// learned load and PV models. Zero means the driver does not state it,
	// and any change to its script restarts learning.
	MeasurementVersion int            `json:"measurement_version,omitempty"`
	HostAPIMin         int            `json:"host_api_min,omitempty"`
	HostAPIMax         int            `json:"host_api_max,omitempty"`
	Source             string         `json:"source,omitempty"` // local | managed | bundled | upstream
	RepositoryID       string         `json:"repository_id,omitempty"`
	PackageChannel     string         `json:"package_channel,omitempty"`
	ArtifactSHA256     string         `json:"artifact_sha256,omitempty"`
	InstalledVersion   string         `json:"installed_version,omitempty"`
	UpstreamVersion    string         `json:"upstream_version,omitempty"`
	UpdateAvailable    bool           `json:"update_available,omitempty"`
	Protocols          []string       `json:"protocols,omitempty"`    // mqtt / modbus / http
	Capabilities       []string       `json:"capabilities,omitempty"` // meter / pv / battery
	HTTPHosts          []string       `json:"http_hosts,omitempty"`
	WSHosts            []string       `json:"ws_hosts,omitempty"`
	Description        string         `json:"description,omitempty"`
	SetupHint          string         `json:"setup_hint,omitempty"` // what to turn on at the device, one sentence
	Homepage           string         `json:"homepage,omitempty"`
	ConnectionDefaults map[string]any `json:"connection_defaults,omitempty"`
	// Ports are the TCP ports the driver says its device answers on, such as
	// 502 and 6607 for a Huawei behind its dongle. A look at the network asks
	// a driver about a port only when the port is one of these. A driver
	// that names none is taken to be on its default port; see DiscoveryPorts.
	Ports []int `json:"ports,omitempty"`
	// UnitIDs are the Modbus Unit IDs the driver says its device may answer
	// on, such as 3, where an SMA is from the factory, and 1, where an
	// installer may have put it. A look at the network asks the driver on
	// each of them. A driver that names none is asked on the Unit ID it is
	// set up with; see DiscoveryUnitIDs.
	UnitIDs []int `json:"unit_ids,omitempty"`
	// UsedBy names the enabled configured drivers that run this file, so a
	// reader sees the live version and its source without the config.
	UsedBy []string `json:"used_by,omitempty"`
	// ReleaseVersion is the version this Core release bundles at the same
	// path, set on an entry that overrides it.
	ReleaseVersion string `json:"release_version,omitempty"`
	// Chosen marks a managed entry the owner picked over a newer release
	// copy; it stays across Core updates until the owner changes it.
	Chosen bool `json:"chosen,omitempty"`
	// AuthPostPath is the URL path a read-only driver signs in at. A driver
	// that reads a vendor cloud has to POST for a token before it can read,
	// and that POST is not actuation. Only meaningful with ReadOnly.
	AuthPostPath string `json:"auth_post_path,omitempty"`
	// AuthPostPaths lists further sign-in paths for a multi-step login.
	AuthPostPaths []string `json:"auth_post_paths,omitempty"`
	// MQTTReadRequestTopics are the topics a read-only MQTT driver may
	// publish read requests to, such as Victron's R/+/keepalive. Only the
	// signed channel's metadata sets them; see RuntimePolicy.
	MQTTReadRequestTopics []string `json:"mqtt_read_request_topics,omitempty"`
	// ReadOnly means the driver never accepts dispatch commands. The catalog
	// UI uses it to avoid presenting battery capacity as a control opt-in.
	ReadOnly bool `json:"read_only,omitempty"`
	// ReadOnlyReason is why a read-only driver does not control, in the words
	// of its own description. Empty when the description only says what the
	// device is. See readOnlyReason.
	ReadOnlyReason string `json:"read_only_reason,omitempty"`
	// ReadOnlyDeclared distinguishes an explicit false value from old metadata
	// that did not state whether the driver can control hardware.
	ReadOnlyDeclared bool `json:"-"`

	// Verification: who's actually run this driver against real
	// hardware and how long. Populated from the DRIVER block's optional
	// fields. The UI surfaces this as a badge next to each driver in
	// the catalog picker so operators can distinguish "ported from
	// reference, never proven against hardware" from "running for
	// weeks at multiple sites".
	VerificationStatus string   `json:"verification_status,omitempty"` // experimental | beta | production
	VerifiedBy         []string `json:"verified_by,omitempty"`         // e.g. "frahlg@homelab-rpi:14d"
	VerifiedAt         string   `json:"verified_at,omitempty"`         // ISO date of most recent entry
	VerificationNotes  string   `json:"verification_notes,omitempty"`
	TestedModels       []string `json:"tested_models,omitempty"` // e.g. ["Home", "Charge"]

	// RunBy is how many boxes ran exactly this driver and version on the
	// last closed day. Absent when the fleet's counts are not known.
	RunBy *int `json:"run_by,omitempty"`

	// ConfigSecrets lists driver-specific config keys that the Settings
	// UI / setup wizard should render as password inputs and store
	// under config.<key>. Used for things like Auth-Tokens that the
	// operator would otherwise have to drop into config.yaml by hand
	// (e.g. the sonnen JSON-API v2 Auth-Token). The Lua side just
	// reads `config.<key>` like any other entry — this is purely a
	// hint for the UI layer.
	ConfigSecrets []string `json:"config_secrets,omitempty"`

	// WriteCapabilities names the opt-in write paths a driver implements,
	// so the Settings UI can offer a switch for one instead of leaving it
	// to hand-edited YAML. Each entry is a stable identifier the UI knows
	// how to render a control for (today: "solar_pv" — the NIBE S-series
	// surplus feed behind `config.write.solar_pv` + `capabilities.http.
	// allow_write`).
	//
	// A driver that declares nothing gets no write UI, which is the point:
	// the switch appears only where the installed driver states it has a
	// write path, rather than FTW matching on a filename or vendor name.
	// Read-only remains the default for every driver in the catalog.
	WriteCapabilities []string `json:"write_capabilities,omitempty"`
	// TelemetryWake declares a wake-only command, separate from charging.
	TelemetryWake bool `json:"telemetry_wake,omitempty"`
	// Replaces names catalog driver ids this driver takes over, such as
	// esphome-dsmr folded into esphome_dsmr. A device running one of them is
	// moved to this driver when the release ships it.
	Replaces []string `json:"replaces,omitempty"`
}

// LoadCatalog scans dir (and any direct sub-directories) for .lua driver
// files and extracts their DRIVER metadata table. Files without a DRIVER
// block are still returned — just with ID/Name empty — so operators can
// at least see they exist.
func LoadCatalog(dir string) ([]CatalogEntry, error) {
	return LoadCatalogMulti(dir)
}

type CatalogSource struct {
	Dir    string
	Source string
}

// LoadCatalogMulti scans one or more directories for .lua driver files and
// merges the results. Directories are scanned in order; when the same
// filename appears in more than one directory the first occurrence wins
// (earlier dirs take precedence). This allows a "user" directory passed
// first to shadow bundled drivers of the same name.
//
// Directories that don't exist or can't be read are silently skipped so
// callers don't need to guard against an empty user-drivers dir.
func LoadCatalogMulti(dirs ...string) ([]CatalogEntry, error) {
	sources := make([]CatalogSource, 0, len(dirs))
	for _, dir := range dirs {
		sources = append(sources, CatalogSource{Dir: dir})
	}
	return LoadCatalogSources(sources...)
}

// LoadCatalogSources is LoadCatalogMulti with explicit provenance labels.
// Source order is resolver order, so the first matching filename wins.
func LoadCatalogSources(sources ...CatalogSource) ([]CatalogEntry, error) {
	seen := make(map[string]struct{}) // keyed by Filename (e.g. "ferroamp.lua")
	var out []CatalogEntry

	for _, source := range sources {
		dir := source.Dir
		if dir == "" {
			continue
		}
		if _, err := os.Stat(dir); err != nil {
			continue // missing or inaccessible — skip silently
		}
		err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return nil // skip unreadable, don't fail the whole scan
			}
			if info.IsDir() {
				return nil
			}
			if !strings.HasSuffix(path, ".lua") {
				return nil
			}
			filename := filepath.Base(path)
			if _, exists := seen[filename]; exists {
				return nil // earlier dir already claimed this name
			}
			entry, err := parseCatalogEntryInfo(path, info)
			if err != nil {
				return nil // skip malformed
			}
			rel, _ := filepath.Rel(dir, path)
			entry.Path = filepath.ToSlash(filepath.Join("drivers", rel))
			entry.Filename = filename
			entry.Source = source.Source
			seen[filename] = struct{}{}
			out = append(out, entry)
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("walk %s: %w", dir, err)
		}
	}

	// Stable sort by name (then filename as tiebreaker).
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].Name, out[j].Name
		if a == b {
			return out[i].Filename < out[j].Filename
		}
		if a == "" {
			return false
		}
		if b == "" {
			return true
		}
		return a < b
	})
	return out, nil
}

// parseCatalogEntry opens the .lua file, finds the DRIVER = {…} block,
// and extracts string/list fields via regex. Lightweight — no Lua VM.
func parseCatalogEntry(path string) (CatalogEntry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return CatalogEntry{}, err
	}
	return ParseCatalogSource(string(data)), nil
}

// ParseCatalogSource reads the DRIVER block of source already in memory.
func ParseCatalogSource(s string) CatalogEntry {
	block := extractDriverBlock(s)
	e := CatalogEntry{}
	e.ID = pickString(block, "id")
	e.Name = pickString(block, "name")
	e.Manufacturer = pickString(block, "manufacturer")
	e.Version = pickString(block, "version")
	e.MeasurementVersion = pickInt(block, "measurement_version")
	e.HostAPIMin = pickInt(block, "host_api_min")
	e.HostAPIMax = pickInt(block, "host_api_max")
	if e.HostAPIMin == 0 {
		e.HostAPIMin = 1
	}
	if e.HostAPIMax == 0 {
		e.HostAPIMax = e.HostAPIMin
	}
	e.Description = pickString(block, "description")
	e.SetupHint = strings.TrimSpace(pickString(block, "setup_hint"))
	e.Homepage = pickString(block, "homepage")
	e.Protocols = pickList(block, "protocols")
	e.Capabilities = pickList(block, "capabilities")
	e.HTTPHosts = pickList(block, "http_hosts")
	e.WSHosts = pickList(block, "ws_hosts")
	e.ConnectionDefaults = pickKVBlock(block, "connection_defaults")
	e.Ports = pickInts(block, "ports", 1, 65535)
	e.UnitIDs = pickInts(block, "unit_ids", 1, 255)
	e.ReadOnly, e.ReadOnlyDeclared = pickOptionalBool(block, "read_only")
	if e.ReadOnly {
		e.ReadOnlyReason = readOnlyReason(e.Description)
	}
	e.VerificationStatus = normalizeVerificationStatus(pickString(block, "verification_status"))
	e.VerifiedBy = pickList(block, "verified_by")
	e.VerifiedAt = pickString(block, "verified_at")
	e.VerificationNotes = pickString(block, "verification_notes")
	e.TestedModels = pickList(block, "tested_models")
	e.ConfigSecrets = pickList(block, "config_secrets")
	e.WriteCapabilities = pickList(block, "write_capabilities")
	e.TelemetryWake = pickBool(block, "telemetry_wake")
	e.Replaces = pickList(block, "replaces")
	e.AuthPostPath = pickString(block, "auth_post_path")
	e.AuthPostPaths = pickList(block, "auth_post_paths")
	return e
}

// ParseCatalogFile exposes the same lightweight metadata parser to the signed
// repository installer, so bundled and downloaded drivers are checked against
// one contract.
func ParseCatalogFile(path string) (CatalogEntry, error) { return parseCatalogEntry(path) }

// IsEVOrVehicleDriver reports whether the driver at luaPath is an EV
// charger (capabilities contains "ev") or a vehicle telemetry source
// (capabilities contains "vehicle"). Returns false when the driver
// isn't in the catalog or declares neither.
//
// The match is by the catalog entry's portable Path (relative to
// drivers/) first, then by Filename — operators reference drivers
// either way in YAML and both forms must work.
//
// This is the source of truth for "is this a non-stationary-battery
// driver" decisions in main.go (battery-pool capacity exclusion +
// operator-warning routing). The Lua DRIVER table's capabilities list
// is the driver's self-declaration; nothing in Go should match on
// filenames or vendor names directly.
func IsEVOrVehicleDriver(catalog []CatalogEntry, luaPath string) bool {
	if luaPath == "" {
		return false
	}
	wantPath := filepath.ToSlash(luaPath)
	wantFilename := filepath.Base(wantPath)
	for _, e := range catalog {
		if strings.EqualFold(e.Path, wantPath) || strings.EqualFold(e.Filename, wantFilename) {
			for _, c := range e.Capabilities {
				if strings.EqualFold(c, "ev") || strings.EqualFold(c, "vehicle") {
					return true
				}
			}
			return false
		}
	}
	return false
}

// IsReadOnlyDriver reports whether the matched Lua catalog entry explicitly
// declares read_only=true. Control-pool construction uses this as a safety
// boundary for read-only telemetry drivers such as Sourceful Zap.
func IsReadOnlyDriver(catalog []CatalogEntry, luaPath string) bool {
	e, ok := FindCatalogEntry(catalog, luaPath)
	return ok && e.ReadOnly
}

// FindCatalogEntry returns the catalog entry a configured lua path runs,
// matched by portable path first and then by file name, as
// IsEVOrVehicleDriver does.
func FindCatalogEntry(catalog []CatalogEntry, luaPath string) (CatalogEntry, bool) {
	if luaPath == "" {
		return CatalogEntry{}, false
	}
	wantPath := filepath.ToSlash(luaPath)
	wantFilename := filepath.Base(wantPath)
	for _, e := range catalog {
		if strings.EqualFold(e.Path, wantPath) || strings.EqualFold(e.Filename, wantFilename) {
			return e, true
		}
	}
	return CatalogEntry{}, false
}

// readOnlyWords are the words a description uses when it says why a driver
// does not control: "Read-only until a held-zero command is verified on
// hardware", "Tesla offers no way ... to set its current", "sends nothing
// back". The driver catalog page does the same in read_only_reason in
// tools/generate_site.py in srcfl/device-drivers; change the two together.
var readOnlyWords = regexp.MustCompile(`(?i)read[- ]?only|observ|\bcontrol(s|led|ling)?\b|\bcommand(s|ed)?\b|\bwrites?\b`)

// readOnlyLeadIn is an opening that repeats what the owner already reads
// ("FTW reads this charger but cannot control it"), so the reason drops it.
var readOnlyLeadIn = regexp.MustCompile(`(?i)^(ftw can read it but not control it|read-only)\s*[:.]\s*`)

// minReasonWords is the least a reason must keep after its lead-in to say
// more than "the driver never writes".
const minReasonWords = 5

// readOnlyReason keeps a description only when it talks about reading or
// control, starting at the sentence that does, without a lead-in that
// repeats the note, and with a capital first letter. "Zaptec Go / Go 2 / Pro
// via Zaptec Cloud" says what the device is, and sonnen's "Read-only." or
// zap's "The driver never writes." add nothing, so they give no reason.
func readOnlyReason(description string) string {
	loc := readOnlyWords.FindStringIndex(description)
	if loc == nil {
		return ""
	}
	if i := strings.LastIndex(description[:loc[0]], ". "); i >= 0 {
		description = description[i+2:]
	}
	reason := readOnlyLeadIn.ReplaceAllString(strings.TrimSpace(description), "")
	if len(strings.Fields(reason)) < minReasonWords {
		return ""
	}
	r, size := utf8.DecodeRuneInString(reason)
	return string(unicode.ToUpper(r)) + reason[size:]
}

// normalizeVerificationStatus coerces the Lua string into one of the
// three canonical values the UI renders badges for. Anything else
// (blank, typo, unknown) falls back to "experimental" — the safest
// default for a driver with no declared provenance.
func normalizeVerificationStatus(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "production":
		return "production"
	case "beta":
		return "beta"
	case "experimental", "":
		return "experimental"
	default:
		return "experimental"
	}
}

// Anchored to the start of a line, like driverAliasRe below. Without that,
// `-- DRIVER = { ... }` in a comment or the same text inside a string
// literal matches, and since the last match now wins, a commented-out
// example placed after the real block would be read as the driver's
// identity — enough to drop a valid driver out of the catalog or have an
// install refused. Every bundled driver declares DRIVER at column 0, so
// the anchor costs nothing real. Codex P2 on PR #754.
var driverBlockRe = regexp.MustCompile(`(?ms)^[ \t]*DRIVER\s*=\s*\{(.*?)\n\}`)

// Signed artifacts do not write the table inline. tools/ftw_repository.py
// builds it as a local and assigns it twice -- once up front and once after
// the source has loaded -- so that a driver cannot overwrite its own declared
// identity. That leaves `DRIVER = __sourceful_ftw_metadata`, which the inline
// pattern does not match.
var driverAliasRe = regexp.MustCompile(`(?m)^\s*DRIVER\s*=\s*([A-Za-z_][A-Za-z0-9_]*)\s*$`)

// extractDriverBlock returns the body of the table DRIVER holds after the
// chunk runs: the last assignment wins, exactly as Lua executes them. A
// signed artifact wrapping an FTW-native source contains both forms — the
// source's own inline table and the generator's trailing
// `DRIVER = __sourceful_ftw_metadata` — and the trailing alias carries the
// identity the artifact was signed under. Preferring the inline table here
// made the installer reject valid signed drivers whose source block lagged
// the catalog (myuplink@1.1.1 with an inline 1.0.0). A last alias that names
// no parseable table yields empty rather than borrowing an earlier table's
// identity; DRIVER is nil at runtime in that case too.
func extractDriverBlock(src string) string {
	inlinePos, inlineBlock := -1, ""
	if ms := driverBlockRe.FindAllStringSubmatchIndex(src, -1); len(ms) > 0 {
		m := ms[len(ms)-1]
		inlinePos, inlineBlock = m[0], src[m[2]:m[3]]
	}
	aliasPos, aliasName := -1, ""
	if as := driverAliasRe.FindAllStringSubmatchIndex(src, -1); len(as) > 0 {
		a := as[len(as)-1]
		aliasPos, aliasName = a[0], src[a[2]:a[3]]
	}
	if aliasPos > inlinePos {
		aliasBlockRe, err := regexp.Compile(`(?s)local\s+` + regexp.QuoteMeta(aliasName) + `\s*=\s*\{(.*?)\n\}`)
		if err != nil {
			return ""
		}
		if m := aliasBlockRe.FindStringSubmatch(src); len(m) >= 2 {
			return m[1]
		}
		return ""
	}
	return inlineBlock
}

// pickString matches `name = "value"` inside the block.
func pickString(block, name string) string {
	re := regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(name) + `\s*=\s*"([^"]*)"`)
	m := re.FindStringSubmatch(block)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

func pickInt(block, name string) int {
	re := regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(name) + `\s*=\s*([0-9]+)`)
	m := re.FindStringSubmatch(block)
	if len(m) < 2 {
		return 0
	}
	v, _ := strconv.Atoi(m[1])
	return v
}

func pickBool(block, name string) bool {
	value, _ := pickOptionalBool(block, name)
	return value
}

func pickOptionalBool(block, name string) (bool, bool) {
	re := regexp.MustCompile(`(?mi)^\s*` + regexp.QuoteMeta(name) + `\s*=\s*(true|false)`)
	m := re.FindStringSubmatch(block)
	if len(m) < 2 {
		return false, false
	}
	return strings.EqualFold(m[1], "true"), true
}

// pickList matches `name = { "a", "b", "c" }` inside the block.
func pickList(block, name string) []string {
	re := regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(name) + `\s*=\s*\{([^}]*)\}`)
	m := re.FindStringSubmatch(block)
	if len(m) < 2 {
		return nil
	}
	items := regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(m[1], -1)
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it[1])
	}
	return out
}

// pickInts matches `name = { 502, 6607 }` at the top of the block: whole
// numbers from min to max, each once and in the order written. Anything else
// in the table is left out, so a table of something else names none. It
// reads a driver's `ports` and its `unit_ids`.
func pickInts(block, name string, min, max int) []int {
	re := regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(name) + `\s*=\s*\{([^}]*)\}`)
	m := re.FindStringSubmatch(block)
	if len(m) < 2 {
		return nil
	}
	var out []int
	for _, item := range strings.Split(m[1], ",") {
		n, err := strconv.Atoi(strings.TrimSpace(item))
		if err != nil || n < min || n > max || slices.Contains(out, n) {
			continue
		}
		out = append(out, n)
	}
	return out
}

// DefaultModbusPort is where a Modbus TCP device listens unless its driver
// says otherwise.
const DefaultModbusPort = 502

// DiscoveryPorts are the ports a look at the network asks this driver about
// for protocol. The driver's own `ports` decide. Without them a Modbus driver
// is on the port it would be set up with (connection_defaults.port), or 502.
// Nil means the driver names no port for protocol, and any port is its own.
func (e CatalogEntry) DiscoveryPorts(protocol string) []int {
	if len(e.Ports) > 0 {
		return e.Ports
	}
	if !strings.EqualFold(protocol, "modbus") {
		return nil
	}
	if port, ok := wholeDefault(e.ConnectionDefaults["port"], 1, 65535); ok {
		return []int{port}
	}
	return []int{DefaultModbusPort}
}

// DefaultModbusUnitID is the Unit ID a Modbus device answers on unless its
// driver says otherwise.
const DefaultModbusUnitID = 1

// DiscoveryUnitIDs are the Modbus Unit IDs a look at the network asks this
// driver on. The driver's own `unit_ids` decide. Without them it is the Unit
// ID the driver is set up with (connection_defaults.unit_id), or 1.
func (e CatalogEntry) DiscoveryUnitIDs() []int {
	if len(e.UnitIDs) > 0 {
		return e.UnitIDs
	}
	if unit, ok := wholeDefault(e.ConnectionDefaults["unit_id"], 1, 255); ok {
		return []int{unit}
	}
	return []int{DefaultModbusUnitID}
}

// wholeDefault reads a whole number from min to max out of
// connection_defaults. The catalog's own parser gives one as int64; an entry
// that came as JSON, as the signed channel's metadata does, gives it as
// float64.
func wholeDefault(v any, min, max int) (int, bool) {
	var whole int64
	switch n := v.(type) {
	case int:
		whole = int64(n)
	case int64:
		whole = n
	case float64:
		if n != float64(int64(n)) {
			return 0, false
		}
		whole = int64(n)
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			return 0, false
		}
		whole = i
	default:
		return 0, false
	}
	if whole < int64(min) || whole > int64(max) {
		return 0, false
	}
	return int(whole), true
}

// kvPairRe matches `key = "string"` or `key = 123` inside a Lua table body.
var kvPairRe = regexp.MustCompile(`(\w+)\s*=\s*(?:"([^"]*)"|([^\s,]+))`)

// pickKVBlock matches a nested Lua table `name = { key = val, ... }`
// and returns key-value pairs as a map. Values can be numbers or quoted
// strings. Returns nil when the block is absent.
func pickKVBlock(block, name string) map[string]any {
	re := regexp.MustCompile(`(?s)` + regexp.QuoteMeta(name) + `\s*=\s*\{([^}]*)\}`)
	m := re.FindStringSubmatch(block)
	if len(m) < 2 {
		return nil
	}
	pairs := kvPairRe.FindAllStringSubmatch(m[1], -1)
	if len(pairs) == 0 {
		return nil
	}
	out := make(map[string]any, len(pairs))
	for _, p := range pairs {
		key := p[1]
		if p[2] != "" {
			out[key] = p[2]
		} else if f, err := strconv.ParseFloat(p[3], 64); err == nil {
			if f == float64(int64(f)) {
				out[key] = int64(f)
			} else {
				out[key] = f
			}
		} else {
			out[key] = p[3]
		}
	}
	return out
}
