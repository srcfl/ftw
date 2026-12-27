package loadmodel

import (
	"encoding/json"
	"fmt"
	"time"
)

// awayStateKey holds the latest away period. profileStateKey still names the
// profile beside it, which is all an older release reads.
const awayStateKey = "loadmodel/away"

// MaxAway is how far ahead an owner may set the return.
const MaxAway = 366 * 24 * time.Hour

// Away is the latest time the owner said the house is empty. UntilMS 0 means
// no end is set. The period stays after it has ended, so a measurement that
// closes later still gets the household it was made under.
type Away struct {
	FromMS  int64 `json:"from_ms"`
	UntilMS int64 `json:"until_ms,omitempty"`
}

// At reports whether the house is empty at t. A plan that crosses the return
// needs both answers.
func (a Away) At(t time.Time) bool {
	ms := t.UnixMilli()
	return a.FromMS > 0 && ms >= a.FromMS && (a.UntilMS == 0 || ms < a.UntilMS)
}

// ProfileAt is the household profile at t.
func (a Away) ProfileAt(t time.Time) Profile {
	if a.At(t) {
		return ProfileAway
	}
	return ProfileHome
}

// Splits reports whether someone left or came home inside [startMS, endMS).
// Such an interval teaches neither profile.
func (a Away) Splits(startMS, endMS int64) bool {
	return a.At(time.UnixMilli(startMS)) != a.At(time.UnixMilli(endMS-1))
}

// Away returns the latest away period.
func (s *Service) Away() Away {
	if s == nil {
		return Away{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.away
}

// SetProfile changes which profile trains and predicts from now on.
func (s *Service) SetProfile(profile Profile) error {
	return s.SetProfileUntil(profile, time.Time{})
}

// SetProfileUntil is SetProfile with a return: at until the house is home
// again by itself. A zero until leaves Away without an end.
func (s *Service) SetProfileUntil(profile Profile, until time.Time) error {
	if s == nil {
		return nil
	}
	if !profile.valid() {
		return fmt.Errorf("unknown load profile: %s", profile)
	}
	s.mu.Lock()
	now := s.now()
	wasAway := s.away.At(now)
	switch {
	case profile == ProfileAway:
		if !wasAway {
			s.away.FromMS = now.UnixMilli()
		}
		s.away.UntilMS = 0
		if !until.IsZero() {
			s.away.UntilMS = until.UnixMilli()
		}
	case wasAway:
		s.away.UntilMS = now.UnixMilli()
	}
	if wasAway != (profile == ProfileAway) {
		// An interval that spans the switch belongs to neither profile.
		s.nextIntervalMS = 0
	}
	s.mu.Unlock()
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	return s.persistProfileLocked()
}

// restoreAway reads the stored period. An older release writes only the
// profile, so the profile wins where the two disagree, except that a period
// that ran out while the box was off has ended.
func (s *Service) restoreAway() {
	now := s.now()
	if js, ok := s.Store.LoadConfig(awayStateKey); ok {
		var stored Away
		if json.Unmarshal([]byte(js), &stored) == nil {
			s.away = stored
		}
	}
	v, _ := s.Store.LoadConfig(profileStateKey)
	profile, _ := ParseProfile(v)
	switch {
	case profile == ProfileAway && s.away == (Away{}):
		s.away = Away{FromMS: now.UnixMilli()}
	case profile == ProfileHome && s.away.At(now):
		s.away.UntilMS = now.UnixMilli()
	}
}

func (s *Service) persistProfileLocked() error {
	if s.Store == nil {
		return nil
	}
	s.mu.RLock()
	away, profile := s.away, s.away.ProfileAt(s.now())
	s.mu.RUnlock()
	js, err := json.Marshal(away)
	if err != nil {
		return err
	}
	// Training persists every quarter-hour; these change a few times a year.
	for _, kv := range [][2]string{{awayStateKey, string(js)}, {profileStateKey, string(profile)}} {
		if old, ok := s.Store.LoadConfig(kv[0]); ok && old == kv[1] {
			continue
		}
		if err := s.Store.SaveConfig(kv[0], kv[1]); err != nil {
			return err
		}
	}
	return nil
}
