package ftwcli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"time"
)

// claimInfo is GET /api/claim (ADR 0014).
type claimInfo struct {
	Code          string `json:"code"`
	FromLabel     bool   `json:"fromLabel"`
	LabelRetired  bool   `json:"labelRetired"`
	Owner         string `json:"owner"`
	Link          bool   `json:"link"`
	LockedUntilMs int64  `json:"lockedUntilMs"`
	Waiting       bool   `json:"waiting"`
	Reachable     bool   `json:"reachable"`
}

const claimUsage = "ftw claim [--wait DURATION] [--json] [--url URL], or ftw claim reset [--json] [--url URL]"

// runClaim shows the box's claim code, which its owner types when their
// assistant asks, or with reset starts the claim over: every agent goes, any
// lock from wrong codes ends, and the box makes a new code. Both reach Core
// on loopback, which needs no sign-in and reads the code also on a box with
// an owner. A script reads the line "Claim code:
// XXXXX-XXXXX", or with --json one JSON object with a code field.
func runClaim(args []string, out io.Writer, e env) error {
	reset := len(args) > 0 && args[0] == "reset"
	command := "ftw claim"
	if reset {
		args = args[1:]
		command = "ftw claim reset"
	}
	var wait time.Duration
	var asJSON bool
	base, err := parse(args, out, claimUsage, func(fs *flag.FlagSet) {
		if !reset {
			fs.DurationVar(&wait, "wait", 0, "")
		}
		fs.BoolVar(&asJSON, "json", false, "")
	})
	if err != nil {
		return err
	}
	c := newClient(base, e)
	ctx := context.Background()
	var info claimInfo
	if reset {
		err = c.call(ctx, http.MethodPost, "/api/claim/reset", map[string]any{}, &info, e.requestTimeout)
	} else {
		err = c.get(ctx, "/api/claim", &info)
		// install.sh asks right after it starts Core.
		for deadline := e.now().Add(wait); err != nil && !isAPIError(err) && e.now().Before(deadline); {
			e.sleep(e.pollInterval)
			err = c.get(ctx, "/api/claim", &info)
		}
	}
	var api *apiError
	switch {
	case err == nil:
	case askedToSignIn(err):
		return fmt.Errorf("%s asked to sign in. %s", base, onTheBox(base, command))
	case errors.As(err, &api) && api.status == http.StatusNotFound:
		if c.waitingForSetup(ctx) {
			return fmt.Errorf("Core is waiting for setup and has no claim code yet; open %s/setup", base)
		}
		return errors.New("this Core has no claim code")
	default:
		return err
	}
	if asJSON {
		return json.NewEncoder(out).Encode(info)
	}
	if reset {
		fmt.Fprintln(out, "Every assistant's access is gone, and the claim starts over.")
	}
	printClaim(out, info, e.now())
	if info.Owner != "" && info.Code == "" {
		fmt.Fprintf(out, "The box shows its code only to itself. %s\n", onTheBox(base, command))
	}
	return nil
}

func isAPIError(err error) bool {
	var api *apiError
	return errors.As(err, &api)
}

func printClaim(out io.Writer, info claimInfo, now time.Time) {
	if info.Code != "" {
		fmt.Fprintf(out, "Claim code: %s\n", info.Code)
	}
	if info.LabelRetired {
		fmt.Fprintln(out, "The code on the box's label no longer works.")
	}
	switch {
	case info.Owner == "password":
		fmt.Fprintln(out, "This box has a house password, so it has an owner and takes no claim.")
	case info.Owner != "":
		fmt.Fprintln(out, "This box has an owner, so it takes no claim.")
	case !info.Reachable:
		fmt.Fprintln(out, "This box cannot take a claim now: its app link or FTW Cloud is off.")
	case !info.Link:
		fmt.Fprintln(out, "The claim link is off. Turn it on on the box's page, under Settings → Access.")
	case info.LockedUntilMs > 0:
		fmt.Fprintf(out, "Five wrong codes were tried. The box takes no claim until %s.\n",
			time.UnixMilli(info.LockedUntilMs).In(now.Location()).Format("15:04"))
	default:
		fmt.Fprintln(out, "The box waits for its owner on FTW Cloud. Type this code when your assistant asks.")
	}
	if info.Owner != "" && info.Code != "" {
		fmt.Fprintln(out, "Keep the code: on your home network it proves the box is yours.")
	}
}
