//go:build !ftw_modbus_only

package modbus

import (
	"errors"

	sv "github.com/simonvetter/modbus"
)

// isSVRequestTimeout reports simonvetter's own request-timeout sentinel
// (see isTransportError).
func isSVRequestTimeout(err error) bool {
	return errors.Is(err, sv.ErrRequestTimedOut)
}
