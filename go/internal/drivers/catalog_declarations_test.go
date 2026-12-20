package drivers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const declaredDriver = `DRIVER = {
  id = "demo",
  version = "1.0.0",
  read_only = true,
  protocols = { "modbus" },
  capabilities = { "meter" },
}
function driver_init()
  host.log("info", "demo " .. DRIVER.version)
end
function driver_poll() return 1000 end
`

func TestVerifyDeclarationsAcceptsAPlainDriver(t *testing.T) {
	entry, err := VerifyDeclarations(declaredDriver)
	if err != nil || entry.ID != "demo" || !entry.ReadOnly || len(entry.Protocols) != 1 {
		t.Fatalf("entry %+v, err %v", entry, err)
	}
}

// A decoy after the real table would be what the catalog reads, while the VM
// runs the real one.
func TestVerifyDeclarationsRefusesWhatTheVMWouldReadDifferently(t *testing.T) {
	writable := strings.Replace(declaredDriver, "read_only = true", "read_only = false", 1)
	decoy := "DRIVER = {\n  id = \"demo\",\n  read_only = true,\n  protocols = { \"modbus\" },\n}"
	cases := map[string]string{
		"decoy in a long comment":   writable + "--[[\n" + decoy + "\n]]\n",
		"decoy in a long string":    writable + "local note = [[\n" + decoy + "\n]]\n",
		"decoy in a nested comment": writable + "--[==[\n" + decoy + "\n]==]\n",
		"second assignment":         declaredDriver + decoy + "\n",
		"alias line in a comment":   declaredDriver + "--[[\nDRIVER = other\n]]\n",
		"write in a function":       declaredDriver + "function driver_command() DRIVER.read_only = false end\n",
		"write by index":            declaredDriver + "function driver_command() DRIVER[\"read_only\"] = nil end\n",
		"nested write":              declaredDriver + "function driver_init() DRIVER.capabilities[2] = \"battery\" end\n",
		"read a table field":        declaredDriver + "local caps = DRIVER.capabilities\n",
		"pass DRIVER on":            declaredDriver + "local d = DRIVER\n",
		"method on DRIVER":          declaredDriver + "function DRIVER:poll() end\n",
		"global table":              declaredDriver + "function driver_init() _G.DRIVER = nil end\n",
		"global table by name":      declaredDriver + "local g = _G\n",
		"local DRIVER":              "local DRIVER\n" + declaredDriver,
		"parameter DRIVER":          declaredDriver + "function f(DRIVER) end\n",
		"assignment in a branch":    "if true then\n" + declaredDriver + "end\n",
		"assignment in a function":  "function driver_init()\n" + declaredDriver + "end\n",
		"skip with return":          "do return end\n" + declaredDriver,
		"skip with goto":            "goto done\n" + declaredDriver + "::done::\n",
		"no DRIVER":                 "function driver_poll() return 1000 end\n",
		"computed read_only":        strings.Replace(declaredDriver, "read_only = true", "read_only = TRUE", 1),
		"read_only twice":           strings.Replace(declaredDriver, "read_only = true,", "read_only = true,\n  read_only = false,", 1),
		"bracket key":               strings.Replace(declaredDriver, "read_only = true,", "[\"protocols\"] = { \"mqtt\" },", 1),
		"single-quoted id":          strings.Replace(declaredDriver, `id = "demo"`, `id = 'demo'`, 1),
		"non-literal capabilities":  strings.Replace(declaredDriver, `capabilities = { "meter" }`, `capabilities = caps()`, 1),
		"table from a variable":     "local meta = { id = \"demo\" }\nDRIVER = meta\n",
	}
	for name, source := range cases {
		if _, err := VerifyDeclarations(source); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A draft's idle tolerance must be one Core will use at runtime; anything
// else is refused with the field and the range, so the author learns it now.
func TestVerifyDeclarationsChecksIdleTolerance(t *testing.T) {
	with := func(line string) string {
		return strings.Replace(declaredDriver, `capabilities = { "meter" },`, `capabilities = { "battery" },`+"\n  "+line, 1)
	}
	for _, line := range []string{"idle_tolerance_w = 100,", "idle_tolerance_w = 150,", "idle_tolerance_w = 500,",
		"idle_tolerance_w = 250.5,", "idle_tolerance_w = nil,"} {
		if _, err := VerifyDeclarations(with(line)); err != nil {
			t.Errorf("%s: %v", line, err)
		}
	}
	for _, line := range []string{"idle_tolerance_w = 0,", "idle_tolerance_w = 99,", "idle_tolerance_w = 501,",
		"idle_tolerance_w = -150,", `idle_tolerance_w = "150",`, "idle_tolerance_w = true,",
		"idle_tolerance_w = 0/0,", "idle_tolerance_w = 1e999,"} {
		_, err := VerifyDeclarations(with(line))
		if err == nil || err.Error() != "DRIVER.idle_tolerance_w must be a number from 100 to 500 W" {
			t.Errorf("%s: err %v, want the field and its range", line, err)
		}
	}
}

// A signed build wraps the source and reassigns DRIVER. A draft is the plain
// source.
func TestVerifyDeclarationsRefusesASignedWrapper(t *testing.T) {
	wrapped := "local __sourceful_ftw_metadata = {\n  id = \"demo\",\n}\nDRIVER = __sourceful_ftw_metadata\n" +
		declaredDriver + "DRIVER = __sourceful_ftw_metadata\n"
	if _, err := VerifyDeclarations(wrapped); err == nil {
		t.Fatal("accepted a signed wrapper")
	}
}

// Every bundled driver must pass, or an assistant could not trial a fix to it.
func TestVerifyDeclarationsAcceptsEveryBundledDriver(t *testing.T) {
	paths, _ := filepath.Glob("../../../drivers/*.lua")
	if len(paths) == 0 {
		t.Skip("no bundled driver snapshot; run make drivers")
	}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		entry, err := VerifyDeclarations(string(raw))
		if err != nil {
			t.Errorf("%s: %v", filepath.Base(path), err)
			continue
		}
		if parsed, _ := ParseCatalogFile(path); parsed.ID != entry.ID {
			t.Errorf("%s: id %q, catalog %q", filepath.Base(path), entry.ID, parsed.ID)
		}
	}
}
