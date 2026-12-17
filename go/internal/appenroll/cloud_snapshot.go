package appenroll

import (
	"bytes"
	"time"
)

type InviteHint struct {
	Hash    []byte
	Expires time.Time
}

type CloudSnapshot struct {
	Devices        []RosterEntry
	Noise          []byte
	PairingCode    []byte
	PairingExpires time.Time
	Invites        []InviteHint
	// ClaimLookup is the roster's claim lookup while a claim may reach the
	// box (ADR 0014), else nil.
	ClaimLookup []byte
	// Unclaimed says the box has a claim code, no owner and its claim link
	// on, locked or not: it keeps its link to FTW Cloud.
	Unclaimed bool
}

// CloudSnapshot reads devices and bootstrap hints under the same lock. A
// claim must appear as either its hint or its new agent, never neither.
func (i *Identity) CloudSnapshot() CloudSnapshot {
	password := i.housePassword()
	i.mu.Lock()
	defer i.mu.Unlock()
	s := CloudSnapshot{Devices: i.rosterLocked(), Noise: i.static.Public(),
		ClaimLookup: i.claimLookupLocked(password), Unclaimed: i.unclaimedLocked(password)}
	if p := i.pairing; p != nil && p.kind == PairingKindQR && i.now().Before(p.expiresAt) {
		s.PairingCode, s.PairingExpires = bytes.Clone(p.code), p.expiresAt
	}
	now, ok := i.wallLocked()
	if ok {
		for _, v := range i.invites {
			if i.inviteViewLocked(v, now, true).State == "pending" {
				s.Invites = append(s.Invites, InviteHint{Hash: bytes.Clone(v.Hash), Expires: i.now().Add(time.Duration(v.ClaimUntilMs-now) * time.Millisecond)})
			}
		}
	}
	return s
}
