package appenroll

import (
	"errors"
	"fmt"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/protocol/cloudwire"
)

// PhoneLinkTTL is how long a phone link an assistant asked for works.
//
// Half a page code's life. The link passes through a chat and its maker's
// logs, so it should be dead by the time anyone reads them; five minutes is
// enough to open it on the phone the chat runs on (ADR 0014, decision 7).
const PhoneLinkTTL = 5 * time.Minute

var (
	// ErrPhonePaired is a phone link asked for on a box that already has a
	// phone. The next phone comes from a phone already paired or from the
	// box's page.
	ErrPhonePaired = errors.New("appenroll: this box already has a phone")
	// ErrNoCloudHome is a phone link asked for while the box has no home at
	// FTW Cloud. The link would be v2, which the iPhone refuses, and a phone
	// away from home could not reach the box with it.
	ErrNoCloudHome = errors.New("appenroll: this box has no FTW Cloud home")
)

// MintPhoneLink makes the link an owner's assistant hands to the owner: an
// owner's QR code as a v3 link, through the one slot the page's QR code uses,
// so it replaces any code on the screen and the next code replaces it. Only
// its hash enters FTW Cloud's roster, as for any QR code. It works once and
// for PhoneLinkTTL, and only while the box has no phone at all: a watch or an
// agent does not count.
//
// The check and the mint share one lock, so a phone that pairs meanwhile
// makes the call fail rather than add a second owner by chat.
func (i *Identity) MintPhoneLink() (string, time.Time, error) {
	// Asked before the lock: the home comes from the cloud link, which
	// takes its own lock and may call back into this one.
	home := i.homeID()
	if !cloudwire.ValidHome(home) {
		return "", time.Time{}, ErrNoCloudHome
	}
	code := make([]byte, PairingCodeBytes)
	if _, err := i.randRead(code); err != nil {
		return "", time.Time{}, fmt.Errorf("appenroll: minting a phone link: %w", err)
	}
	// No LAN hint: whoever reads the chat is not on the home network, and
	// the box does not know which address the phone could use.
	url, err := i.enrollmentURLFor(code, "", home)
	if err != nil {
		return "", time.Time{}, err
	}

	i.mu.Lock()
	if i.hasPhoneLocked() {
		i.mu.Unlock()
		return "", time.Time{}, ErrPhonePaired
	}
	expires := i.now().Add(PhoneLinkTTL)
	i.pairing = &pairingCode{code: code, expiresAt: expires, role: apiauth.RoleOwner, kind: PairingKindQR, via: ViaAssistant}
	i.mu.Unlock()
	i.minted()
	return url, expires, nil
}

// hasPhoneLocked reports whether any phone is paired, owner or viewer.
// Watches and agents are not phones. The caller holds i.mu.
func (i *Identity) hasPhoneLocked() bool {
	for _, meta := range i.authorised {
		if meta.agent == nil && (meta.role == apiauth.RoleOwner || meta.role == apiauth.RoleViewer) {
			return true
		}
	}
	return false
}
