package main

import (
	"context"
	"os"
	"strings"
)

// wifiResetUnit resets the Wi-Fi chip as root. ftw-box-net may start this
// unit and no other (/etc/polkit-1/rules.d/50-ftw-box-net.rules).
const wifiResetUnit = "ftw-box-wifi-reset.service"

// StartUnit asks systemd to start a unit and returns once the job is queued.
func (n *nm) StartUnit(ctx context.Context, unit string) error {
	var job string
	return n.conn.Object("org.freedesktop.systemd1", "/org/freedesktop/systemd1").
		CallWithContext(ctx, "org.freedesktop.systemd1.Manager.StartUnit", 0, unit, "replace").Store(&job)
}

// arpClients reads the phones the kernel has talked to on the box's network
// (iface) from its ARP table, which any user may read: a phone that got an
// address asks the box for names at once. A power cut empties the table,
// where a lease file would survive it.
func arpClients(path, iface string) func() string {
	return func() string {
		data, err := os.ReadFile(path)
		if err != nil {
			return ""
		}
		var b strings.Builder
		for _, line := range strings.Split(string(data), "\n") {
			// IP address, HW type, Flags, HW address, Mask, Device
			f := strings.Fields(line)
			if len(f) < 6 || f[5] != iface || f[2] == "0x0" {
				continue
			}
			b.WriteString(f[0] + " " + f[3] + "\n")
		}
		return b.String()
	}
}
