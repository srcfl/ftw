package drivers

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func resetCatalogCache() {
	catalogCache.Lock()
	catalogCache.m = nil
	catalogCache.Unlock()
}

// The bundled drivers read through the cache match a fresh parse, on the
// first scan and on every later one.
func TestCatalogCacheMatchesFreshParse(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "drivers")
	if _, err := os.Stat(filepath.Join(dir, "sungrow.lua")); err != nil {
		t.Skip("bundled drivers missing: run make drivers")
	}
	resetCatalogCache()
	for scan := 0; scan < 3; scan++ {
		entries, err := LoadCatalog(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) < 10 {
			t.Fatalf("scan %d: %d entries", scan, len(entries))
		}
		for _, e := range entries {
			fresh, err := parseCatalogEntry(filepath.Join(dir, e.Filename))
			if err != nil {
				t.Fatal(err)
			}
			fresh.Path, fresh.Filename, fresh.Source = e.Path, e.Filename, e.Source
			if !reflect.DeepEqual(e, fresh) {
				t.Fatalf("scan %d: %s differs from a fresh parse", scan, e.Filename)
			}
		}
	}
}

const cacheTestDriver = `DRIVER = {
  id = "cache-test",
  name = "Cache test",
  version = "1.0.0",
  protocols = { "modbus" },
  capabilities = { "meter" },
  connection_defaults = { port = 502, unit_id = 1 },
}
`

// A changed file is parsed again; one the caller changes is not changed in
// the cache.
func TestCatalogCacheFollowsFileAndIsolatesCallers(t *testing.T) {
	resetCatalogCache()
	dir := t.TempDir()
	path := filepath.Join(dir, "cache_test.lua")
	old := time.Now().Add(-time.Hour)
	write := func(src string, mod time.Time) {
		t.Helper()
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	load := func() CatalogEntry {
		t.Helper()
		entries, err := LoadCatalog(dir)
		if err != nil || len(entries) != 1 {
			t.Fatalf("entries %v, err %v", entries, err)
		}
		return entries[0]
	}

	write(cacheTestDriver, old)
	first := load()
	if first.Version != "1.0.0" || first.ConnectionDefaults["port"] != int64(502) {
		t.Fatalf("first parse: %+v", first)
	}
	first.Capabilities[0] = "battery"
	first.Protocols = append(first.Protocols[:0], "http")
	first.ConnectionDefaults["port"] = int64(1)
	again := load()
	if again.Capabilities[0] != "meter" || again.Protocols[0] != "modbus" || again.ConnectionDefaults["port"] != int64(502) {
		t.Fatalf("a caller's change reached the cache: %+v", again)
	}

	// Same size, a later time: parsed again.
	write(replaceOnce(cacheTestDriver, "1.0.0", "1.0.1"), old.Add(time.Second))
	if got := load().Version; got != "1.0.1" {
		t.Fatalf("version after edit = %q, want 1.0.1", got)
	}
	// A file written just now is not kept, so a second write in the same
	// clock tick is still seen.
	now := time.Now()
	write(replaceOnce(cacheTestDriver, "1.0.0", "1.0.2"), now)
	load()
	write(replaceOnce(cacheTestDriver, "1.0.0", "1.0.3"), now)
	if got := load().Version; got != "1.0.3" {
		t.Fatalf("version after a second write in one tick = %q, want 1.0.3", got)
	}
}

func replaceOnce(s, old, new string) string {
	for i := 0; i+len(old) <= len(s); i++ {
		if s[i:i+len(old)] == old {
			return s[:i] + new + s[i+len(old):]
		}
	}
	return s
}

// cloneCatalogEntry copies exported fields only; an unexported field of a
// reference type would be shared between the cache and its callers.
func TestCatalogEntryHasNoUnexportedReferences(t *testing.T) {
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type, string)
	walk = func(typ reflect.Type, path string) {
		if seen[typ] {
			return
		}
		seen[typ] = true
		switch typ.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array:
			walk(typ.Elem(), path+"[]")
		case reflect.Map:
			walk(typ.Key(), path+"{key}")
			walk(typ.Elem(), path+"{}")
		case reflect.Struct:
			for i := 0; i < typ.NumField(); i++ {
				f := typ.Field(i)
				if !f.IsExported() {
					switch f.Type.Kind() {
					case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface, reflect.Chan, reflect.Func, reflect.Struct, reflect.Array:
						t.Errorf("%s.%s is unexported and of kind %s", path, f.Name, f.Type.Kind())
					}
					continue
				}
				walk(f.Type, path+"."+f.Name)
			}
		}
	}
	walk(reflect.TypeOf(CatalogEntry{}), "CatalogEntry")
}

// BenchmarkLoadCatalogBundled scans the bundled drivers as /api/status does
// on every call; the uncached run is what every call cost before the cache.
func BenchmarkLoadCatalogBundled(b *testing.B) {
	dir := filepath.Join("..", "..", "..", "drivers")
	if _, err := os.Stat(filepath.Join(dir, "sungrow.lua")); err != nil {
		b.Skip("bundled drivers missing: run make drivers")
	}
	for _, cached := range []bool{false, true} {
		name := "uncached"
		if cached {
			name = "cached"
		}
		b.Run(name, func(b *testing.B) {
			resetCatalogCache()
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if !cached {
					resetCatalogCache()
				}
				if _, err := LoadCatalog(dir); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
