package drivers

import (
	"encoding/json"
	"slices"
	"testing"
)

// A driver names the Modbus Unit IDs its device may answer on, so a look at
// the network asks it on each: an SMA is on 3 from the factory and on 1
// where an installer put it there.
func TestParseCatalogSourceReadsTheUnitIDsADriverNames(t *testing.T) {
	for name, tc := range map[string]struct {
		driver string
		want   []int
	}{
		"two":                {"  unit_ids = { 1, 3 },\n", []int{1, 3}},
		"in the order named": {"  unit_ids = { 3, 1 },\n", []int{3, 1}},
		"on several lines":   {"  unit_ids = {\n    1,\n    3,\n  },\n", []int{1, 3}},
		"none named":         {"", nil},
		"an empty table":     {"  unit_ids = {},\n", nil},
		"each once":          {"  unit_ids = { 3, 3, 1 },\n", []int{3, 1}},
		"only Unit IDs":      {"  unit_ids = { 0, 3, 256, \"1\", x },\n", []int{3}},
		// The Unit ID a driver is set up with is not a list of them.
		"the default is no list": {"  connection_defaults = { port = 502, unit_id = 3 },\n", nil},
		"beside the ports":       {"  ports = { 502, 6607 },\n  unit_ids = { 1, 247 },\n", []int{1, 247}},
	} {
		src := "DRIVER = {\n  id = \"x\",\n  protocols = { \"modbus\" },\n" + tc.driver + "}\n"
		if got := ParseCatalogSource(src).UnitIDs; !slices.Equal(got, tc.want) {
			t.Errorf("%s: UnitIDs = %v, want %v", name, got, tc.want)
		}
	}
}

// The signed channel's file carries its metadata in a generated header, and
// that header is all Core reads of it. Unit IDs written there count.
func TestParseCatalogSourceReadsUnitIDsFromASignedHeader(t *testing.T) {
	src := `local __sourceful_ftw_metadata = {
    id = "sma",
    name = "SMA hybrid inverter",
    version = "2.3.1",
    protocols = { "modbus" },
    unit_ids = { 1, 3 },
}
DRIVER = __sourceful_ftw_metadata

DRIVER = {
  id = "sma",
  connection_defaults = {
    port    = 502,
    unit_id = 3,
  },
}

DRIVER = __sourceful_ftw_metadata
`
	e := ParseCatalogSource(src)
	if got := e.DiscoveryUnitIDs(); !slices.Equal(got, []int{1, 3}) {
		t.Fatalf("DiscoveryUnitIDs = %v, want the header's 1 and 3", got)
	}
}

func TestDiscoveryUnitIDs(t *testing.T) {
	for name, tc := range map[string]struct {
		entry CatalogEntry
		want  []int
	}{
		"the Unit IDs it names": {
			CatalogEntry{UnitIDs: []int{1, 3}, ConnectionDefaults: map[string]any{"unit_id": int64(3)}}, []int{1, 3}},
		"a driver that names none is on the one it is set up with": {
			CatalogEntry{ConnectionDefaults: map[string]any{"port": int64(502), "unit_id": int64(100)}}, []int{100}},
		"a driver that says nothing is on 1": {
			CatalogEntry{}, []int{1}},
		"a default that is no Unit ID is 1": {
			CatalogEntry{ConnectionDefaults: map[string]any{"unit_id": int64(0)}}, []int{1}},
		"a default past the last Unit ID is 1": {
			CatalogEntry{ConnectionDefaults: map[string]any{"unit_id": int64(300)}}, []int{1}},
		"a default that came as JSON": {
			CatalogEntry{ConnectionDefaults: map[string]any{"unit_id": float64(247)}}, []int{247}},
	} {
		if got := tc.entry.DiscoveryUnitIDs(); !slices.Equal(got, tc.want) {
			t.Errorf("%s: DiscoveryUnitIDs = %v, want %v", name, got, tc.want)
		}
	}
}

// The signed channel's metadata is a catalog entry sent as JSON. It names
// the same Unit IDs for a look as the driver's file does.
func TestDiscoveryUnitIDsOfAnEntryThatCameAsJSON(t *testing.T) {
	for doc, want := range map[string][]int{
		`{"id":"sma","protocols":["modbus"],"unit_ids":[1,3]}`:                          {1, 3},
		`{"id":"victron","protocols":["modbus"],"connection_defaults":{"unit_id":100}}`: {100},
		`{"id":"plain","protocols":["modbus"]}`:                                         {1},
	} {
		var e CatalogEntry
		if err := json.Unmarshal([]byte(doc), &e); err != nil {
			t.Fatal(err)
		}
		if got := e.DiscoveryUnitIDs(); !slices.Equal(got, want) {
			t.Errorf("%s: DiscoveryUnitIDs = %v, want %v", doc, got, want)
		}
	}
}
