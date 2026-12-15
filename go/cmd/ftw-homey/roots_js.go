//go:build js && wasm && !ftw_modbus_only

package main

import (
	"crypto/x509"
	"syscall/js"
)

// installRoots gives crypto/x509 Node's CA store, used when the host's file
// system has no system roots for Go to read.
func installRoots(pems js.Value) {
	if pems.Type() != js.TypeObject {
		return
	}
	pool := x509.NewCertPool()
	n := 0
	for i := 0; i < pems.Length(); i++ {
		if pool.AppendCertsFromPEM([]byte(pems.Index(i).String())) {
			n++
		}
	}
	if n > 0 {
		x509.SetFallbackRoots(pool)
	}
}
