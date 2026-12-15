// Stand-in for github.com/parquet-go/parquet-go in the Homey wasm build only.
// internal/state reads legacy Parquet history with it; the Homey core never
// opens state, but the real module imports google.golang.org/protobuf, whose
// package init alone keeps about 2.3 MB of code in the wasm. homey/go.work
// swaps this in; the native build never sees it.
module github.com/parquet-go/parquet-go

go 1.26.0
