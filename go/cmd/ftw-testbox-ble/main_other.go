//go:build !linux

// Command ftw-testbox-ble runs on a Linux test box only; see main_linux.go.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "ftw-testbox-ble runs on a Linux test box, with BlueZ")
	os.Exit(2)
}
