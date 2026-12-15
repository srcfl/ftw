package appproto

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"sync"

	"github.com/srcfl/ftw/go/protocol"
)

// auditFixTag is a Core fix tag; see nativeupdate.ValidFixTag.
var auditFixTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(?:-beta\.[0-9]+)?-fix\.[0-9a-z]{6,32}$`)

type setupGateway interface {
	ServeAgentSetup(http.ResponseWriter, *http.Request, string, protocol.SetupCall, func() error)
}

func (h *Handler) onSetupCall(env Envelope) error {
	if env.ID == nil {
		return nil
	}
	call, err := protocol.DecodeSetupCall(env.B)
	if err != nil {
		return h.refuse(env.ID, ErrUnknownOp, map[string]any{"t": env.T})
	}
	gateway, available := h.cfg.API.(setupGateway)
	if !available {
		return h.refuse(env.ID, ErrUnavailable, map[string]any{"subsystem": "setup"})
	}
	if !h.apiBusy.CompareAndSwap(false, true) {
		return h.refuse(env.ID, ErrUnavailable, map[string]any{"reason": "busy"})
	}
	id := *env.ID
	go func() {
		var once sync.Once
		free := func() { once.Do(func() { h.apiBusy.Store(false) }) }
		defer free()
		ctx, cancel := context.WithTimeout(h.ctx, protocol.AgentAPIReadTimeout)
		defer cancel()
		authority := func() *ErrorBody {
			if _, refusal, _ := h.agentGate(); refusal != nil {
				return refusal
			}
			caller, ok := h.liveCaller()
			if !ok || !caller.Scopes.Has(protocol.RegistryAgentCalls[env.T]) {
				return &ErrorBody{Code: ErrScopeDenied, Args: map[string]any{"needScope": protocol.RegistryAgentCalls[env.T]}}
			}
			return nil
		}
		check := func() *ErrorBody {
			if ctx.Err() != nil {
				return &ErrorBody{Code: ErrUnavailable}
			}
			return authority()
		}
		if refusal := check(); refusal != nil {
			_ = h.sendError(&id, *refusal)
			return
		}
		caller, _ := h.liveCaller()
		req := buildAPIRequest(ctx, caller, APIReq{Method: APIGet, Path: "/api/setup/draft"})
		writer := &apiWriter{h: h, id: id, ctx: ctx, max: protocol.AgentAPIMaxBytes, free: free, header: http.Header{}, buf: make([]byte, 0, APIChunkBytes), recheck: check}
		func() {
			defer func() {
				if recover() != nil {
					writer.panicked = true
				}
			}()
			gateway.ServeAgentSetup(writer, req, env.T, call, func() error {
				// An accepted restart rechecks the live grant after the reply.
				// That check must survive this short request's completion.
				if refusal := authority(); refusal != nil {
					return protocol.Refuse(refusal.Code, refusal.Args)
				}
				return nil
			})
		}()
		result := "ok"
		if writer.status >= 400 || writer.panicked {
			result = "refused"
		}
		if call.CoreFix != nil && h.cfg.Audit != nil {
			// A Core change gets a row of its own that names it, refused
			// or not.
			h.cfg.Audit.Append(h.auditRow(env.By, env.T, h.coreFixTarget(call.CoreFix), result))
		} else if call.PhoneLink && h.cfg.Audit != nil {
			// So does a phone link: it can add an owner.
			h.cfg.Audit.Append(h.auditRow(env.By, env.T, "phone_link", result))
		} else if call.API != nil && h.cfg.Audit != nil {
			// And a change to a setting, which names the route it ran.
			h.cfg.Audit.Append(h.auditRow(env.By, env.T, call.API.Method+" "+call.API.Path, result))
		} else {
			h.audit(env.By, env.T, "", result)
		}
		if err := writer.finish(); err != nil {
			h.log.Warn("setup reply ended", "err", err)
		}
	}()
	return nil
}

// coreFixTarget names a core_fix call in the audit: the action and the fix
// it acts on. A revert names the fix that runs.
func (h *Handler) coreFixTarget(raw []byte) string {
	var req struct {
		Action string `json:"action"`
		Tag    string `json:"tag"`
	}
	_ = json.Unmarshal(raw, &req)
	switch req.Action {
	case "status", "trial", "keep", "revert":
	default:
		return "core_fix"
	}
	tag := req.Tag
	if req.Action == "revert" && h.cfg.Info != nil {
		tag = h.cfg.Info.Identity().Build
	}
	target := "core_fix " + req.Action
	if req.Action != "status" && auditFixTag.MatchString(tag) {
		target += " " + tag
	}
	return target
}
