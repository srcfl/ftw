package drivers

import (
	"slices"
	"testing"
)

// A driver names the TCP ports its device answers on, so a look at the
// network asks it about those alone: a Huawei dongle also listens on 6607,
// a SolarEdge on 1502.
func TestParseCatalogSourceReadsThePortsADriverNames(t *testing.T) {
	for name, tc := range map[string]struct {
		driver string
		want   []int
	}{
		"two ports":         {"  ports = { 502, 6607 },\n", []int{502, 6607}},
		"on several lines":  {"  ports = {\n    502,\n    1502,\n  },\n", []int{502, 1502}},
		"one port":          {"  ports = { 8899 },\n", []int{8899}},
		"none named":        {"", nil},
		"an empty table":    {"  ports = {},\n", nil},
		"a port named once": {"  ports = { 502, 502, 6607 },\n", []int{502, 6607}},
		"only real ports":   {"  ports = { 0, 502, 70000, \"1502\", x },\n", []int{502}},
		// The port a driver is set up with is not a list of ports.
		"the default port is no list": {"  connection_defaults = { port = 1502, unit_id = 1 },\n", nil},
	} {
		src := "DRIVER = {\n  id = \"x\",\n  protocols = { \"modbus\" },\n" + tc.driver + "}\n"
		if got := ParseCatalogSource(src).Ports; !slices.Equal(got, tc.want) {
			t.Errorf("%s: Ports = %v, want %v", name, got, tc.want)
		}
	}
}

// The signed channel's file carries its metadata in a generated header, and
// that header is all Core reads of it. Ports written there count.
func TestParseCatalogSourceReadsPortsFromASignedHeader(t *testing.T) {
	src := `local __sourceful_ftw_metadata = {
    id = "huawei",
    name = "Huawei SUN2000",
    version = "2.3.1",
    protocols = { "modbus" },
    ports = { 502, 6607 },
}
DRIVER = __sourceful_ftw_metadata

DRIVER = {
  id = "huawei",
  connection_defaults = {
    port    = 502,
    unit_id = 1,
  },
}

DRIVER = __sourceful_ftw_metadata
`
	e := ParseCatalogSource(src)
	if !slices.Equal(e.Ports, []int{502, 6607}) {
		t.Fatalf("Ports = %v, want the header's 502 and 6607", e.Ports)
	}
	if got := e.DiscoveryPorts("modbus"); !slices.Equal(got, []int{502, 6607}) {
		t.Fatalf("DiscoveryPorts = %v, want 502 and 6607", got)
	}
}

func TestDiscoveryPorts(t *testing.T) {
	for name, tc := range map[string]struct {
		entry    CatalogEntry
		protocol string
		want     []int
	}{
		"the ports it names": {
			CatalogEntry{Ports: []int{502, 1502}, ConnectionDefaults: map[string]any{"port": int64(502)}}, "modbus", []int{502, 1502}},
		"named ports decide, also when the default is another": {
			CatalogEntry{Ports: []int{6607}, ConnectionDefaults: map[string]any{"port": int64(502)}}, "modbus", []int{6607}},
		"a Modbus driver that names none is on its default port": {
			CatalogEntry{ConnectionDefaults: map[string]any{"port": int64(8899), "unit_id": int64(1)}}, "modbus", []int{8899}},
		"a Modbus driver that says nothing is on 502": {
			CatalogEntry{}, "modbus", []int{502}},
		"a default that is no port is 502": {
			CatalogEntry{ConnectionDefaults: map[string]any{"port": "auto"}}, "modbus", []int{502}},
		"the protocol's name in any case": {
			CatalogEntry{}, "Modbus", []int{502}},
		"another protocol names no port unless the driver does": {
			CatalogEntry{ConnectionDefaults: map[string]any{"port": int64(80)}}, "http", nil},
		"another protocol with ports of its own": {
			CatalogEntry{Ports: []int{80, 8080}}, "http", []int{80, 8080}},
	} {
		if got := tc.entry.DiscoveryPorts(tc.protocol); !slices.Equal(got, tc.want) {
			t.Errorf("%s: DiscoveryPorts(%q) = %v, want %v", name, tc.protocol, got, tc.want)
		}
	}
}
