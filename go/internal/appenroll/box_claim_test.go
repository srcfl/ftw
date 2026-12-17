package appenroll

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/appenroll/approvaltest"
	"github.com/srcfl/ftw/go/protocol"
)

const (
	labelCode = "7K2PQ-9XM4D"
	labelNorm = "7K2PQ9XM4D"
)

// claimBox is a new box with no owner, a clock, a home at FTW Cloud and the
// test's offer key.
type claimBox struct {
	id       *Identity
	keyPath  string
	now      time.Time
	synced   bool
	password bool
	offerKey *approvaltest.Signer
	link     *bool
}

func newClaimBox(t *testing.T, boxCode string) *claimBox {
	t.Helper()
	id, keyPath := newIdentity(t)
	b := &claimBox{id: id, keyPath: keyPath, now: time.UnixMilli(1_792_000_000_000), synced: true, offerKey: approvaltest.New()}
	b.wire(t, boxCode)
	return b
}

// wire sets up an identity as Core does at start.
func (b *claimBox) wire(t *testing.T, boxCode string) {
	t.Helper()
	b.id.now = func() time.Time { return b.now }
	b.id.SetClock(func() (time.Time, bool) { return b.now, b.synced })
	b.id.SetHome(func() string { return inviteHome })
	b.id.SetAgentOfferKeys(map[string][]byte{"test": b.offerKey.Pub()})
	if err := b.id.SetUpClaim(ClaimSource{BoxCode: boxCode, Link: b.link, HousePassword: func() bool { return b.password }}); err != nil {
		t.Fatalf("SetUpClaim: %v", err)
	}
}

// restart loads the identity again from disk.
func (b *claimBox) restart(t *testing.T, boxCode string) {
	t.Helper()
	id, err := LoadOrCreate(b.keyPath)
	if err != nil {
		t.Fatal(err)
	}
	b.id = id
	b.wire(t, boxCode)
}

// offer is what FTW Cloud's consent page signs: everything an assistant
// could ask for, control included.
func (b *claimBox) offer(t *testing.T, key []byte, edit func(*protocol.GrantOffer)) protocol.SignedOffer {
	t.Helper()
	o := protocol.GrantOffer{V: 1, Key: key, Role: apiauth.RoleAgent, Client: "Claude", ClientID: "https://claude.ai/metadata",
		Scopes: []string{protocol.ScopeDiagRun, protocol.ScopeDispatchHold, protocol.ScopeGoalsRequest, protocol.ScopeLiveRead,
			protocol.ScopePlanRead, protocol.ScopeSetupWrite, protocol.ScopeUpdateRequest},
		Ops:  []string{"loadpoint.hold", "site.mode.set"},
		Caps: protocol.Caps{HoldS: 600, MaxW: 11000, PerMin: 6},
		TTLS: uint64(protocol.AgentMaxMs / 1000), ExpMs: b.now.UnixMilli() + 60_000}
	if edit != nil {
		edit(&o)
	}
	raw, err := protocol.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	signed, _ := protocol.OfferBytes(raw)
	return protocol.SignedOffer{O: raw, Kid: "test", Sig: b.offerKey.Sign(signed)}
}

func (b *claimBox) payload(t *testing.T, code string, key []byte, edit func(*protocol.GrantOffer)) []byte {
	t.Helper()
	p, err := (protocol.BoxClaim{Code: code, Offer: b.offer(t, key, edit)}).Payload()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// claimAs runs both steps for key, which may have tried before.
func (b *claimBox) claimAs(t *testing.T, key []byte, code string) error {
	t.Helper()
	_, commit, err := b.id.CheckTunnel(key, b.payload(t, code, key, nil))
	if err != nil {
		return err
	}
	_, err = commit()
	return err
}

// claim runs both steps for a new key.
func (b *claimBox) claim(t *testing.T, code string) (Grant, []byte, error) {
	t.Helper()
	key := appKey(t)
	_, commit, err := b.id.CheckTunnel(key, b.payload(t, code, key, nil))
	if err != nil {
		return Grant{}, key, err
	}
	g, err := commit()
	return g, key, err
}

func TestClaimCodeComesFromTheLabelElseItsOwnDraw(t *testing.T) {
	b := newClaimBox(t, "")
	st := b.id.ClaimStatus()
	if _, err := protocol.NormalizeBoxClaimCode(st.Code); err != nil || st.FromBox {
		t.Fatalf("drawn code %+v: %v", st, err)
	}
	// A self-installed box keeps its code across a restart, and its link
	// stays off until install.sh or the owner says otherwise.
	if st.Link || st.Waiting || st.Owner != "" {
		t.Fatalf("self-installed box waits with no answer: %+v", st)
	}
	b.restart(t, "")
	if again := b.id.ClaimStatus(); again.Code != st.Code {
		t.Fatalf("code changed across a restart: %q then %q", st.Code, again.Code)
	}
	yes := true
	b.link = &yes
	b.restart(t, "")
	if again := b.id.ClaimStatus(); !again.Link || !again.Waiting {
		t.Fatalf("install.sh's yes ignored: %+v", again)
	}

	// A first start takes the label's code, as typed by provision.py, and
	// turns the link on by default.
	label := newClaimBox(t, "7k2pq 9xm4d")
	st = label.id.ClaimStatus()
	if st.Code != "7K2PQ9XM4D" || !st.FromBox || st.LabelRetired || !st.Link || !st.Waiting {
		t.Fatalf("label code: %+v", st)
	}

	// A stored code wins over a label: the box keeps the code it had.
	b.restart(t, labelCode)
	if again := b.id.ClaimStatus(); again.Code == labelNorm || again.FromBox || !again.LabelRetired {
		t.Fatalf("label replaced a stored code: %+v", again)
	}

	// A claim field that is not a code is an error; the box draws its own.
	id, _ := newIdentity(t)
	if err := id.SetUpClaim(ClaimSource{BoxCode: "not-a-code"}); err == nil {
		t.Fatal("took a bad claim field")
	}
	if st := id.ClaimStatus(); st.FromBox || st.Code == "" {
		t.Fatalf("bad claim field: %+v", st)
	}
}

func TestClaimCodeIsNeverInTheRosterOrLog(t *testing.T) {
	b := newClaimBox(t, labelCode)
	snap := b.id.CloudSnapshot()
	want, _ := protocol.BoxClaimLookup(labelCode)
	if !bytes.Equal(snap.ClaimLookup, want) || !snap.Unclaimed {
		t.Fatalf("roster lookup %x, want %x", snap.ClaimLookup, want)
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("7K2PQ9XM4D")) {
		t.Fatal("the code is in the roster snapshot")
	}
	// It is on disk, beside the Noise key, at 0600.
	info, err := os.Stat(filepath.Join(filepath.Dir(b.keyPath), FileName))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("applink.json: %v %v", info.Mode(), err)
	}
}

func TestClaimSavesReadsAndSetupNeverControl(t *testing.T) {
	b := newClaimBox(t, labelCode)
	var heard []protocol.AgentRow
	b.id.OnBoxClaimed(func(row protocol.AgentRow) { heard = append(heard, row) })
	changes := 0
	b.id.OnChange(func() { changes++ })

	key := appKey(t)
	_, commit, err := b.id.CheckTunnel(key, b.payload(t, "7k2pq-9xm4d", key, nil))
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if b.id.AuthorisedCount() != 0 || !b.id.ClaimStatus().Waiting {
		t.Fatal("the handshake alone claimed the box")
	}
	g, err := commit()
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	if g.Role != apiauth.RoleAgent || g.Agent == nil {
		t.Fatalf("grant %+v", g)
	}
	want := []string{protocol.ScopeDiagRun, protocol.ScopeLiveRead, protocol.ScopePlanRead, protocol.ScopeSetupWrite}
	if !slices.Equal(g.Agent.Scopes, want) || len(g.Agent.Ops) != 0 || g.Agent.Caps.HoldS != 0 || g.Agent.Caps.MaxW != 0 {
		t.Fatalf("claim granted %v ops %v caps %+v", g.Agent.Scopes, g.Agent.Ops, g.Agent.Caps)
	}
	for _, s := range g.Agent.Scopes {
		if s != protocol.ScopeSetupWrite && slices.Contains(protocol.WriteScopes, s) {
			t.Fatalf("claim granted %s", s)
		}
	}
	rows := b.id.Agents()
	if len(rows) != 1 || rows[0].ApprovedBy != LANApprover || rows[0].Principal.Client != "Claude" {
		t.Fatalf("rows %+v", rows)
	}
	if len(heard) != 1 || heard[0].ID != g.DeviceID || changes == 0 {
		t.Fatalf("heard %+v, %d changes", heard, changes)
	}
	st := b.id.ClaimStatus()
	if st.Waiting || st.Owner != ClaimOwnerDevice {
		t.Fatalf("claimed box still waits: %+v", st)
	}
	if snap := b.id.CloudSnapshot(); snap.ClaimLookup != nil || snap.Unclaimed || len(snap.Devices) != 1 {
		t.Fatalf("roster after claim: %+v", snap)
	}

	// The agent reconnects with the same claim: it is that agent, and the
	// spent code counts nothing.
	again, commit2, err := b.id.CheckTunnel(key, b.payload(t, "WRONGCODE0", key, nil))
	if err != nil || again.DeviceID != g.DeviceID {
		t.Fatalf("reconnect: %+v %v", again, err)
	}
	if _, err := commit2(); err != nil {
		t.Fatal(err)
	}
	// A second assistant with the right code finds an owner.
	if _, _, err := b.claim(t, labelCode); !errors.Is(err, ErrBadClaim) {
		t.Fatalf("second claim: %v", err)
	}
	// The agent expiring does not make the box wait again.
	b.now = b.now.Add(time.Duration(protocol.AgentMaxMs+1) * time.Millisecond)
	if gone := b.id.ExpireAgents(); len(gone) != 1 {
		t.Fatalf("expired %v", gone)
	}
	b.restart(t, labelCode)
	if st := b.id.ClaimStatus(); st.Waiting || st.Owner != ClaimOwnerDevice {
		t.Fatalf("box waits again after its agent expired: %+v", st)
	}
}

func TestClaimWithOnlyControlGrantsNothing(t *testing.T) {
	b := newClaimBox(t, labelCode)
	key := appKey(t)
	p := b.payload(t, labelCode, key, func(o *protocol.GrantOffer) {
		o.Scopes = []string{protocol.ScopeDispatchHold, protocol.ScopeGoalsRequest}
	})
	if _, _, err := b.id.CheckTunnel(key, p); !errors.Is(err, ErrBadClaim) {
		t.Fatalf("control-only offer: %v", err)
	}
	if b.id.AuthorisedCount() != 0 || !b.id.ClaimStatus().Waiting {
		t.Fatal("control-only offer changed the box")
	}
}

func TestClaimRefusesBadOffersWithoutCounting(t *testing.T) {
	b := newClaimBox(t, labelCode)
	other := appKey(t)
	cases := map[string]func(*protocol.GrantOffer){
		"another home":   func(o *protocol.GrantOffer) { o.Home = "zzzzzzzzzzzzzzzzzzzzzzzzzz" },
		"another key":    func(o *protocol.GrantOffer) { o.Key = other },
		"a phone's role": func(o *protocol.GrantOffer) { o.Role = apiauth.RoleOwner },
		"no length":      func(o *protocol.GrantOffer) { o.TTLS = 0 },
		"expired":        func(o *protocol.GrantOffer) { o.ExpMs = b.now.UnixMilli() - 1 },
	}
	for name, edit := range cases {
		for range protocol.BoxClaimWrongMax {
			key := appKey(t)
			if _, _, err := b.id.CheckTunnel(key, b.payload(t, labelCode, key, edit)); !errors.Is(err, ErrBadClaim) {
				t.Fatalf("%s: %v", name, err)
			}
		}
	}
	// An offer signed by a key the box does not pin.
	key := appKey(t)
	bad := b.offer(t, key, nil)
	bad.Sig = approvaltest.New().Sign([]byte("x"))
	p, _ := (protocol.BoxClaim{Code: labelCode, Offer: bad}).Payload()
	if _, _, err := b.id.CheckTunnel(key, p); !errors.Is(err, ErrBadClaim) {
		t.Fatalf("bad signature: %v", err)
	}
	// Without a clock the box cannot date the grant.
	b.synced = false
	if _, _, err := b.claim(t, labelCode); !errors.Is(err, ErrBadClaim) {
		t.Fatalf("no clock: %v", err)
	}
	b.synced = true
	// None of these was a wrong code, so the right one still works.
	if st := b.id.ClaimStatus(); st.LockedUntilMs != 0 || !st.Waiting {
		t.Fatalf("bad offers locked the claim: %+v", st)
	}
	if _, _, err := b.claim(t, labelCode); err != nil {
		t.Fatalf("right code after bad offers: %v", err)
	}
}

func TestWrongCodesWithoutAGoodOfferCountNothing(t *testing.T) {
	b := newClaimBox(t, labelCode)
	other := appKey(t)
	bad := map[string]func(*protocol.GrantOffer){
		"another key": func(o *protocol.GrantOffer) { o.Key = other },
		"expired":     func(o *protocol.GrantOffer) { o.ExpMs = b.now.UnixMilli() - 1 },
		"a phone":     func(o *protocol.GrantOffer) { o.Role = apiauth.RoleOwner },
	}
	for name, edit := range bad {
		for range 2 * protocol.BoxClaimWrongMax {
			key := appKey(t)
			if _, _, err := b.id.CheckTunnel(key, b.payload(t, "0000000000", key, edit)); !errors.Is(err, ErrBadClaim) {
				t.Fatalf("%s: %v", name, err)
			}
		}
	}
	// Nor with an offer FTW Cloud never signed.
	for range 2 * protocol.BoxClaimWrongMax {
		key := appKey(t)
		forged := b.offer(t, key, nil)
		forged.Sig = approvaltest.New().Sign([]byte("x"))
		p, _ := (protocol.BoxClaim{Code: "0000000000", Offer: forged}).Payload()
		if _, _, err := b.id.CheckTunnel(key, p); !errors.Is(err, ErrBadClaim) {
			t.Fatal(err)
		}
	}
	if st := b.id.ClaimStatus(); st.LockedUntilMs != 0 || !st.Waiting {
		t.Fatalf("a tunnel alone locked the owner out: %+v", st)
	}
	if _, _, err := b.claim(t, labelCode); err != nil {
		t.Fatalf("right code: %v", err)
	}
}

func TestWrongClaimCodesCountWithinAnHour(t *testing.T) {
	b := newClaimBox(t, labelCode)
	for range protocol.BoxClaimWrongBoxMax - 1 {
		b.claim(t, "0000000000")
	}
	// An hour on, those nineteen no longer count.
	b.now = b.now.Add(time.Hour + time.Millisecond)
	for range protocol.BoxClaimWrongBoxMax - 1 {
		b.claim(t, "0000000000")
	}
	if st := b.id.ClaimStatus(); st.LockedUntilMs != 0 || !st.Waiting {
		t.Fatalf("old wrong codes still counted: %+v", st)
	}
	// The twentieth within the hour locks the claim.
	b.now = b.now.Add(59 * time.Minute)
	b.claim(t, "0000000000")
	if st := b.id.ClaimStatus(); st.LockedUntilMs != b.now.UnixMilli()+protocol.BoxClaimLockMs {
		t.Fatalf("twenty within an hour: %+v", st)
	}
}

func TestWrongCodesFromAClockAheadEndWithinAnHour(t *testing.T) {
	b := newClaimBox(t, labelCode)
	for range protocol.BoxClaimWrongBoxMax - 1 {
		b.claim(t, "0000000000")
	}
	// The clock was a day ahead for those nineteen.
	b.now = b.now.Add(-24 * time.Hour)
	b.restart(t, labelCode)
	b.claim(t, "0000000000")
	if st := b.id.ClaimStatus(); st.LockedUntilMs == 0 {
		t.Fatal("wrong codes from a clock ahead counted for nothing")
	}
	// Counted as now, they end within the hour of the lock they made.
	b.now = b.now.Add(time.Hour)
	if st := b.id.ClaimStatus(); st.LockedUntilMs != 0 || !st.Waiting {
		t.Fatalf("lock outlived an hour: %+v", st)
	}
}

func TestWrongCodesLockOnlyTheKeyThatSentThem(t *testing.T) {
	// Anyone with an FTW Cloud account gets offers for keys of their own.
	// Five wrong codes from one lock that key for an hour, not the claim:
	// the owner's assistant, with its own key, still claims.
	b := newClaimBox(t, labelCode)
	guesser := appKey(t)
	for range protocol.BoxClaimWrongMax {
		if err := b.claimAs(t, guesser, "0000000000"); !errors.Is(err, ErrBadClaim) {
			t.Fatal(err)
		}
	}
	st := b.id.ClaimStatus()
	if st.LockedUntilMs != 0 || !st.Waiting || b.id.CloudSnapshot().ClaimLookup == nil {
		t.Fatalf("one key locked the box: %+v", st)
	}
	// The locked key is refused even with the right code, across a
	// restart, and its further tries count nothing.
	b.restart(t, labelCode)
	for range protocol.BoxClaimWrongBoxMax {
		b.claimAs(t, guesser, "0000000000")
	}
	if err := b.claimAs(t, guesser, labelCode); !errors.Is(err, ErrBadClaim) {
		t.Fatalf("locked key claimed: %v", err)
	}
	if st := b.id.ClaimStatus(); st.LockedUntilMs != 0 || !st.Waiting {
		t.Fatalf("a locked key's tries counted: %+v", st)
	}
	// Four wrong codes from the owner's key do not lock it.
	owner := appKey(t)
	for range protocol.BoxClaimWrongMax - 1 {
		b.claimAs(t, owner, "0000000000")
	}
	if err := b.claimAs(t, owner, labelCode); err != nil {
		t.Fatalf("owner's key: %v", err)
	}
}

func TestAKeyLockEndsWithinAnHour(t *testing.T) {
	b := newClaimBox(t, labelCode)
	key := appKey(t)
	for range protocol.BoxClaimWrongMax {
		b.claimAs(t, key, "0000000000")
	}
	b.now = b.now.Add(59 * time.Minute)
	if err := b.claimAs(t, key, labelCode); !errors.Is(err, ErrBadClaim) {
		t.Fatalf("claimed before the hour: %v", err)
	}
	// A lock set by a clock a day ahead ends within an hour too.
	b.now = b.now.Add(-24 * time.Hour)
	b.restart(t, labelCode)
	b.now = b.now.Add(time.Hour)
	if err := b.claimAs(t, key, labelCode); err != nil {
		t.Fatalf("key after its hour: %v", err)
	}
}

func TestClaimFromAnOlderFileStillLoads(t *testing.T) {
	// A test build counted wrong codes as a number.
	b := newClaimBox(t, labelCode)
	raw, err := os.ReadFile(b.id.path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	doc["claim"].(map[string]any)["wrong"] = 4
	raw, _ = json.Marshal(doc)
	if err := os.WriteFile(b.id.path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	b.restart(t, labelCode)
	b.claim(t, "0000000000")
	if st := b.id.ClaimStatus(); st.Code != labelNorm || st.LockedUntilMs != 0 || !st.Waiting {
		t.Fatalf("older file: %+v", st)
	}
}

func TestWrongClaimCodesLockForAnHourAcrossRestarts(t *testing.T) {
	b := newClaimBox(t, labelCode)
	// Wrong codes of every shape count the same: near misses, other
	// lengths and text that is no code at all.
	for _, code := range []string{"7K2PQ9XM4E", "8K2PQ9XM4D", "nonsense", "7K2PQ9XM4"} {
		if _, _, err := b.claim(t, code); !errors.Is(err, ErrBadClaim) {
			t.Fatalf("%q: %v", code, err)
		}
	}
	// Each came from its own key, as from many FTW Cloud accounts: they
	// count towards the box's twenty.
	for range protocol.BoxClaimWrongBoxMax - 5 {
		b.claim(t, "0000000000")
	}
	if st := b.id.ClaimStatus(); st.LockedUntilMs != 0 || !st.Waiting {
		t.Fatalf("locked after nineteen: %+v", st)
	}
	// The count is saved: a restart does not give a guesser new tries.
	b.restart(t, labelCode)
	if _, _, err := b.claim(t, "0000000000"); !errors.Is(err, ErrBadClaim) {
		t.Fatal(err)
	}
	st := b.id.ClaimStatus()
	if st.LockedUntilMs != b.now.UnixMilli()+protocol.BoxClaimLockMs || st.Waiting {
		t.Fatalf("twenty wrong codes: %+v", st)
	}
	if snap := b.id.CloudSnapshot(); snap.ClaimLookup != nil || !snap.Unclaimed {
		t.Fatalf("locked roster: lookup %x unclaimed %v", snap.ClaimLookup, snap.Unclaimed)
	}
	// The right code is refused while locked, after a restart too.
	b.restart(t, labelCode)
	if _, _, err := b.claim(t, labelCode); !errors.Is(err, ErrBadClaim) {
		t.Fatalf("claimed through the lock: %v", err)
	}
	b.now = b.now.Add(59 * time.Minute)
	if _, _, err := b.claim(t, labelCode); !errors.Is(err, ErrBadClaim) {
		t.Fatalf("claimed before the hour: %v", err)
	}
	b.now = b.now.Add(time.Minute)
	if _, _, err := b.claim(t, labelCode); err != nil {
		t.Fatalf("right code after the hour: %v", err)
	}
}

func TestClaimLockFromAClockAheadEndsWithinAnHour(t *testing.T) {
	b := newClaimBox(t, labelCode)
	for range protocol.BoxClaimWrongBoxMax {
		b.claim(t, "0000000000")
	}
	// The clock was a day ahead when the lock was set.
	b.now = b.now.Add(-24 * time.Hour)
	b.restart(t, labelCode)
	b.now = b.now.Add(time.Hour)
	if st := b.id.ClaimStatus(); st.LockedUntilMs != 0 || !st.Waiting {
		t.Fatalf("lock outlived an hour: %+v", st)
	}
}

func TestBoxWithAnOwnerTakesNoClaim(t *testing.T) {
	owners := map[string]func(t *testing.T, b *claimBox){
		"house password": func(t *testing.T, b *claimBox) { b.password = true },
		"paired phone":   func(t *testing.T, b *claimBox) { pair(t, b.id, apiauth.RoleOwner) },
		"agent from the box page": func(t *testing.T, b *claimBox) {
			key := appKey(t)
			if _, err := b.id.AddAgent(AtTheBoxPage, protocol.AgentAdd{Key: key, Role: apiauth.RoleAgent,
				Scopes: []string{protocol.ScopeLiveRead}, ExpiresAtMs: b.now.UnixMilli() + 3_600_000,
				Principal: protocol.Principal{Client: "ChatGPT"}, AtMs: b.now.UnixMilli()}); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, own := range owners {
		t.Run(name, func(t *testing.T) {
			b := newClaimBox(t, labelCode)
			own(t, b)
			st := b.id.ClaimStatus()
			want := ClaimOwnerDevice
			if b.password {
				want = ClaimOwnerPassword
			}
			if st.Waiting || st.Owner != want {
				t.Fatalf("owned box waits: %+v", st)
			}
			if snap := b.id.CloudSnapshot(); snap.ClaimLookup != nil || snap.Unclaimed {
				t.Fatal("owned box lists a claim")
			}
			before := b.id.AuthorisedCount()
			if _, _, err := b.claim(t, labelCode); !errors.Is(err, ErrBadClaim) {
				t.Fatalf("claimed an owned box: %v", err)
			}
			// Guesses at an owned box count nothing: there is no claim to lock.
			for range protocol.BoxClaimWrongMax {
				b.claim(t, "0000000000")
			}
			if b.id.ClaimStatus().LockedUntilMs != 0 || b.id.AuthorisedCount() != before {
				t.Fatal("guesses at an owned box changed it")
			}
		})
	}
}

func TestHousePasswordChangeReachesTheRoster(t *testing.T) {
	b := newClaimBox(t, labelCode)
	changes := 0
	b.id.OnChange(func() { changes++ })
	b.id.RecheckClaim()
	if changes != 0 {
		t.Fatal("no change announced one")
	}
	b.password = true
	b.id.RecheckClaim()
	if changes != 1 || b.id.CloudSnapshot().ClaimLookup != nil {
		t.Fatalf("password set: %d changes", changes)
	}
	// Taking the password away leaves the box owned, across a restart:
	// otherwise a guest could read the code and claim it.
	b.password = false
	b.id.RecheckClaim()
	st := b.id.ClaimStatus()
	if changes != 2 || b.id.CloudSnapshot().ClaimLookup != nil || st.Owner != ClaimOwnerDevice || st.Waiting {
		t.Fatalf("password gone: %d changes, %+v", changes, st)
	}
	b.restart(t, labelCode)
	if st := b.id.ClaimStatus(); st.Owner != ClaimOwnerDevice || st.Waiting {
		t.Fatalf("password gone, restarted: %+v", st)
	}
	// Only a reset opens it again.
	if st, err := b.id.ResetClaim(true, nil); err != nil || !st.Waiting {
		t.Fatalf("reset: %+v %v", st, err)
	}
}

func TestPasswordSeenAtStartMarksTheBoxOwned(t *testing.T) {
	b := newClaimBox(t, labelCode)
	b.password = true
	b.restart(t, labelCode)
	b.password = false
	b.restart(t, labelCode)
	if st := b.id.ClaimStatus(); st.Owner != ClaimOwnerDevice || st.Waiting {
		t.Fatalf("a password seen at start did not stick: %+v", st)
	}
	// A reset while the password is set leaves the box owned.
	b.password = true
	if st, _ := b.id.ResetClaim(true, nil); st.Waiting || st.Owner != ClaimOwnerPassword {
		t.Fatalf("reset with a password: %+v", st)
	}
	b.password = false
	b.id.RecheckClaim()
	if st := b.id.ClaimStatus(); st.Waiting {
		t.Fatalf("password gone after the reset: %+v", st)
	}
}

func TestClaimLinkOffTakesNoClaim(t *testing.T) {
	b := newClaimBox(t, labelCode)
	st, err := b.id.SetClaimLink(false, true)
	if err != nil || st.Link || st.Waiting {
		t.Fatalf("link off: %+v %v", st, err)
	}
	if snap := b.id.CloudSnapshot(); snap.ClaimLookup != nil || snap.Unclaimed {
		t.Fatal("link off still lists the claim")
	}
	if _, _, err := b.claim(t, labelCode); !errors.Is(err, ErrBadClaim) {
		t.Fatalf("claimed with the link off: %v", err)
	}
	// The owner's choice outlives a restart and the label's default.
	b.restart(t, labelCode)
	if st := b.id.ClaimStatus(); st.Link {
		t.Fatal("link came back on after a restart")
	}
	if st, _ := b.id.SetClaimLink(true, true); !st.Waiting {
		t.Fatalf("link on: %+v", st)
	}
}

func TestClaimResetStartsOver(t *testing.T) {
	// A self-installed box: a new code each time.
	yes := true
	b := &claimBox{now: time.UnixMilli(1_792_000_000_000), synced: true, offerKey: approvaltest.New(), link: &yes}
	b.id, b.keyPath = newIdentity(t)
	b.wire(t, "")
	first := b.id.ClaimStatus().Code
	g, _, err := b.claim(t, first)
	if err != nil {
		t.Fatal(err)
	}
	for range protocol.BoxClaimWrongMax {
		b.claim(t, "0000000000")
	}
	// The caller removes every agent first, then resets.
	if _, err := b.id.Revoke(g.DeviceID, AtTheBox); err != nil {
		t.Fatal(err)
	}
	st, err := b.id.ResetClaim(true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if st.Code == first || st.FromBox || !st.Waiting || st.Owner != "" || st.LockedUntilMs != 0 {
		t.Fatalf("reset: %+v", st)
	}
	if _, _, err := b.claim(t, first); !errors.Is(err, ErrBadClaim) {
		t.Fatal("the old code still claims")
	}
	if _, _, err := b.claim(t, st.Code); err != nil {
		t.Fatalf("new code: %v", err)
	}

	// A box from the image draws a new code too: the label's no longer
	// works, also after a restart. The link stays on and the lock goes.
	label := newClaimBox(t, labelCode)
	for range protocol.BoxClaimWrongBoxMax {
		label.claim(t, "0000000000")
	}
	if label.id.ClaimStatus().LockedUntilMs == 0 {
		t.Fatal("not locked")
	}
	st, err = label.id.ResetClaim(true, nil)
	if err != nil || st.Code == labelNorm || st.FromBox || !st.LabelRetired || !st.Link || !st.Waiting || st.LockedUntilMs != 0 {
		t.Fatalf("label reset: %+v %v", st, err)
	}
	label.restart(t, labelCode)
	if again := label.id.ClaimStatus(); again.Code != st.Code || !again.LabelRetired || !again.Waiting {
		t.Fatalf("label reset, restarted: %+v", again)
	}
	if _, _, err := label.claim(t, labelCode); !errors.Is(err, ErrBadClaim) {
		t.Fatal("the label's code still claims")
	}
	if _, _, err := label.claim(t, st.Code); err != nil {
		t.Fatalf("new code: %v", err)
	}

	// A phone keeps the box owned through a reset.
	phone := newClaimBox(t, labelCode)
	pair(t, phone.id, apiauth.RoleOwner)
	if st, _ := phone.id.ResetClaim(true, nil); st.Waiting || st.Owner != ClaimOwnerDevice {
		t.Fatalf("reset with a phone: %+v", st)
	}
}

func TestTwoClaimsWithTheRightCodeSaveOne(t *testing.T) {
	b := newClaimBox(t, labelCode)
	k1, k2 := appKey(t), appKey(t)
	_, c1, err := b.id.CheckTunnel(k1, b.payload(t, labelCode, k1, nil))
	if err != nil {
		t.Fatal(err)
	}
	_, c2, err := b.id.CheckTunnel(k2, b.payload(t, labelCode, k2, nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c1(); err != nil {
		t.Fatal(err)
	}
	if _, err := c2(); !errors.Is(err, ErrBadClaim) {
		t.Fatalf("second claim saved: %v", err)
	}
	if len(b.id.Agents()) != 1 {
		t.Fatalf("%d agents", len(b.id.Agents()))
	}
}

func TestMatchClaimCodeTakesTheCodeAsTyped(t *testing.T) {
	b := newClaimBox(t, labelCode)
	for _, typed := range []string{labelCode, labelNorm, "7k2pq 9xm4d"} {
		if !b.id.MatchClaimCode(typed) {
			t.Fatalf("%q did not match", typed)
		}
	}
	for _, typed := range []string{"", "7K2PQ9XM4E", "nonsense"} {
		if b.id.MatchClaimCode(typed) {
			t.Fatalf("%q matched", typed)
		}
	}
	st, _ := b.id.ResetClaim(true, nil)
	if b.id.MatchClaimCode(labelCode) || !b.id.MatchClaimCode(st.Code) {
		t.Fatal("the reset's code is not the one that matches")
	}
}

func TestABackupKeepsTheClaimButNotItsCode(t *testing.T) {
	// A box from the image with an assistant: the restored box takes the
	// label's code again and stays owned.
	b := newClaimBox(t, labelCode)
	if _, _, err := b.claim(t, labelCode); err != nil {
		t.Fatal(err)
	}
	restore := func(b *claimBox) {
		t.Helper()
		raw, err := os.ReadFile(b.id.path)
		if err != nil {
			t.Fatal(err)
		}
		kept, err := WithoutClaimCode(raw)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(kept, []byte(b.id.ClaimStatus().Code)) {
			t.Fatal("the backup holds the claim code")
		}
		if err := os.WriteFile(b.id.path, kept, 0o600); err != nil {
			t.Fatal(err)
		}
		b.restart(t, labelCode)
	}
	restore(b)
	if st := b.id.ClaimStatus(); st.Code != labelNorm || st.Owner != ClaimOwnerDevice || b.id.AuthorisedCount() != 1 {
		t.Fatalf("restored label box: %+v", st)
	}

	// After a reset the label's code stays retired: the restored box draws
	// a new one, still owned once the password has gone.
	b.password = true
	reset, _ := b.id.ResetClaim(true, nil)
	b.password = false
	b.id.RecheckClaim()
	restore(b)
	if st := b.id.ClaimStatus(); st.Code == labelNorm || st.Code == reset.Code || !st.LabelRetired || st.Waiting {
		t.Fatalf("restored after a reset: %+v", st)
	}

	// applink.json without a claim passes through as it was.
	raw := []byte(`{"noiseSecret":"x"}`)
	if kept, err := WithoutClaimCode(raw); err != nil || string(kept) != string(raw) {
		t.Fatalf("no claim: %s %v", kept, err)
	}
}

func TestResetAndLinkOnNeedProofOnAnOwnedBox(t *testing.T) {
	b := newClaimBox(t, labelCode)
	if _, _, err := b.claim(t, labelCode); err != nil {
		t.Fatal(err)
	}
	ended := false
	end := func() error { ended = true; return nil }
	if _, err := b.id.ResetClaim(false, end); !errors.Is(err, ErrClaimOwned) || ended {
		t.Fatalf("reset an owned box without proof: %v, ended %v", err, ended)
	}
	if _, err := b.id.SetClaimLink(false, false); err != nil {
		t.Fatalf("link off narrows, without proof: %v", err)
	}
	if _, err := b.id.SetClaimLink(true, false); !errors.Is(err, ErrClaimOwned) {
		t.Fatalf("link on for an owned box without proof: %v", err)
	}
	if st := b.id.ClaimStatus(); st.Link {
		t.Fatal("the refused link went on")
	}
	if _, err := b.id.ResetClaim(true, end); err != nil || !ended {
		t.Fatalf("reset with proof: %v, ended %v", err, ended)
	}
}

func TestNoClaimLandsDuringAReset(t *testing.T) {
	// A guest resets a box with no owner. A claim checked just before must
	// not land while the reset ends access, nor may a new one: either would
	// make the box owned between the check and the reset.
	b := newClaimBox(t, labelCode)
	early := appKey(t)
	_, commit, err := b.id.CheckTunnel(early, b.payload(t, labelCode, early, nil))
	if err != nil {
		t.Fatal(err)
	}
	st, err := b.id.ResetClaim(false, func() error {
		if _, err := commit(); !errors.Is(err, ErrBadClaim) {
			t.Errorf("a claim checked before the reset landed during it: %v", err)
		}
		if _, _, err := b.claim(t, labelCode); !errors.Is(err, ErrBadClaim) {
			t.Errorf("a claim landed during the reset: %v", err)
		}
		if b.id.ClaimStatus().Waiting {
			t.Error("the box waits during its reset")
		}
		return nil
	})
	if err != nil || !st.Waiting || st.Owner != "" || b.id.AuthorisedCount() != 0 {
		t.Fatalf("reset: %+v %v", st, err)
	}
	if _, _, err := b.claim(t, st.Code); err != nil {
		t.Fatalf("new code after the reset: %v", err)
	}
}
