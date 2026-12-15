//go:build js && wasm && ftw_modbus_only

package main

import "syscall/js"

// installRoots: a Modbus-only build makes no TLS connections, so it needs no
// CA store and links no crypto/x509.
func installRoots(js.Value) {}
