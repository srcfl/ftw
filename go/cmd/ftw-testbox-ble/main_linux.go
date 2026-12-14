//go:build linux

// Command ftw-testbox-ble lets a computer beside a test box reset it, and
// take its Wi-Fi away or give it back, over Bluetooth, so the box is in
// reach whatever its network. It exists only on a test box: scripts/testbox.sh
// installs it there with the scripts it runs, and no release carries it.
//
// It adds one GATT service beside Core's, on its own D-Bus connection, and
// puts nothing on the air of its own: a computer finds the box by Core's
// advertisement and then sees this service too. The control characteristic
// takes one command, as text: "reset", "online" or "offline <minutes>". The
// status characteristic reads what the last command did. A write is answered
// at once and the command runs after; one runs at a time.
//
// Anyone in Bluetooth range can send a command, with no pairing, which is
// why this is for a test box alone: every command first checks the box's
// /etc/ftw-testbox, which only scripts/testbox.sh writes.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
)

const (
	bluezName    = "org.bluez"
	ifaceManager = "org.freedesktop.DBus.ObjectManager"
	ifaceGattMgr = "org.bluez.GattManager1"
	ifaceService = "org.bluez.GattService1"
	ifaceChar    = "org.bluez.GattCharacteristic1"
	errFailed    = "org.bluez.Error.Failed"
	errBusy      = "org.bluez.Error.InProgress"

	serviceUUID = "7b1f00f0-6c5e-4f2a-9d3b-f7a2e5c40b17"
	controlUUID = "7b1f00f1-6c5e-4f2a-9d3b-f7a2e5c40b17"
	statusUUID  = "7b1f00f2-6c5e-4f2a-9d3b-f7a2e5c40b17"

	appPath     = dbus.ObjectPath("/energy/ftw/testbox")
	servicePath = appPath + "/service0"
	controlPath = servicePath + "/control"
	statusPath  = servicePath + "/status"

	marker  = "/etc/ftw-testbox"
	scripts = "/usr/local/lib/ftw-testbox"
	// A reset waits for FTW Cloud and for Core; nothing takes longer.
	commandPatience = 4 * time.Minute
)

type box struct {
	mu      sync.Mutex
	running bool
	status  string
}

func (b *box) say(format string, args ...any) {
	line := fmt.Sprintf(time.Now().Format("15:04:05")+" "+format, args...)
	log.Print(line)
	b.mu.Lock()
	b.status = line
	b.mu.Unlock()
}

// command turns what was written into the script to run and its argument.
func command(text string) (script, arg string, err error) {
	words := strings.Fields(strings.ToLower(strings.TrimSpace(text)))
	switch {
	case len(words) == 1 && (words[0] == "reset" || words[0] == "online"):
		return words[0], "", nil
	case len(words) == 2 && words[0] == "offline":
		minutes, err := strconv.Atoi(words[1])
		if err != nil || minutes < 1 || minutes > 240 {
			return "", "", errors.New("offline takes 1 to 240 minutes")
		}
		return "offline", words[1], nil
	case len(words) == 1 && words[0] == "offline":
		return "offline", "10", nil
	}
	return "", "", fmt.Errorf("unknown command %q: reset, online or offline <minutes>", text)
}

func (b *box) write(value []byte, _ map[string]dbus.Variant) *dbus.Error {
	script, arg, err := command(string(value))
	if err != nil {
		b.say("refused: %v", err)
		return dbus.NewError(errFailed, []any{err.Error()})
	}
	b.mu.Lock()
	if b.running {
		b.mu.Unlock()
		return dbus.NewError(errBusy, []any{"a command is running"})
	}
	b.running = true
	b.mu.Unlock()
	b.say("%s: started", script)
	go b.run(script, arg)
	return nil
}

func (b *box) run(script, arg string) {
	defer func() {
		b.mu.Lock()
		b.running = false
		b.mu.Unlock()
	}()
	if _, err := os.Stat(marker); err != nil {
		b.say("%s: refused, %s is missing: this is not a test box", script, marker)
		return
	}
	ctx, done := context.WithTimeout(context.Background(), commandPatience)
	defer done()
	args := []string{scripts + "/" + script + ".sh"}
	if arg != "" {
		args = append(args, arg)
	}
	cmd := exec.CommandContext(ctx, "/bin/bash", args...)
	out, err := cmd.CombinedOutput()
	last := lastLine(string(out))
	if err != nil {
		b.say("%s: failed (%v) %s", script, err, last)
		return
	}
	b.say("%s: done %s", script, last)
}

func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

func (b *box) read(_ map[string]dbus.Variant) ([]byte, *dbus.Error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	status := b.status
	if b.running {
		status += " (running)"
	}
	if len(status) > 500 {
		status = status[:500]
	}
	return []byte(status), nil
}

func objects() map[dbus.ObjectPath]map[string]map[string]dbus.Variant {
	return map[dbus.ObjectPath]map[string]map[string]dbus.Variant{
		servicePath: {ifaceService: {
			"UUID":    dbus.MakeVariant(serviceUUID),
			"Primary": dbus.MakeVariant(true),
		}},
		controlPath: {ifaceChar: {
			"UUID":    dbus.MakeVariant(controlUUID),
			"Service": dbus.MakeVariant(servicePath),
			"Flags":   dbus.MakeVariant([]string{"write"}),
		}},
		statusPath: {ifaceChar: {
			"UUID":    dbus.MakeVariant(statusUUID),
			"Service": dbus.MakeVariant(servicePath),
			"Flags":   dbus.MakeVariant([]string{"read"}),
		}},
	}
}

func export(conn *dbus.Conn, b *box) error {
	manager := map[string]any{"GetManagedObjects": func() (map[dbus.ObjectPath]map[string]map[string]dbus.Variant, *dbus.Error) {
		return objects(), nil
	}}
	if err := conn.ExportMethodTable(manager, appPath, ifaceManager); err != nil {
		return err
	}
	for path, ifaces := range objects() {
		props := prop.Map{}
		for iface, values := range ifaces {
			props[iface] = map[string]*prop.Prop{}
			for name, value := range values {
				props[iface][name] = &prop.Prop{Value: value.Value(), Emit: prop.EmitFalse}
			}
		}
		if _, err := prop.Export(conn, path, props); err != nil {
			return err
		}
	}
	if err := conn.ExportMethodTable(map[string]any{"WriteValue": b.write}, controlPath, ifaceChar); err != nil {
		return err
	}
	return conn.ExportMethodTable(map[string]any{"ReadValue": b.read}, statusPath, ifaceChar)
}

// adapter is the first Bluetooth adapter that serves GATT.
func adapter(conn *dbus.Conn) (dbus.ObjectPath, error) {
	var managed map[dbus.ObjectPath]map[string]map[string]dbus.Variant
	if err := conn.Object(bluezName, "/").Call(ifaceManager+".GetManagedObjects", 0).Store(&managed); err != nil {
		return "", err
	}
	for path, ifaces := range managed {
		if _, ok := ifaces[ifaceGattMgr]; ok {
			return path, nil
		}
	}
	return "", errors.New("no Bluetooth adapter serves GATT")
}

// serve registers the service with BlueZ and holds it until BlueZ goes away
// or the program is told to stop.
func serve(ctx context.Context, b *box) error {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := export(conn, b); err != nil {
		return err
	}
	signals := make(chan *dbus.Signal, 8)
	conn.Signal(signals)
	if err := conn.AddMatchSignal(dbus.WithMatchInterface("org.freedesktop.DBus"),
		dbus.WithMatchMember("NameOwnerChanged"), dbus.WithMatchArg(0, bluezName)); err != nil {
		return err
	}
	where, err := adapter(conn)
	if err != nil {
		return err
	}
	call := conn.Object(bluezName, where).Call(ifaceGattMgr+".RegisterApplication", 0, appPath, map[string]dbus.Variant{})
	if call.Err != nil {
		return fmt.Errorf("RegisterApplication: %w", call.Err)
	}
	log.Printf("on the air beside Core's service, on %s", where)
	for {
		select {
		case <-ctx.Done():
			conn.Object(bluezName, where).Call(ifaceGattMgr+".UnregisterApplication", 0, appPath)
			return nil
		case sig := <-signals:
			if sig != nil && len(sig.Body) == 3 {
				if now, _ := sig.Body[2].(string); now == "" {
					return errors.New("BlueZ stopped")
				}
			}
		}
	}
}

func main() {
	log.SetFlags(0)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	b := &box{status: "ready"}
	for {
		err := serve(ctx, b)
		if ctx.Err() != nil {
			return
		}
		log.Printf("not on the air: %v; again in 5 s", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}
