// Stand-in for modernc.org/sqlite in the Homey wasm build only.
// modernc.org/libc has no wasm port, and internal/state imports the driver
// for its error and backup types. homey/go.work swaps this in; the native
// build never sees it.
module modernc.org/sqlite

go 1.26.0
