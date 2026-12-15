package config

import (
	"strings"
	"testing"
)

func TestStandbyValidate(t *testing.T) {
	var nilStandby *Standby
	if err := nilStandby.Validate(); err != nil {
		t.Fatalf("nil standby should validate: %v", err)
	}
	if err := (&Standby{Enabled: false}).Validate(); err != nil {
		t.Fatalf("disabled standby should validate: %v", err)
	}

	valid := &Standby{
		Enabled:    true,
		PrimaryURL: "http://fortytwo.local:8080",
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("minimal valid standby failed: %v", err)
	}
	if valid.EffectiveTakeoverMode() != StandbyTakeoverManual ||
		valid.EffectivePollIntervalS() != DefaultStandbyPollIntervalS ||
		valid.EffectiveFailoverAfterS() != DefaultStandbyFailoverAfterS ||
		valid.EffectiveRecoverAfterS() != DefaultStandbyRecoverAfterS ||
		valid.EffectiveProbeTimeoutS() != DefaultStandbyProbeTimeoutS {
		t.Fatalf("unexpected standby defaults: mode=%q poll=%d failover=%d recover=%d timeout=%d",
			valid.EffectiveTakeoverMode(),
			valid.EffectivePollIntervalS(),
			valid.EffectiveFailoverAfterS(),
			valid.EffectiveRecoverAfterS(),
			valid.EffectiveProbeTimeoutS())
	}

	autoValid := &Standby{
		Enabled:      true,
		PrimaryURL:   "http://fortytwo.local:8080",
		TakeoverMode: "auto",
	}
	if err := autoValid.Validate(); err != nil {
		t.Fatalf("auto takeover standby failed: %v", err)
	}

	cases := []struct {
		name string
		cfg  Standby
		want string
	}{
		{
			name: "missing primary_url",
			cfg:  Standby{Enabled: true},
			want: "primary_url is required",
		},
		{
			name: "invalid scheme",
			cfg:  Standby{Enabled: true, PrimaryURL: "ftp://primary.local:8080"},
			want: "http:// or https://",
		},
		{
			name: "missing host",
			cfg:  Standby{Enabled: true, PrimaryURL: "http:///api/health"},
			want: "http:// or https://",
		},
		{
			name: "invalid takeover_mode",
			cfg:  Standby{Enabled: true, PrimaryURL: "http://primary.local:8080", TakeoverMode: "yolo"},
			want: "takeover_mode",
		},
		{
			name: "poll too small",
			cfg:  Standby{Enabled: true, PrimaryURL: "http://primary.local:8080", PollIntervalS: 2},
			want: "poll_interval_s",
		},
		{
			name: "failover too small",
			cfg:  Standby{Enabled: true, PrimaryURL: "http://primary.local:8080", FailoverAfterS: 10},
			want: "failover_after_s",
		},
		{
			name: "failover below poll",
			cfg:  Standby{Enabled: true, PrimaryURL: "http://primary.local:8080", PollIntervalS: 60, FailoverAfterS: 30},
			want: "must be >= standby.poll_interval_s",
		},
		{
			name: "recover below poll",
			cfg:  Standby{Enabled: true, PrimaryURL: "http://primary.local:8080", PollIntervalS: 60, RecoverAfterS: 30},
			want: "recover_after_s",
		},
		{
			name: "timeout above poll",
			cfg:  Standby{Enabled: true, PrimaryURL: "http://primary.local:8080", PollIntervalS: 10, ProbeTimeoutS: 15},
			want: "probe_timeout_s",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.want)
			}
		})
	}
}
