package appproto

import (
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/protocol"
	"github.com/srcfl/ftw/go/protocol/cloudwire"
)

func TestChargerChecksUseLiveAndHealthOnly(t *testing.T) {
	for _, tc := range []struct {
		name   string
		scopes []string
		want   bool
	}{
		{"default", []string{protocol.ScopeHealthRead, protocol.ScopeHistoryRead, protocol.ScopeLiveRead, protocol.ScopePlanRead}, true},
		{"live only", []string{protocol.ScopeLiveRead}, false},
		{"health only", []string{protocol.ScopeHealthRead}, false},
		{"owner phone", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAgentRig(t)
			h, rec := r.ownerSession()
			if tc.scopes != nil {
				row, _ := r.grant(apiauth.RoleAgent, tc.scopes, nil, protocol.Caps{}, time.Hour, protocol.Principal{Client: "ChatGPT"})
				h, rec = r.agentSession(row)
			}
			called := false
			h.cfg.ChargerChecks = func(points []cloudwire.Loadpoint) []AgentChargerCheck {
				called = true
				if len(points) != 1 || points[0].ID != lp1() {
					t.Fatal(points)
				}
				return []AgentChargerCheck{{ID: points[0].ID, ChargerCheck: *config.CheckCharging(nil, nil, "fuse_limit", true)}}
			}
			deliver(t, h, protocol.MsgLoadpointsGet, ptrU32(1), struct{}{})
			if called != tc.want {
				t.Fatalf("checked %v", called)
			}
			if tc.name == "health only" {
				if code := errCode(t, rec); code != ErrScopeDenied {
					t.Fatal(code)
				}
				return
			}
			result := rec.last(t, protocol.MsgLoadpoints)
			lp := body[agentLoadpoints](t, result)
			if len(lp.Loadpoints) != 1 || lp.Loadpoints[0].ID != lp1() || (len(lp.Checks) == 1) != tc.want {
				t.Fatal(lp)
			}
			wire := body[map[string]any](t, result)
			if _, ok := wire["chargerChecks"]; ok != tc.want {
				t.Fatal(wire)
			}
			if tc.want {
				if lp.Checks[0].Code != "fuse_limit" || lp.Checks[0].ID != lp1() || lp.Checks[0].Next == "" {
					t.Fatal(lp.Checks)
				}
				if _, ok := wire["controlRev"]; !ok {
					t.Fatal("lost revision")
				}
				for _, op := range []string{protocol.MsgConfigGet, protocol.MsgLogsGet} {
					rec.reset()
					deliver(t, h, op, ptrU32(2), struct{}{})
					if code := errCode(t, rec); code != ErrScopeDenied {
						t.Fatal(op, code)
					}
				}
			}
		})
	}
}
