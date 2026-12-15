// Stand-in for github.com/goburrow/serial in the Homey wasm build only.
// The real module has no js/wasm port; internal/drivers (serial capability)
// and github.com/simonvetter/modbus (RTU) import it. homey/go.work swaps
// this in; the native build never sees it.
module github.com/goburrow/serial

go 1.26.0
