package telemetry

import "time"

type DriverPowerReading struct {
	Kind       DerType
	Watts      float64
	ObservedAt time.Time
}

// FreshDriverObservations returns readings produced by a live driver after
// the caller's start boundary. It omits cached values from a previous
// generation or a driver whose latest poll failed.
func (s *Store) FreshDriverObservations(driver string, since time.Time) ([]DriverPowerReading, []MetricSnapshot) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	health := s.health[driver]
	if !health.TelemetryLive() || health.LastReadFailed() || health.LastSuccess == nil ||
		health.LastSuccess.Before(since) {
		return nil, nil
	}
	var power []DriverPowerReading
	for _, kind := range allDerTypes {
		reading := s.readings[key(driver, kind)]
		if reading != nil && !reading.UpdatedAt.Before(since) {
			power = append(power, DriverPowerReading{Kind: kind, Watts: reading.RawW, ObservedAt: reading.UpdatedAt})
		}
	}
	latest := s.LatestMetricsByDriver(driver)
	metrics := latest[:0]
	for _, m := range latest {
		if !m.UpdatedAt.Before(since) {
			metrics = append(metrics, m)
		}
	}
	return power, metrics
}
