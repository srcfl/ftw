package heatrun

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/srcfl/ftw/go/internal/drivercontrol"
	"github.com/srcfl/ftw/go/internal/drivers"
)

// HoldsWriter writes through the same holds an operator's control request
// uses, so the two share one lock and one expiry and neither can expire into
// a default that undoes the other.
type HoldsWriter struct {
	Holds *drivercontrol.Holds
	// Control is the declared control, read for whether the driver can
	// release it alone. Nil, or a control it does not know, is held by itself.
	Control func(driver, control string) (drivers.CatalogControl, bool)
}

func (w HoldsWriter) command(driver, control string) drivercontrol.Command {
	cmd := drivercontrol.Command{Control: control}
	if w.Control != nil {
		if c, ok := w.Control(driver, control); ok {
			cmd.Release = c.ReleasePayload()
		}
	}
	return cmd
}

// Hold sends the value the way POST /api/drivers/{name}/control does.
func (w HoldsWriter) Hold(ctx context.Context, driver, control string, value float64, d time.Duration) (int64, error) {
	body, err := json.Marshal(map[string]any{"action": control, "value": value, "offset": value})
	if err != nil {
		return 0, err
	}
	cmd := w.command(driver, control)
	cmd.Value, cmd.Body = value, body
	var (
		exp  int64
		sent error
	)
	w.Holds.Send(ctx, driver, cmd, d, func(h drivercontrol.Hold, err error) {
		exp, sent = h.ExpiresAt, err
	})
	if sent == nil && exp == 0 {
		return 0, errors.New("the hold was not armed")
	}
	return exp, sent
}

// Active is when the control's hold ends, if it is held now.
func (w HoldsWriter) Active(driver, control string) (int64, bool) {
	for _, h := range w.Holds.All(driver) {
		if h.Control == control {
			return h.ExpiresAt, true
		}
	}
	return 0, false
}

// Displaces is the driver's other held controls that holding this one ends.
func (w HoldsWriter) Displaces(driver, control string) []string {
	cmd := w.command(driver, control)
	var out []string
	for _, h := range w.Holds.All(driver) {
		if h.Control != control && !h.Together(cmd) {
			out = append(out, h.Control)
		}
	}
	return out
}

// Release ends the control's hold. The driver's other holds stay when it can
// release this one alone.
func (w HoldsWriter) Release(ctx context.Context, driver, control string) error {
	return w.Holds.Release(ctx, driver, control)
}
