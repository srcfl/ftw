package drivers

import (
	"os"
	"reflect"
	"sync"
	"time"
)

// The catalog is read on hot paths: /api/status asks it which configured
// drivers are V2X on every call, once a second while a page or the site rig
// watches. Parsing a driver's DRIVER table takes dozens of regular
// expressions, so the whole drivers directory cost tens of milliseconds per
// call. A file whose size and modification time are unchanged parses to
// the same entry, so the entry is kept and handed out as a deep copy.

// catalogCacheSettle is how old a file's modification time must be before
// its entry is kept. A write within the clock's resolution of the one
// before it can keep the same time and size; a file this old has settled.
const catalogCacheSettle = 2 * time.Second

// catalogCacheMax bounds the cache. Past it the cache starts over.
const catalogCacheMax = 1024

type catalogCached struct {
	size    int64
	modNano int64
	entry   CatalogEntry
}

var catalogCache struct {
	sync.Mutex
	m map[string]catalogCached
}

// parseCatalogEntryInfo is parseCatalogEntry for a file whose Lstat info
// the caller already has. Only regular files are kept: a link's own time
// says nothing about its target.
func parseCatalogEntryInfo(path string, info os.FileInfo) (CatalogEntry, error) {
	if info == nil || !info.Mode().IsRegular() {
		return parseCatalogEntry(path)
	}
	size, mod := info.Size(), info.ModTime()
	catalogCache.Lock()
	c, ok := catalogCache.m[path]
	catalogCache.Unlock()
	if ok && c.size == size && c.modNano == mod.UnixNano() {
		return cloneCatalogEntry(c.entry), nil
	}
	entry, err := parseCatalogEntry(path)
	if err != nil || time.Since(mod) < catalogCacheSettle {
		return entry, err
	}
	// The file may have changed between the stat and the read; check that
	// what was read is still what the stat described before keeping it.
	if now, err := os.Lstat(path); err != nil || now.Size() != size || !now.ModTime().Equal(mod) {
		return entry, nil
	}
	catalogCache.Lock()
	if catalogCache.m == nil || len(catalogCache.m) >= catalogCacheMax {
		catalogCache.m = make(map[string]catalogCached)
	}
	catalogCache.m[path] = catalogCached{size: size, modNano: mod.UnixNano(), entry: cloneCatalogEntry(entry)}
	catalogCache.Unlock()
	return entry, nil
}

// cloneCatalogEntry copies e with no slice, map or pointer shared, so a
// caller may change what it gets without changing the cache.
func cloneCatalogEntry(e CatalogEntry) CatalogEntry {
	return deepCopyValue(reflect.ValueOf(e)).Interface().(CatalogEntry)
}

func deepCopyValue(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return v
		}
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(deepCopyValue(v.Elem()))
		return out
	case reflect.Slice:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := 0; i < v.Len(); i++ {
			out.Index(i).Set(deepCopyValue(v.Index(i)))
		}
		return out
	case reflect.Map:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		iter := v.MapRange()
		for iter.Next() {
			out.SetMapIndex(iter.Key(), deepCopyValue(iter.Value()))
		}
		return out
	case reflect.Interface:
		if v.IsNil() {
			return v
		}
		out := reflect.New(v.Type()).Elem()
		out.Set(deepCopyValue(v.Elem()))
		return out
	case reflect.Struct:
		out := reflect.New(v.Type()).Elem()
		out.Set(v) // unexported fields too; the test keeps them free of references
		for i := 0; i < v.NumField(); i++ {
			if f := out.Field(i); f.CanSet() {
				f.Set(deepCopyValue(v.Field(i)))
			}
		}
		return out
	default:
		return v
	}
}
