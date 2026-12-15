// Package sitelogic holds FTW's control decisions as functions of plain
// values. It has no I/O, no clock (now is always an argument), no
// goroutines, no locks and no logging: callers read their own telemetry,
// hold their own locks, and log what the functions return.
//
// The box (cmd/ftw, through internal/control), the Homey app (cmd/ftw-homey,
// js/wasm) and TinyGo builds for the ESP32 (cmd/ftw-logic) share it. To keep
// it buildable with TinyGo it imports only the standard library packages
// listed in boundary_test.go and internal/socfloor.
package sitelogic
