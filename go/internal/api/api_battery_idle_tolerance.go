package api

// batteryIdleToleranceStatus reports, for each live battery, the idle
// tolerance FTW judges an idle order by and where it came from, like
// battery_floors does for the minimum charge levels:
//
//	battery_idle_tolerance[driver] = {w, source, driver_w}
//
// source is "config" (batteries.<name>.idle_tolerance_w), "driver" (the
// driver's DRIVER.idle_tolerance_w) or "default" (Core's 100 W). driver_w is
// what the driver declares, or null, so Settings can show what a cleared
// setting falls back to.
func (s *Server) batteryIdleToleranceStatus() map[string]any {
	out := map[string]any{}
	for _, r := range s.deps.Tel.LiveBatteryReadings() {
		w, source, driverW := s.deps.Tel.BatteryIdleTolerance(r.Driver)
		row := map[string]any{"w": w, "source": source, "driver_w": nil}
		if driverW > 0 {
			row["driver_w"] = driverW
		}
		out[r.Driver] = row
	}
	return out
}
