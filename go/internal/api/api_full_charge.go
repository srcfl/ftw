package api

import (
	"time"

	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/fullcharge"
)

// fullChargeStatus is full_charge in GET /api/status: the batteries with "Full
// charge at least every" set (batteries.<name>.full_charge_days), when each was
// last full, when the next is due, and the planned hours with what they are
// estimated to cost. The setting itself is saved with the config.
func (s *Server) fullChargeStatus(mode control.Mode, now time.Time) []fullcharge.Status {
	if s.deps.FullCharge == nil {
		return nil
	}
	return s.deps.FullCharge.Status(now, s.deps.MPC != nil && !s.bandsReleased() && mode.IsPlannerMode())
}
