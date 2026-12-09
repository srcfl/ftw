package main

import (
	"context"
	"os"
	"path/filepath"
	"time"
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

// leaseTimes reads when NetworkManager's DHCP server for the box's network
// last gave out an address: the newest of its lease files that holds one.
// Zero when it has none or the files cannot be read.
func leaseTimes(dir string) func() time.Time {
	return func() time.Time {
		files, _ := filepath.Glob(filepath.Join(dir, "dnsmasq-*.leases"))
		var last time.Time
		for _, f := range files {
			st, err := os.Stat(f)
			if err != nil || st.Size() == 0 {
				continue
			}
			if st.ModTime().After(last) {
				last = st.ModTime()
			}
		}
		return last
	}
}
