package appenroll

// The claim code (ADR 0014): how a new box with no owner takes its first
// agent through FTW Cloud, from the code on its label or the one install.sh
// printed, without its owner opening the box's page.
//
// The code lives in applink.json beside the Noise key and the agent rows: one
// file, written in one rename, so a claim saves its agent and marks the box
// owned together. It is never logged and never sent; the roster carries
// three bytes of its hash.
//
// The box waits for its owner while it has a code, no owner and its claim
// link on, and no lock. The box has an owner once it has seen a house
// password or saved an agent, phone or watch, and keeps one until its claim
// is reset: a password or row that goes later does not reopen the claim.
// Five wrong codes within an hour, each with an offer FTW Cloud signed, lock
// the claim for an hour, across restarts.

import (
	"bytes"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/protocol"
)

// ErrBadClaim is a claim the box refused: a wrong code, a box with an owner
// or a lock, a bad offer, or no clock. One error for all, as for a pairing
// code.
var ErrBadClaim = errors.New("appenroll: claim refused")

// ErrClaimOwned refuses to reset the claim, or turn its link on, for a box
// with an owner when the caller did not prove it is that owner.
var ErrClaimOwned = errors.New("appenroll: the box has an owner")

// storedClaim is the claim on disk.
type storedClaim struct {
	// Code is the claim code, normalised: ten characters. A backup leaves
	// it out (WithoutClaimCode); the restored box then takes the label's
	// code again if Code was the label's, else draws a new one.
	Code string `json:"code,omitempty"`
	// FromBox says Code came from ftw-box.json. A reset draws a new code,
	// and the label's no longer works.
	FromBox bool `json:"fromBox,omitempty"`
	// Owned is set once the box has seen a house password or saved an
	// agent, phone or watch. Only a reset clears it, so a box whose password
	// went or whose last row expired does not wait again.
	Owned bool `json:"owned,omitempty"`
	// WrongAtMs are the times of wrong codes in the last hour from any
	// agent, unix ms.
	WrongAtMs []int64 `json:"wrongAtMs,omitempty"`
	// LockedUntilMs is when the box-wide lock from wrong codes ends, unix ms.
	LockedUntilMs int64 `json:"lockedUntilMs,omitempty"`
	// WrongBy are the times of wrong codes in the last hour, per agent key
	// (base64url), and LockedBy when the lock on one key ends. One FTW Cloud
	// account locks out only its own key.
	WrongBy  map[string][]int64 `json:"wrongBy,omitempty"`
	LockedBy map[string]int64   `json:"lockedBy,omitempty"`
	// Link is the owner's choice for the claim link. Nil follows
	// install.sh's answer, else on for a box with a label.
	Link *bool `json:"link,omitempty"`
}

// ClaimSource is what the box knows of its claim at start.
type ClaimSource struct {
	// BoxCode is ftw-box.json's claim field, as the box image wrote it, or
	// "" when there is none.
	BoxCode string
	// Link is install.sh's answer to "Set up with your assistant?", or nil
	// when it asked nothing.
	Link *bool
	// HousePassword says whether a house password is set now. It is called
	// outside the identity's lock.
	HousePassword func() bool
}

// Claim owners, as ClaimStatus names them.
const (
	ClaimOwnerPassword = "password"
	ClaimOwnerDevice   = "device"
)

// ClaimStatus is the claim as the box's page shows it.
type ClaimStatus struct {
	// Code is the claim code, normalised. Empty until SetUpClaim.
	Code    string
	FromBox bool
	// LabelRetired says the box has a label whose code no longer works: a
	// reset made a new one.
	LabelRetired bool
	// Owner is ClaimOwnerPassword while a house password is set,
	// ClaimOwnerDevice for any other owner, or "" for a box with none.
	Owner string
	// Link says the claim link is on.
	Link bool
	// LockedUntilMs is when a lock from wrong codes ends, or 0.
	LockedUntilMs int64
	// Waiting says a claim may reach the box now: a code, no owner, the
	// link on and no lock.
	Waiting bool
}

// randReader reads the identity's entropy source as an io.Reader.
type randReader func([]byte) (int, error)

func (r randReader) Read(p []byte) (int, error) { return r(p) }

// SetUpClaim gives the box its claim code: the one already stored, else
// ftw-box.json's on a first start or a new card, else a new one. A code in
// ftw-box.json that is not a code is an error, and the box keeps or draws its
// own. A house password or a saved row marks the box owned.
func (i *Identity) SetUpClaim(src ClaimSource) error {
	boxCode, boxErr := "", error(nil)
	if src.BoxCode != "" {
		if boxCode, boxErr = protocol.NormalizeBoxClaimCode(src.BoxCode); boxErr != nil {
			boxCode = ""
		}
	}
	password := src.HousePassword != nil && src.HousePassword()
	i.saveMu.Lock()
	i.mu.Lock()
	i.claimPassword = src.HousePassword
	i.claimPasswordSeen = password
	i.claimBox = boxCode
	if src.Link != nil {
		on := *src.Link
		i.claimInstall = &on
	}
	c := i.claim
	changed := false
	if c.Code == "" {
		// A first start, or a box restored from a backup, which leaves the
		// code out. The label's code only while no reset has replaced it.
		if boxCode != "" && (!i.claimStored || c.FromBox) {
			c.Code, c.FromBox = boxCode, true
		} else {
			code, err := protocol.NewBoxClaimCode(randReader(i.randRead))
			if err != nil {
				i.mu.Unlock()
				i.saveMu.Unlock()
				return err
			}
			c.Code, c.FromBox = code, false
		}
		changed = true
	}
	if !c.Owned && (password || len(i.authorised) > 0) {
		c.Owned, changed = true, true
	}
	var err error
	if changed {
		s := i.snapshotLocked()
		s.Claim = &c
		err = i.persistLocked(s)
	}
	if err == nil {
		i.claim, i.claimStored = c, true
	}
	until := i.claimLockLocked(i.now().UnixMilli())
	i.mu.Unlock()
	i.saveMu.Unlock()
	if until > 0 {
		i.afterLock(until)
	}
	if err != nil {
		return err
	}
	return boxErr
}

// housePassword asks, outside the lock, whether a house password is set.
func (i *Identity) housePassword() bool {
	i.mu.Lock()
	fn := i.claimPassword
	i.mu.Unlock()
	return fn != nil && fn()
}

// claimOwnerLocked says what makes the box owned, or "": a house password
// while one is set, else a row now or any owner since the last reset. The
// caller holds the mutex.
func (i *Identity) claimOwnerLocked(password bool) string {
	switch {
	case password:
		return ClaimOwnerPassword
	case i.claim.Owned || len(i.authorised) > 0:
		return ClaimOwnerDevice
	}
	return ""
}

// claimLinkLocked is the claim link: the owner's choice, else install.sh's
// answer, else on for a box with a label, also once a reset retired its code.
func (i *Identity) claimLinkLocked() bool {
	switch {
	case i.claim.Link != nil:
		return *i.claim.Link
	case i.claimInstall != nil:
		return *i.claimInstall
	}
	return i.claim.FromBox || i.claimBox != ""
}

// claimLockLocked is when the lock ends, or 0 with none. A lock further away
// than one hour came from a clock that was ahead; it ends an hour from now.
// The locks on single keys are trimmed the same way.
func (i *Identity) claimLockLocked(nowMs int64) int64 {
	for key, until := range i.claim.LockedBy {
		switch {
		case until <= nowMs:
			delete(i.claim.LockedBy, key)
		case until > nowMs+protocol.BoxClaimLockMs:
			i.claim.LockedBy[key] = nowMs + protocol.BoxClaimLockMs
		}
	}
	until := i.claim.LockedUntilMs
	if until <= nowMs {
		return 0
	}
	if until > nowMs+protocol.BoxClaimLockMs {
		until = nowMs + protocol.BoxClaimLockMs
		i.claim.LockedUntilMs = until
	}
	return until
}

// unclaimedLocked says the box has a code, no owner and its claim link on,
// locked or not: it keeps its link to FTW Cloud.
func (i *Identity) unclaimedLocked(password bool) bool {
	return i.claim.Code != "" && i.claimOwnerLocked(password) == "" && i.claimLinkLocked()
}

// claimWaitingLocked says a claim may reach the box now.
func (i *Identity) claimWaitingLocked(password bool) bool {
	return i.claimResets == 0 && i.unclaimedLocked(password) && i.claimLockLocked(i.now().UnixMilli()) == 0
}

func (i *Identity) claimStatusLocked(password bool) ClaimStatus {
	return ClaimStatus{
		Code:          i.claim.Code,
		FromBox:       i.claim.FromBox,
		LabelRetired:  i.claimBox != "" && i.claim.Code != i.claimBox,
		Owner:         i.claimOwnerLocked(password),
		Link:          i.claimLinkLocked(),
		LockedUntilMs: i.claimLockLocked(i.now().UnixMilli()),
		Waiting:       i.claimWaitingLocked(password),
	}
}

// ClaimStatus is the claim now.
func (i *Identity) ClaimStatus() ClaimStatus {
	password := i.housePassword()
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.claimStatusLocked(password)
}

// MatchClaimCode says typed is the box's claim code now. A person on the
// home network types it to prove the box is theirs. It counts nothing; the
// caller limits guesses.
func (i *Identity) MatchClaimCode(typed string) bool {
	code, err := protocol.NormalizeBoxClaimCode(typed)
	if err != nil {
		code = ""
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.claim.Code != "" && subtle.ConstantTimeCompare([]byte(code), []byte(i.claim.Code)) == 1
}

// claimLookupLocked is the roster's lookup while a claim may reach the box,
// else nil.
func (i *Identity) claimLookupLocked(password bool) []byte {
	if !i.claimWaitingLocked(password) {
		return nil
	}
	lookup, err := protocol.BoxClaimLookup(i.claim.Code)
	if err != nil {
		return nil
	}
	return lookup
}

// SetClaimLink turns the claim link on or off, as the owner chose.
func (i *Identity) SetClaimLink(on, proved bool) (ClaimStatus, error) {
	password := i.housePassword()
	i.saveMu.Lock()
	i.mu.Lock()
	if on && !proved && i.claimOwnerLocked(password) != "" {
		status := i.claimStatusLocked(password)
		i.mu.Unlock()
		i.saveMu.Unlock()
		return status, ErrClaimOwned
	}
	c := i.claim
	c.Link = &on
	s := i.snapshotLocked()
	s.Claim = &c
	err := i.persistLocked(s)
	if err == nil {
		i.claim = c
	}
	status := i.claimStatusLocked(password)
	i.mu.Unlock()
	i.saveMu.Unlock()
	if err == nil {
		i.changed()
	}
	return status, err
}

// ResetClaim starts the claim over: a new code, so the label's and any old
// one no longer work, no wrong codes and no lock. A phone or a house
// password the box still has keeps it owned.
//
// Without proved it refuses a box with an owner, with ErrClaimOwned. It
// decides that under the lock, and from then on no claim lands until the
// reset ends, so a claim cannot slip in between the check and the reset.
// endAccess then removes every agent, with its sessions; it runs without
// the lock, as removing a row takes it.
func (i *Identity) ResetClaim(proved bool, endAccess func() error) (ClaimStatus, error) {
	password := i.housePassword()
	code, err := protocol.NewBoxClaimCode(randReader(i.randRead))
	if err != nil {
		return ClaimStatus{}, err
	}
	i.saveMu.Lock()
	i.mu.Lock()
	if !proved && i.claimOwnerLocked(password) != "" {
		status := i.claimStatusLocked(password)
		i.mu.Unlock()
		i.saveMu.Unlock()
		return status, ErrClaimOwned
	}
	i.claimResets++
	i.mu.Unlock()
	i.saveMu.Unlock()
	if endAccess != nil {
		if err := endAccess(); err != nil {
			i.mu.Lock()
			i.claimResets--
			i.mu.Unlock()
			return ClaimStatus{}, err
		}
	}
	password = i.housePassword()
	i.saveMu.Lock()
	i.mu.Lock()
	c := i.claim
	c.Code, c.FromBox = code, false
	c.Owned = password || len(i.authorised) > 0
	c.WrongAtMs, c.LockedUntilMs, c.WrongBy, c.LockedBy = nil, 0, nil, nil
	s := i.snapshotLocked()
	s.Claim = &c
	err = i.persistLocked(s)
	if err == nil {
		i.claim = c
	}
	i.claimResets--
	status := i.claimStatusLocked(password)
	i.mu.Unlock()
	i.saveMu.Unlock()
	if err == nil {
		i.changed()
	}
	return status, err
}

// RecheckClaim marks the box owned once it has seen a house password, and
// tells FTW Cloud when one came or went. Call it after the config is saved.
// A password that goes leaves the box owned: only a reset reopens the claim.
func (i *Identity) RecheckClaim() {
	password := i.housePassword()
	i.saveMu.Lock()
	i.mu.Lock()
	moved := password != i.claimPasswordSeen
	seen := password || i.claimPasswordSeen
	i.claimPasswordSeen = password
	if seen && !i.claim.Owned && i.claim.Code != "" {
		// Owned in memory even if the disk refuses, as a wrong code is.
		i.claim.Owned = true
		_ = i.persistLocked(i.snapshotLocked())
	}
	i.mu.Unlock()
	i.saveMu.Unlock()
	if moved {
		i.changed()
	}
}

// WithoutClaimCode is applink.json as a backup keeps it: the claim code
// left out, everything else as it was. The code proves on the home network
// that the box is its owner's, and a backup can leave the house. The
// restored box stays owned, and takes the label's code again if the code was
// the label's, else draws a new one.
func WithoutClaimCode(raw []byte) ([]byte, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	claim, ok := doc["claim"]
	if !ok {
		return raw, nil
	}
	var c map[string]json.RawMessage
	if err := json.Unmarshal(claim, &c); err != nil {
		return nil, err
	}
	delete(c, "code")
	var err error
	if doc["claim"], err = json.Marshal(c); err != nil {
		return nil, err
	}
	return json.Marshal(doc)
}

// OnBoxClaimed registers fn to run after a claim saved its agent.
func (i *Identity) OnBoxClaimed(fn func(protocol.AgentRow)) {
	i.mu.Lock()
	i.onBoxClaimed = fn
	i.mu.Unlock()
}

// afterLock tells FTW Cloud when the lock ends, so the roster lists the
// claim again.
func (i *Identity) afterLock(untilMs int64) {
	wait := time.Duration(untilMs-i.now().UnixMilli())*time.Millisecond + time.Second
	time.AfterFunc(wait, i.changed)
}

// claimScopes is what a claim may grant from what the offer names: the
// reads, and setup. Nothing that changes the house: no control, no request
// for a lasting change, no update.
func claimScopes(offered []string) []string {
	out := []string{}
	for _, s := range offered {
		if (!slices.Contains(protocol.WriteScopes, s) || s == protocol.ScopeSetupWrite) &&
			slices.Contains(apiauth.RoleScopes[apiauth.RoleAgent], s) && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return out
}

// checkBoxClaim is CheckTunnel for a claim. A key that already has a row
// reconnects as that row. A wrong code with a good offer counts at once,
// before the session proves itself, as a wrong pairing code does.
func (i *Identity) checkBoxClaim(appStatic, payload []byte) (Grant, func() (Grant, error), error) {
	if len(appStatic) != 32 {
		return Grant{}, nil, ErrBadClaim
	}
	key := base64.RawURLEncoding.EncodeToString(appStatic)
	i.mu.Lock()
	known := i.authorised[key] != nil
	i.mu.Unlock()
	if known {
		return i.check(appStatic, nil, true)
	}
	c, err := protocol.ParseBoxClaim(payload)
	if err != nil {
		return Grant{}, nil, ErrBadClaim
	}
	password := i.housePassword()
	home := i.homeID()

	i.saveMu.Lock()
	i.mu.Lock()
	meta, wrong, err := i.boxClaimLocked(appStatic, c, home, password)
	if wrong {
		locked := i.countWrongClaimLocked(key)
		i.mu.Unlock()
		i.saveMu.Unlock()
		if locked > 0 {
			i.afterLock(locked)
			i.changed()
		}
		return Grant{}, nil, ErrBadClaim
	}
	if err != nil {
		i.mu.Unlock()
		i.saveMu.Unlock()
		return Grant{}, nil, err
	}
	grant := i.grantLocked(key, meta)
	i.mu.Unlock()
	i.saveMu.Unlock()

	return grant, func() (Grant, error) {
		password := i.housePassword()
		home := i.homeID()
		i.saveMu.Lock()
		i.mu.Lock()
		// Check it all again now the key has proved itself: the code, the
		// owner, the lock, the offer and the clock.
		current, wrong, err := i.boxClaimLocked(appStatic, c, home, password)
		if wrong || err != nil {
			i.mu.Unlock()
			i.saveMu.Unlock()
			return Grant{}, ErrBadClaim
		}
		claim := i.claim
		claim.Owned, claim.WrongAtMs, claim.WrongBy, claim.LockedBy = true, nil, nil, nil
		s := i.snapshotLocked()
		s.Claim = &claim
		s.AuthorisedApps = append(s.AuthorisedApps, storedApp{Key: key, Role: current.role, Epoch: current.epoch,
			AddedAtMs: current.addedAtMs, LastSeenMs: current.lastSeenMs, Agent: current.agent})
		if err := i.persistLocked(s); err != nil {
			i.mu.Unlock()
			i.saveMu.Unlock()
			return Grant{}, err
		}
		i.authorised[key], i.claim = current, claim
		g := i.grantLocked(key, current)
		row := i.agentRowLocked(key, current)
		notify := i.onBoxClaimed
		i.mu.Unlock()
		i.saveMu.Unlock()
		if notify != nil {
			notify(row)
		}
		i.changed()
		return g, nil
	}, nil
}

// boxClaimLocked decides a claim and builds its agent row. wrong says the
// code was wrong on a box that waits for its owner, with an offer FTW Cloud
// signed for this key, which the caller counts. The caller holds the mutex.
func (i *Identity) boxClaimLocked(key []byte, c protocol.BoxClaim, home string, password bool) (*appMeta, bool, error) {
	if !i.claimWaitingLocked(password) {
		return nil, false, ErrBadClaim
	}
	now, ok := i.wallLocked()
	if !ok || home == "" {
		return nil, false, ErrBadClaim
	}
	// The offer before the code: anyone who can open a tunnel could
	// otherwise lock the owner out with five messages.
	offer, err := protocol.OpenOffer(i.offerKeys, c.Offer, now)
	if err != nil || offer.Role != apiauth.RoleAgent || !bytes.Equal(key, offer.Key) || offer.Home != "" && offer.Home != home {
		return nil, false, ErrBadClaim
	}
	// A key that sent five wrong codes waits out its hour; another
	// account's key still reaches the code.
	keyString := base64.RawURLEncoding.EncodeToString(key)
	if i.claimKeyLockedLocked(keyString, i.now().UnixMilli()) {
		return nil, false, ErrBadClaim
	}
	// Normalised first, then compared in constant time. A code that does
	// not read as one is compared too, as an empty string.
	typed, _ := protocol.NormalizeBoxClaimCode(c.Code)
	if subtle.ConstantTimeCompare([]byte(typed), []byte(i.claim.Code)) != 1 {
		return nil, true, ErrBadClaim
	}
	if _, taken := i.findLocked(deviceID(keyString)); taken != nil || i.agentCountLocked() >= protocol.AgentRowsMax {
		return nil, false, ErrBadClaim
	}
	if offer.TTLS == 0 || offer.TTLS > uint64(protocol.AgentMaxMs/1000) {
		return nil, false, ErrBadClaim
	}
	// Reads and setup only, and no op or cap that acts on the house.
	scopes := claimScopes(offer.Scopes)
	caps := protocol.Caps{PerMin: min(offer.Caps.PerMin, protocol.PerMinMax)}
	principal := protocol.Principal{Client: offer.Client, ClientID: offer.ClientID, Ticket: offer.Ticket}
	expires := now + int64(offer.TTLS)*1000
	caps, err = checkGrant(apiauth.RoleAgent, scopes, []string{}, caps, expires, principal, now)
	if err != nil {
		return nil, false, ErrBadClaim
	}
	meta := &appMeta{role: apiauth.RoleAgent, epoch: firstEpoch, addedAtMs: now, lastSeenMs: now,
		agent: &agentMeta{Scopes: scopes, Ops: []string{}, Caps: caps, ExpiresAtMs: expires, Principal: principal, ApprovedBy: LANApprover}}
	return meta, false, nil
}

// countWrongClaimLocked counts a wrong code from key and saves the count.
// The fifth from one key within an hour locks that key for an hour; the
// twentieth from all keys within an hour locks the claim for an hour. It
// returns when the box-wide lock ends, or 0. The caller holds saveMu then
// mu.
func (i *Identity) countWrongClaimLocked(key string) int64 {
	now := i.now().UnixMilli()
	c := i.claim
	c.WrongAtMs = append(withinHour(c.WrongAtMs, now), now)
	wrongBy := make(map[string][]int64, len(c.WrongBy)+1)
	for k, times := range c.WrongBy {
		if recent := withinHour(times, now); len(recent) > 0 {
			wrongBy[k] = recent
		}
	}
	wrongBy[key] = append(wrongBy[key], now)
	lockedBy := make(map[string]int64, len(c.LockedBy)+1)
	for k, until := range c.LockedBy {
		if until > now {
			lockedBy[k] = min(until, now+protocol.BoxClaimLockMs)
		}
	}
	if len(wrongBy[key]) >= protocol.BoxClaimWrongMax {
		lockedBy[key] = now + protocol.BoxClaimLockMs
		delete(wrongBy, key)
	}
	var until int64
	if len(c.WrongAtMs) >= protocol.BoxClaimWrongBoxMax {
		until = now + protocol.BoxClaimLockMs
		c.WrongAtMs, wrongBy = nil, nil
		c.LockedUntilMs = until
	}
	c.WrongBy, c.LockedBy = nilIfEmpty(wrongBy), nilIfEmpty(lockedBy)
	// Counted in memory even if the disk refuses: a guesser must not gain
	// tries from a full disk.
	i.claim = c
	s := i.snapshotLocked()
	_ = i.persistLocked(s)
	return until
}

// claimKeyLockedLocked says key sent five wrong codes within the hour
// before its lock.
func (i *Identity) claimKeyLockedLocked(key string, nowMs int64) bool {
	i.claimLockLocked(nowMs)
	return i.claim.LockedBy[key] > nowMs
}

// withinHour keeps the times of the last hour. A time ahead of now came
// from a clock that was ahead: it counts as now, so it ends within the hour.
func withinHour(times []int64, now int64) []int64 {
	recent := make([]int64, 0, len(times)+1)
	for _, at := range times {
		at = min(at, now)
		if at > now-protocol.BoxClaimLockMs {
			recent = append(recent, at)
		}
	}
	return recent
}

func nilIfEmpty[M ~map[string]V, V any](m M) M {
	if len(m) == 0 {
		return nil
	}
	return m
}
