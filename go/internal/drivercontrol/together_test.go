package drivercontrol

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/drivers"
)

// device is a driver with three controls that keeps what it was last told.
type device struct {
	mu       sync.Mutex
	gen      uint64
	log      []string
	fail     string // a command that contains this fails
	restored bool   // the registry has put the device on its default itself
}

func (d *device) SendWithGeneration(_ context.Context, _ string, body []byte) (uint64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fail != "" && strings.Contains(string(body), d.fail) {
		return d.gen, errors.New("no answer")
	}
	d.log = append(d.log, string(body))
	d.restored = false
	return d.gen, nil
}

func (d *device) ControlStatus(string) (drivers.DriverControlStatus, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return drivers.DriverControlStatus{Generation: d.gen, DefaultConfirmed: d.restored}, true
}

func (d *device) SendDefault(context.Context, string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.log = append(d.log, "default")
	return nil
}

func (d *device) sent() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return strings.Join(d.log, " ")
}

func hold(t *testing.T, h *Holds, control string, alone bool, d time.Duration) error {
	t.Helper()
	cmd := Command{Control: control, Value: 1.0, Body: []byte(control)}
	if alone {
		cmd.Release = []byte("-" + control)
	}
	var err error
	h.Send(context.Background(), "pump", cmd, d, func(_ Hold, e error) { err = e })
	return err
}

func heldNow(h *Holds) string {
	var out []string
	for _, x := range h.All("pump") {
		out = append(out, x.Control)
	}
	return strings.Join(out, " ")
}

func newPump() (*device, *Holds) {
	d := &device{gen: 1}
	return d, New(func() Registry { return d })
}

func expect(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: %q, want %q", what, got, want)
	}
}

func TestOneOfSeveralHoldsExpiresAlone(t *testing.T) {
	d, h := newPump()
	hold(t, h, "pause", true, 40*time.Millisecond)
	hold(t, h, "curve", true, time.Hour)
	hold(t, h, "water", true, time.Hour)
	expect(t, "held", heldNow(h), "water curve pause")
	for end := time.Now().Add(5 * time.Second); heldNow(h) != "water curve" && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	expect(t, "held after the pause", heldNow(h), "water curve")
	expect(t, "sent", d.sent(), "pause curve water -pause")

	if err := h.Release(context.Background(), "pump", "water"); err != nil {
		t.Fatal(err)
	}
	// The last one ends in the default, not in a release of its own.
	if err := h.Release(context.Background(), "pump", "curve"); err != nil {
		t.Fatal(err)
	}
	expect(t, "sent", d.sent(), "pause curve water -pause -water default")
	expect(t, "held", heldNow(h), "")
}

func TestRenewingOneHoldKeepsTheOthers(t *testing.T) {
	d, h := newPump()
	hold(t, h, "pause", true, time.Hour)
	hold(t, h, "curve", true, time.Hour)
	hold(t, h, "pause", true, time.Hour)
	expect(t, "held", heldNow(h), "pause curve")
	expect(t, "sent", d.sent(), "pause curve pause")
}

func TestAControlWithoutItsOwnReleaseIsHeldByItself(t *testing.T) {
	d, h := newPump()
	hold(t, h, "pause", true, time.Hour)
	hold(t, h, "curve", true, time.Hour)
	hold(t, h, "old", false, time.Hour)
	expect(t, "held", heldNow(h), "old")
	hold(t, h, "pause", true, time.Hour)
	expect(t, "held", heldNow(h), "pause")
	// The values the displaced holds left behind end with the last hold.
	if err := h.Release(context.Background(), "pump", "pause"); err != nil {
		t.Fatal(err)
	}
	expect(t, "sent", d.sent(), "pause curve old pause default")
}

func TestAFailedReleaseSendsTheDefaultForAll(t *testing.T) {
	d, h := newPump()
	hold(t, h, "pause", true, time.Hour)
	hold(t, h, "curve", true, time.Hour)
	d.fail = "-pause"
	if err := h.Release(context.Background(), "pump", "pause"); err != nil {
		t.Fatal(err)
	}
	expect(t, "held", heldNow(h), "")
	expect(t, "sent", d.sent(), "pause curve default")
}

// A command that fails while other controls are held must not leave their
// values on the device with nothing to end them, and must not write the
// default twice when the registry has sent it.
func TestAFailedCommandEndsTheOtherHolds(t *testing.T) {
	for _, restored := range []bool{false, true} {
		d, h := newPump()
		hold(t, h, "pause", true, time.Hour)
		d.fail, d.restored = "curve", restored
		if err := hold(t, h, "curve", true, time.Hour); err == nil {
			t.Fatal("the command did not fail")
		}
		expect(t, "held", heldNow(h), "")
		want := "pause default"
		if restored {
			want = "pause"
		}
		expect(t, "sent", d.sent(), want)
	}
}

func TestSendDefaultEndsEveryHold(t *testing.T) {
	d, h := newPump()
	hold(t, h, "pause", true, time.Hour)
	hold(t, h, "curve", true, time.Hour)
	if err := h.SendDefault(context.Background(), "pump"); err != nil {
		t.Fatal(err)
	}
	expect(t, "held", heldNow(h), "")
	expect(t, "sent", d.sent(), "pause curve default")
}

func TestReleasingAControlThatIsNotHeldSendsNothing(t *testing.T) {
	d, h := newPump()
	hold(t, h, "pause", true, time.Hour)
	if err := h.Release(context.Background(), "pump", "curve"); err != nil {
		t.Fatal(err)
	}
	expect(t, "held", heldNow(h), "pause")
	expect(t, "sent", d.sent(), "pause")
}

func TestARestartedDriverKeepsNoHold(t *testing.T) {
	d, h := newPump()
	hold(t, h, "pause", true, time.Hour)
	hold(t, h, "curve", true, time.Hour)
	d.gen = 2
	expect(t, "held", heldNow(h), "")
	hold(t, h, "water", true, time.Hour)
	expect(t, "held", heldNow(h), "water")
	expect(t, "sent", d.sent(), "pause curve water")
}
