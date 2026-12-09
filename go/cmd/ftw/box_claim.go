package main

// The claim code (ADR 0014). A box from the image has its code in
// ftw-box.json on the boot partition, beside its Wi-Fi password. A
// self-installed box draws one at its first start, and install.sh leaves its
// answer to "Set up with your assistant?" in claim-link beside config.yaml.
// While the box has no owner and its claim link is on, it waits for its
// owner on FTW Cloud.
//
// The code is never logged.

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/srcfl/ftw/go/internal/api"
	"github.com/srcfl/ftw/go/internal/appenroll"
	"github.com/srcfl/ftw/go/internal/cloudlink"
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/protocol"
)

// defaultBoxFile is where the box image's provision.py writes ftw-box.json.
const defaultBoxFile = "/boot/firmware/ftw-box.json"

// claimLinkFile holds install.sh's answer, "on" or "off", beside
// config.yaml.
const claimLinkFile = "claim-link"

// readBoxClaim is ftw-box.json's claim field, or "" without one.
func readBoxClaim(path string) string {
	if path == "" {
		return ""
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("could not read the box file", "path", path, "err", err)
		}
		return ""
	}
	var f struct {
		Claim string `json:"claim"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		slog.Warn("the box file is not JSON", "path", path)
		return ""
	}
	return f.Claim
}

// readClaimLinkAnswer is install.sh's answer, or nil when it gave none.
func readClaimLinkAnswer(configDir string) *bool {
	raw, err := os.ReadFile(filepath.Join(configDir, claimLinkFile))
	if err != nil {
		return nil
	}
	var on bool
	switch strings.TrimSpace(string(raw)) {
	case "on":
		on = true
	case "off":
	default:
		slog.Warn("ignoring an unknown claim-link answer", "path", filepath.Join(configDir, claimLinkFile))
		return nil
	}
	return &on
}

// claimLinkAtFirstStart says a box with no settings should start at once,
// empty and with control off, so it can wait for its owner on FTW Cloud:
// install.sh said yes, or the box image wrote a code and install.sh said
// nothing.
func claimLinkAtFirstStart(boxFile, configDir string) bool {
	if answer := readClaimLinkAnswer(configDir); answer != nil {
		return *answer
	}
	_, err := protocol.NormalizeBoxClaimCode(readBoxClaim(boxFile))
	return err == nil
}

// startEmptyForClaim saves the settings a new box starts with when its owner
// asks their assistant for setup (bootstrapAssistant): no devices, control
// off, the app link on. No house password: the owner adds one later, or the
// claim is the owner's way in. The welcome page still offers the wizard.
func startEmptyForClaim(configPath string) error {
	return saveInitialConfig(configPath, config.NewSetup())
}

// setUpClaim gives enrolment its claim code and what the box knows of it.
func setUpClaim(enroll *appenroll.Identity, boxFile, configDir string, st *state.Store) {
	if enroll == nil {
		return
	}
	src := appenroll.ClaimSource{
		BoxCode:       readBoxClaim(boxFile),
		Link:          readClaimLinkAnswer(configDir),
		HousePassword: func() bool { return api.HousePasswordSet(st) },
	}
	if err := enroll.SetUpClaim(src); err != nil {
		// The error never carries the code.
		slog.Warn("claim code", "err", err)
	}
}

// boxClaim is the claim on the box's own page.
type boxClaim struct {
	enroll *appenroll.Identity
	agents *agentPorts
	link   *cloudlink.Link
}

// claimForAPI hands the box page its claim, or an untyped nil without
// enrolment.
func claimForAPI(enroll *appenroll.Identity, agents *agentPorts, link *cloudlink.Link) api.ClaimAdmin {
	if enroll == nil {
		return nil
	}
	return boxClaim{enroll: enroll, agents: agents, link: link}
}

func (c boxClaim) info(st appenroll.ClaimStatus) api.ClaimInfo {
	// A claim arrives through FTW Cloud's tunnel: this build must name the
	// service, the app link must be on and FTW Cloud not turned off.
	reachable := c.link != nil && c.link.TakesTun()
	// The code goes to the API, which shows it only to a caller who may
	// read it (api_claim.go).
	return api.ClaimInfo{Code: protocol.FormatBoxClaimCode(st.Code), FromLabel: st.FromBox,
		LabelRetired: st.LabelRetired, Owner: st.Owner, Link: st.Link, LockedUntilMs: st.LockedUntilMs,
		Waiting: st.Waiting && reachable, Reachable: reachable}
}

// endAccess ends every invitation and agent, with their sessions and holds.
func (c boxClaim) endAccess(by string) error {
	if err := c.enroll.CancelAllAgentInvites(); err != nil {
		return err
	}
	if c.agents != nil && c.agents.access != nil {
		b := boxPageAgents{p: c.agents}
		for _, row := range c.agents.access.Agents() {
			if err := b.RevokeAgent(by, row.ID); err != nil {
				return err
			}
		}
		return nil
	}
	// The app link is off: no session to end.
	for _, row := range c.enroll.Agents() {
		if _, err := c.enroll.Revoke(row.ID, appenroll.AtTheBox); err != nil && !errors.Is(err, appenroll.ErrUnknownDevice) {
			return err
		}
	}
	return nil
}

func (c boxClaim) Claim() api.ClaimInfo { return c.info(c.enroll.ClaimStatus()) }

func (c boxClaim) MatchClaimCode(typed string) bool { return c.enroll.MatchClaimCode(typed) }

func (c boxClaim) SetClaimLink(by string, on, proved bool) (api.ClaimInfo, error) {
	st, err := c.enroll.SetClaimLink(on, proved)
	if errors.Is(err, appenroll.ErrClaimOwned) {
		return c.info(st), api.ErrClaimOwned
	}
	if err == nil {
		slog.Info("audit: claim link set", "on", on, "by", by)
	}
	return c.info(st), err
}

// ResetClaim ends every invitation and agent, with their sessions and holds,
// then starts the claim over. Without proved, the identity refuses a box
// with an owner before anything ends.
func (c boxClaim) ResetClaim(by string, proved bool) (api.ClaimInfo, error) {
	st, err := c.enroll.ResetClaim(proved, func() error { return c.endAccess(by) })
	if errors.Is(err, appenroll.ErrClaimOwned) {
		return c.info(st), api.ErrClaimOwned
	}
	if err != nil {
		return api.ClaimInfo{}, err
	}
	if c.agents != nil && c.agents.access != nil {
		boxPageAgents{p: c.agents}.record(by, "claim.reset", "", nil)
	}
	slog.Info("audit: claim reset", "by", by, "owner", st.Owner)
	return c.info(st), nil
}
