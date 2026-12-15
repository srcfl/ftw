package config

import (
	"fmt"
	"net/url"
	"strings"
)

const (
	DefaultStandbyPollIntervalS  = 15
	DefaultStandbyFailoverAfterS = 180
	DefaultStandbyRecoverAfterS  = 30
	DefaultStandbyProbeTimeoutS  = 5

	StandbyTakeoverManual = "manual"
	StandbyTakeoverAuto   = "auto"
)

// Standby configures a secondary FTW box to boot fail-closed in passive
// standby while a primary box is healthy on the LAN, and take over actuation
// when the primary is unreachable or has lost all drivers for FailoverAfterS
// seconds.
type Standby struct {
	Enabled        bool   `yaml:"enabled" json:"enabled"`
	PrimaryURL     string `yaml:"primary_url" json:"primary_url"`
	TakeoverMode   string `yaml:"takeover_mode,omitempty" json:"takeover_mode,omitempty"`
	PollIntervalS  int    `yaml:"poll_interval_s,omitempty" json:"poll_interval_s,omitempty"`
	FailoverAfterS int    `yaml:"failover_after_s,omitempty" json:"failover_after_s,omitempty"`
	RecoverAfterS  int    `yaml:"recover_after_s,omitempty" json:"recover_after_s,omitempty"`
	ProbeTimeoutS  int    `yaml:"probe_timeout_s,omitempty" json:"probe_timeout_s,omitempty"`
}

// EffectiveTakeoverMode returns the configured takeover mode or the safe
// default ("manual").
func (s *Standby) EffectiveTakeoverMode() string {
	if s == nil || strings.TrimSpace(s.TakeoverMode) == "" {
		return StandbyTakeoverManual
	}
	return strings.ToLower(strings.TrimSpace(s.TakeoverMode))
}

// EffectivePollIntervalS returns the configured poll interval or the default.
func (s *Standby) EffectivePollIntervalS() int {
	if s == nil || s.PollIntervalS == 0 {
		return DefaultStandbyPollIntervalS
	}
	return s.PollIntervalS
}

// EffectiveFailoverAfterS returns the configured failover delay or the default.
func (s *Standby) EffectiveFailoverAfterS() int {
	if s == nil || s.FailoverAfterS == 0 {
		return DefaultStandbyFailoverAfterS
	}
	return s.FailoverAfterS
}

// EffectiveRecoverAfterS returns the configured recovery delay or the default.
func (s *Standby) EffectiveRecoverAfterS() int {
	if s == nil || s.RecoverAfterS == 0 {
		return DefaultStandbyRecoverAfterS
	}
	return s.RecoverAfterS
}

// EffectiveProbeTimeoutS returns the configured HTTP probe timeout or the default.
func (s *Standby) EffectiveProbeTimeoutS() int {
	if s == nil || s.ProbeTimeoutS == 0 {
		return DefaultStandbyProbeTimeoutS
	}
	return s.ProbeTimeoutS
}

// Validate checks standby configuration when enabled.
func (s *Standby) Validate() error {
	if s == nil || !s.Enabled {
		return nil
	}
	rawURL := strings.TrimSpace(s.PrimaryURL)
	if rawURL == "" {
		return fmt.Errorf("standby.primary_url is required when standby.enabled is true")
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("standby.primary_url must be an http:// or https:// URL with a host, got %q", s.PrimaryURL)
	}
	mode := s.EffectiveTakeoverMode()
	if mode != StandbyTakeoverManual && mode != StandbyTakeoverAuto {
		return fmt.Errorf("standby.takeover_mode must be %q or %q, got %q", StandbyTakeoverManual, StandbyTakeoverAuto, s.TakeoverMode)
	}
	poll := s.EffectivePollIntervalS()
	if poll < 5 || poll > 300 {
		return fmt.Errorf("standby.poll_interval_s must be between 5 and 300, got %d", poll)
	}
	failover := s.EffectiveFailoverAfterS()
	if failover < 30 || failover > 3600 {
		return fmt.Errorf("standby.failover_after_s must be between 30 and 3600, got %d", failover)
	}
	if failover < poll {
		return fmt.Errorf("standby.failover_after_s (%d) must be >= standby.poll_interval_s (%d)", failover, poll)
	}
	recoverS := s.EffectiveRecoverAfterS()
	if recoverS < 5 || recoverS > 600 {
		return fmt.Errorf("standby.recover_after_s must be between 5 and 600, got %d", recoverS)
	}
	if recoverS < poll {
		return fmt.Errorf("standby.recover_after_s (%d) must be >= standby.poll_interval_s (%d)", recoverS, poll)
	}
	timeout := s.EffectiveProbeTimeoutS()
	if timeout < 1 || timeout > 30 {
		return fmt.Errorf("standby.probe_timeout_s must be between 1 and 30, got %d", timeout)
	}
	if timeout > poll {
		return fmt.Errorf("standby.probe_timeout_s (%d) must be <= standby.poll_interval_s (%d)", timeout, poll)
	}
	return nil
}
