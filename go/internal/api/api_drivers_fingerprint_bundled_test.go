package api

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The drivers this release bundles, as scripts/sync-bundled-drivers.sh wrote
// them from the pin. On the two ports that are one maker's own, a look asks
// that maker's drivers and no other. A pin moved back behind the drivers
// that name their ports would ask every Modbus driver there again.
func TestBundledDriversAreAskedAboutTheirOwnPorts(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "drivers")
	if _, err := os.Stat(filepath.Join(dir, "huawei.lua")); err != nil {
		t.Fatalf("the bundled drivers are not on disk (run make drivers): %v", err)
	}
	srv := New(&Deps{DriverDir: dir})
	if got := candidateFiles(srv, "modbus", 6607); !slices.Equal(got, []string{"huawei.lua"}) {
		t.Errorf("port 6607 asks %v, want huawei.lua alone", got)
	}
	if got := candidateFiles(srv, "modbus", 1502); !slices.Equal(got, []string{"solaredge.lua", "solaredge_pv.lua"}) {
		t.Errorf("port 1502 asks %v, want the two SolarEdge drivers", got)
	}
	on502 := candidateFiles(srv, "modbus", 502)
	for _, name := range []string{"fronius.lua", "huawei.lua", "pixii.lua", "sma.lua", "sma_pv.lua",
		"solaredge.lua", "solaredge_pv.lua", "solis.lua", "sungrow.lua", "victron.lua"} {
		if !slices.Contains(on502, name) {
			t.Errorf("port 502 does not ask %s: %v", name, on502)
		}
	}
}

// The bundled SMA drivers are asked on Unit ID 1, where an installer may
// have put the inverter, and on 3, where it is from the factory. The Victron
// driver is asked on 100, and every other driver on 1.
func TestBundledDriversAreAskedOnTheirOwnUnitIDs(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "drivers")
	if _, err := os.Stat(filepath.Join(dir, "sma.lua")); err != nil {
		t.Fatalf("the bundled drivers are not on disk (run make drivers): %v", err)
	}
	asked := candidateUnits(New(&Deps{DriverDir: dir}), "modbus", 502)
	for _, want := range []string{"sma.lua@1", "sma.lua@3", "sma_pv.lua@1", "sma_pv.lua@3", "victron.lua@100",
		"huawei.lua@1", "solaredge.lua@1", "sungrow.lua@1"} {
		if !slices.Contains(asked, want) {
			t.Errorf("port 502 does not ask %s: %v", want, asked)
		}
	}
	for _, never := range []string{"victron.lua@1", "huawei.lua@3", "sungrow.lua@3"} {
		if slices.Contains(asked, never) {
			t.Errorf("port 502 asks %s: %v", never, asked)
		}
	}
}
