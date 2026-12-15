//go:build !linux

package nearby

import "log/slog"

// SystemRadio is nil where there is no BlueZ to speak to: the box is then
// set up from its page, as before.
func SystemRadio(*slog.Logger, bool, string) Radio { return nil }
