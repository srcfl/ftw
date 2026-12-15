package state

import "errors"

// diskAvail is unsupported in WebAssembly (cmd/ftw-homey); the caller treats
// an error as "unknown" and proceeds, as on Windows.
func diskAvail(dir string) (int64, error) {
	return 0, errors.New("diskAvail: unsupported on wasm")
}
