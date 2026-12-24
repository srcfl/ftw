package api

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/protocol"
)

// An owner's assistant may change every setting the box's page can change,
// with the setup grant and the owner's yes in the chat. The call names one of
// the box's own routes, and the same handler answers the page and the
// assistant, so a new settings route is open here the day it is registered.
//
// What stays closed is closed as a class, with the way to do it instead:
// who has access to the box, control of energy, which has its own grant, its
// limits and its end, and work that has a typed call of its own.

// The refusals of a settings call. The text says what to do instead.
const (
	agentWriteNeedsYes = "needs_confirmation"
	agentWriteUnknown  = "not_found"
	agentWriteClosed   = "not_open"
	agentWriteInvalid  = "invalid"
)

// agentWritesToo opens routes the tiers below would keep at home. They keep
// the owner's list of cars and move no energy. The value is the scope the
// handler asks of its caller; it joins the request's context, never the
// stored grant.
var agentWritesToo = map[string]string{
	"POST /api/cars":                protocol.ScopeCarsWrite,
	"PATCH /api/cars/{id}":          protocol.ScopeCarsWrite,
	"DELETE /api/cars/{id}":         protocol.ScopeCarsWrite,
	"POST /api/loadpoints/{id}/car": protocol.ScopeDispatchWrite,
	// What a consumer will draw only informs the plan; it commands nothing
	// and ends on its own within 48 h. It still changes how the battery is
	// planned, so it asks for the dispatch grant too.
	"PUT /api/consumers/{name}":    protocol.ScopeDispatchWrite,
	"DELETE /api/consumers/{name}": protocol.ScopeDispatchWrite,
}

const (
	useSetup     = "Change it in the setup draft: setup.edit, setup.validate, then setup.commit after the user's yes."
	useDriverLab = "Use the driver_lab call, which tests, tries, keeps and reverts a Lua driver."
	useCoreFix   = "Use the core_fix call."
	useCarGoal   = "Ask for it with car.goal.set as agent.request. It waits for the owner's approval."
	useStandby   = "Use " + protocol.OpStandbySet + ", which an assistant sends within " + protocol.MsgSetupEdit + ". Taking control needs the user's yes in the chat."
	onlyOwner    = "Only the owner decides who has access to this box, on the box's page or in the FTW app."
)

// agentWritesElsewhere closes settings routes that have another way, and
// says which.
var agentWritesElsewhere = map[string]string{
	"POST /api/config":           useSetup,
	"POST /api/setup/draft":      useSetup,
	"POST /api/setup/validate":   useSetup,
	"POST /api/setup/commit":     useSetup,
	"POST /api/setup/reset":      "Use setup.reset.",
	"POST /api/setup/restart":    "Use setup.restart.",
	"POST /api/setup/connection": "Read setup.status, which carries the same check.",
	// These reach a device or a vendor with the settings in the body, and
	// fill in the stored secrets. The draft's own test blocks writes and
	// sends a secret only where it was saved for.
	"POST /api/drivers/test":            "Use the setup draft's test or the driver_lab call's test.",
	"POST /api/drivers/verify_tesla":    "Use the setup draft's test.",
	"POST /api/ev/chargers":             "Use the setup draft's discovery or test.",
	"POST /api/oauth/myuplink/exchange": "Use the setup draft's vendor sign-in.",
	// The FTW app's first setup: the box looks for devices on the home's
	// network and the owner adds them one at a time, beside the box. An
	// assistant looks and adds through the draft, which waits for the
	// owner's yes.
	"POST /api/discovery":          "Use the setup draft's discovery.",
	"POST /api/devices/add":        useSetup,
	"POST /api/setup/plan":         useSetup,
	"POST /api/drivers/{id}/draft": useDriverLab, "POST /api/drivers/{id}/draft/keep": useDriverLab,
	"POST /api/drivers/{id}/draft/revert": useDriverLab, "POST /api/drivers/{id}/lint": useDriverLab,
	"POST /api/version/fix/keep": useCoreFix, "POST /api/version/fix/revert": useCoreFix,
	"POST /api/standby":                    useStandby,
	"PUT /api/cars/{id}/goal":              useCarGoal,
	"PUT /api/loadpoints/{id}/schedule":    useCarGoal,
	"DELETE /api/loadpoints/{id}/schedule": useCarGoal,
	// The owner's own controls over what an assistant did or asks for.
	"POST /api/driver-lab/review": "Only the owner reviews an assistant's driver, on the box's page.",
	"POST /api/community/cases":   "Use the community_case call. The owner's own controls stay on the box's page.",
	// Routes that decide access and ask for it themselves, so they carry no
	// Access mark.
	"POST /api/app-link/pairing": onlyOwner, "POST /api/agents/offer": onlyOwner,
	"POST /api/auth/login": onlyOwner, "POST /api/auth/logout": onlyOwner,
}

// agentWriteRoute is one change in the catalogue an assistant reads.
type agentWriteRoute struct {
	Method      string            `json:"method"`
	Path        string            `json:"path"`
	Scope       string            `json:"scope,omitempty"`
	Description string            `json:"description,omitempty"`
	Body        map[string]string `json:"body,omitempty"`
	// Instead says how to do it when this call does not.
	Instead string `json:"instead,omitempty"`
}

// agentWriteHints describe the open routes. They never decide which are
// open; a test keeps every open route described.
var agentWriteHints = map[string]agentWriteRoute{
	"POST /api/cars": {Description: "Add a car to the owner's list. Set its goal afterwards with car.goal.set", Body: map[string]string{
		"id": "Required: 32 random lowercase hex digits you make", "name": "What the owner calls it", "make": "Maker", "vin": "17 characters",
		"capacity_wh": "Usable battery, Wh", "max_w": "The most the car charges at, W; 0 is not set", "phases": "Phases the car uses: 1, 2 or 3; 0 is not set",
		"identifiers": "List of charge tags", "sources": "List of drivers that report this car"}},
	"PATCH /api/cars/{id}": {Description: "Change what the box knows about a car. Fields left out stay as they are. Ids come from GET /api/cars", Body: map[string]string{
		"name": "What the owner calls it", "make": "Maker", "vin": "17 characters", "capacity_wh": "Usable battery, Wh",
		"max_w": "The most the car charges at, W; 0 is not set", "phases": "Phases the car uses: 1, 2 or 3; 0 is not set",
		"identifiers": "The whole list of charge tags", "sources": "The whole list of drivers that report this car"}},
	"DELETE /api/cars/{id}": {Description: "Remove a car from the owner's list"},
	"PUT /api/consumers/{name}": {Description: "Tell FTW what a part of the home's load does, such as a sauna, a heat pump or a charger someone else controls. FTW measures it, forecasts it and plans the battery around it; it never controls it. Every field is optional", Body: map[string]string{
		"kind":              "heat_pump, sauna, ev_charger, stove, water_heater or other; a consumer measured by a configured driver keeps its own",
		"phases":            "The phases it draws on, such as [1]; left out is all three, balanced",
		"power_w":           "What it draws now, W. Send on change and at least every 15 minutes; not for a consumer a driver measures",
		"phase_w":           "What it draws now on each phase, W, in place of power_w",
		"forecast":          "Its own prediction: a list of start_ms, end_ms, w, at most 48 h ahead. It replaces FTW's own inside each window. What is known some hours ahead helps the plan most. An empty list takes it back; send it again after FTW restarts",
		"forecast_until_ms": "With a forecast that is a whole plan, such as a charge plan: until then, time outside its windows is 0 W"}},
	"DELETE /api/consumers/{name}": {Description: "Drop what a consumer reported and its own forecast. With ?forget=true FTW also forgets what it learned about it"},
	"POST /api/loadpoints/{id}/car": {Description: "Say which car is on a charger for this plug-in", Body: map[string]string{
		"session": "Required: the plug-in's id from GET /api/loadpoints", "car_id": "Required: the car's id, or empty for a visitor"}},
	"POST /api/loadpoints/{id}/vehicle":                    {Description: "Set the battery size a charger counts with for its usual car", Body: map[string]string{"capacity_wh": "Usable battery, 1000 to 300000 Wh"}},
	"POST /api/battery_covers_ev":                          {Description: "Let the house battery feed the car, or stop it", Body: map[string]string{"enabled": "true or false"}},
	"POST /api/battery_models/reset":                       {Description: "Forget what the box learned about a battery and start again", Body: map[string]string{"battery": "Battery name from GET /api/battery_models", "all": "true resets every battery"}},
	"POST /api/loadmodel/reset":                            {Description: "Forget the learned home-use forecast and start again"},
	"POST /api/loadmodel/profile":                          {Description: "Choose which home-use forecast the plan uses", Body: map[string]string{"profile": "A profile from GET /api/loadmodel"}},
	"POST /api/pvmodel/reset":                              {Description: "Forget the learned solar forecast and start again"},
	"POST /api/mpc/replan":                                 {Description: "Make a new plan now"},
	"PUT /api/notifications/rules":                         {Description: "Change alerts. Each rule sent replaces the rule of its type; the others stay", Body: map[string]string{"enabled": "true or false for all alerts", "events": "List of whole rules, as GET /api/notifications/rules gives them"}},
	"POST /api/notifications/test":                         {Description: "Send a test alert to the owner's devices"},
	"POST /api/drivers/{name}/restart":                     {Description: "Restart a device's driver"},
	"POST /api/drivers/{name}/enable":                      {Description: "Turn a device on again in FTW"},
	"POST /api/drivers/{name}/disable":                     {Description: "Turn a device off in FTW. Without the site meter FTW stops controlling"},
	"POST /api/device_repository/refresh":                  {Description: "Look for new driver versions", Body: map[string]string{"repository_id": "Optional: one repository"}},
	"POST /api/restart":                                    {Description: "Restart Core. Control and readings stop briefly"},
	"POST /api/version/restart":                            {Description: "Restart the installed Core through the updater"},
	"POST /api/version/channel":                            {Description: "Choose the release channel", Body: map[string]string{"channel": "stable or beta"}},
	"POST /api/version/update":                             {Description: "Install the latest release on the chosen channel, which GET /api/version/check names, and restart into it. Follow GET /api/version/update/status", Body: map[string]string{"retry": "true tries a release that failed on this box again"}},
	"POST /api/version/binary-rollback":                    {Description: "Go back to the release that ran before"},
	"POST /api/version/skip":                               {Description: "Stop offering one release", Body: map[string]string{"version": "The release from GET /api/version/check"}},
	"POST /api/version/unskip":                             {Description: "Offer a skipped release again"},
	"DELETE /api/version/snapshots/{id}":                   {Description: "Delete an old rollback point to free space. It cannot be undone"},
	"POST /api/device_repository/drivers/{id}/install":     {Description: "Install a signed driver version and restart the devices that use it", Body: map[string]string{"channel": "stable or beta, or use repository_id", "repository_id": "A repository instead of a channel", "version": "Optional: one version"}},
	"POST /api/device_repository/drivers/{id}/activate":    {Description: "Run a driver version that is already installed", Body: map[string]string{"version": "Version from GET /api/device_repository/drivers/{id}/versions", "sha256": "Its digest, when two share a version"}},
	"POST /api/device_repository/drivers/{id}/rollback":    {Description: "Go back to the driver version that ran before", Body: map[string]string{"logical_path": "Needed only when one driver id has more than one file"}},
	"POST /api/drivers/{id}/own_file/set_aside":            {Description: "Leave the owner's own driver file and run FTW's version. The file is kept", Body: map[string]string{"logical_path": "Needed only when one driver id has more than one file"}},
	"POST /api/drivers/{id}/own_file/use":                  {Description: "Run the owner's own driver file again after it was set aside", Body: map[string]string{"logical_path": "Needed only when one driver id has more than one file"}},
	"POST /api/device_repository/drivers/{id}/use_bundled": {Description: "Go back to the driver that came with this Core", Body: map[string]string{"logical_path": "Needed only when one driver id has more than one file"}},
}

// agentWrite says whether an assistant may run a route with the setup grant,
// and what to do instead when it may not.
func agentWrite(pattern string, mark routeMark) (open bool, instead string) {
	method, _, _ := strings.Cut(pattern, " ")
	switch {
	case mark.static, method == http.MethodGet, method == http.MethodHead:
		return false, "That is not a change the box knows."
	case mark.access:
		return false, onlyOwner
	case agentWritesToo[pattern] != "":
		return true, ""
	case agentWritesElsewhere[pattern] != "":
		return false, agentWritesElsewhere[pattern]
	}
	switch mark.tier {
	case apiauth.TierConfigure:
		if mark.replacesAll {
			return false, useSetup
		}
		return true, ""
	case apiauth.TierActuate:
		// Energy moves under a grant of its own, with a cap and an end.
		switch protocol.RegistryAgentOps[mark.cmdOp] {
		case protocol.ScopeDispatchHold:
			return false, "This moves energy. Send " + mark.cmdOp + " as a command under the control grant."
		case protocol.ScopeGoalsRequest:
			return false, "Ask for it with " + mark.cmdOp + " as agent.request. It waits for the owner's approval."
		}
		return false, "This moves energy, and no assistant command does it yet. The owner can do it on the box's page."
	}
	return false, "The owner can do this only on the box's own page."
}

// agentWriteCatalog lists every change the box's API has: those this call
// runs, and for the rest the way to do them.
func (s *Server) agentWriteCatalog() (open, closed []agentWriteRoute) {
	for pattern, mark := range s.marks {
		method, path, ok := strings.Cut(pattern, " ")
		if !ok || mark.static || method == http.MethodGet {
			continue
		}
		ok, instead := agentWrite(pattern, mark)
		if !ok {
			closed = append(closed, agentWriteRoute{Method: method, Path: path, Instead: instead})
			continue
		}
		route := agentWriteHints[pattern]
		route.Method, route.Path, route.Scope = method, path, protocol.ScopeSetupWrite
		open = append(open, route)
	}
	for _, list := range [][]agentWriteRoute{open, closed} {
		sort.Slice(list, func(i, j int) bool {
			return list[i].Path+list[i].Method < list[j].Path+list[j].Method
		})
	}
	return open, closed
}

func writeAgentWriteError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"error": message, "code": code})
}

// handleAgentWrite runs one settings route for an assistant. ServeAgentSetup
// has checked the setup grant; it is read again just before the change.
func (s *Server) handleAgentWrite(w http.ResponseWriter, r *http.Request, call protocol.SetupAPIWrite) {
	caller, ok := apiauth.FromRequest(r)
	if !ok || caller.Role != apiauth.RoleAgent || caller.Subject == "" {
		writeAgentWriteError(w, http.StatusForbidden, agentWriteClosed, "Connect as an assistant with setup access.")
		return
	}
	target, err := url.ParseRequestURI(call.Path)
	if err != nil {
		writeAgentWriteError(w, http.StatusBadRequest, agentWriteInvalid, "Choose a path from the catalogue at "+protocol.AgentAPICatalogPath+".")
		return
	}
	r = r.Clone(r.Context())
	r.Method, r.URL, r.RequestURI = call.Method, target, call.Path
	r.Body, r.ContentLength = http.NoBody, 0
	if len(call.Body) > 0 {
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(call.Body)), int64(len(call.Body))
		r.Header.Set("Content-Type", "application/json")
	}
	_, pattern := s.mux.Handler(r)
	mark, known := s.marks[pattern]
	if !known || mark.static {
		writeAgentWriteError(w, http.StatusNotFound, agentWriteUnknown, "This box has no such change. Read "+protocol.AgentAPICatalogPath+" for the ones it has.")
		return
	}
	if open, instead := agentWrite(pattern, mark); !open {
		writeAgentWriteError(w, http.StatusForbidden, agentWriteClosed, instead)
		return
	}
	if pattern == "POST /api/cars" && carBodySetsGoal(call.Body) {
		writeAgentWriteError(w, http.StatusBadRequest, agentWriteClosed, "Add the car without its goal. "+useCarGoal)
		return
	}
	if !call.Confirmed {
		writeAgentWriteError(w, http.StatusBadRequest, agentWriteNeedsYes, "Tell the user exactly what will change and ask in the chat. After their yes, send the same request with confirmed: true.")
		return
	}
	if scope := agentWritesToo[pattern]; scope != "" {
		caller.Scopes = apiauth.NewScopeSet(append(caller.Scopes.Names(), scope)...)
	}
	r = r.WithContext(apiauth.WithCaller(r.Context(), caller))
	if !setupAuthority(w, r) {
		return
	}
	slog.Info("assistant changes a setting", "agent", caller.Subject, "method", call.Method, "path", call.Path)
	s.ServeHTTP(w, r)
}

// carBodySetsGoal says whether a new car brings how it charges. That is the
// owner's to approve, as for a car already on the list.
func carBodySetsGoal(body []byte) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		return false
	}
	for _, name := range []string{"goal", "goals", "surplus_only"} {
		if _, has := fields[name]; has {
			return true
		}
	}
	return false
}
