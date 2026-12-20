package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"strings"
	"testing"

	"github.com/srcfl/ftw/go/internal/gridstate"
)

func TestActuationHoldFollowsOffGridAndItsAllowList(t *testing.T) {
	offGrid := newOffGridGuard()
	hold := newActuationHold(offGrid, func(name string, payload []byte) bool {
		return string(payload) == `{"action":"ev_set_current","power_w":0}`
	})
	standDown := []byte(`{"action":"ev_set_current","power_w":0}`)
	battery := []byte(`{"action":"battery","power_w":-1500}`)
	if hold.Held() || !hold.Allows("ev", battery) || hold.HeldAllows("ev", standDown) {
		t.Fatal("an open hold refused a write or admitted a held one")
	}
	if got := hold.Gate(siteDispatchDecision{}); !got.Allowed() {
		t.Fatalf("open hold closed the gate: %q", got.Reason)
	}
	offGrid.Observe(gridstate.Status{State: gridstate.OffGrid})
	if !hold.Held() {
		t.Fatal("off-grid did not hold")
	}
	if hold.Allows("ev", battery) {
		t.Fatal("off-grid hold let a battery command through")
	}
	if !hold.Allows("ev", standDown) || !hold.HeldAllows("ev", standDown) {
		t.Fatal("off-grid hold refused its own 0 W charger hold")
	}
	if got := hold.Gate(siteDispatchDecision{}); got.Reason != siteDispatchOffGrid {
		t.Fatalf("gate reason = %q, want %q", got.Reason, siteDispatchOffGrid)
	}
	if got := hold.Gate(siteDispatchDecision{Reason: siteDispatchMeterStale}); got.Reason != siteDispatchMeterStale {
		t.Fatalf("gate replaced an earlier reason: %q", got.Reason)
	}
}

// mainSendCalls are the calls in main.go that reach a device. Each must sit
// behind the hold: inside an if whose condition asks it, or in a function
// literal that returns early on it. A new send path added to main.go without
// the hold fails here.
var mainSendCalls = map[string]bool{
	"evRouter.Send":            true,
	"evRouter.SendWithOutcome": true,
	"evRouter.SendCycle":       true,
	"sendDriverDefault":        true,
	"sendDefaultsInParallel":   true,
	"srv.SendDriverDefault":    true,
	"reg.Send":                 true,
	"reg.SendWithOutcome":      true,
	"reg.SendEVContinuation":   true,
	"reg.SendDefault":          true,
}

func TestEveryMainSendPathAsksTheHold(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	src := func(n ast.Node) string {
		var b bytes.Buffer
		_ = printer.Fprint(&b, fset, n)
		return b.String()
	}
	asksHold := func(n ast.Node) bool { return strings.Contains(src(n), "hold.") }
	var stack []ast.Node
	found := 0
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		call, ok := n.(*ast.CallExpr)
		if !ok || !mainSendCalls[src(call.Fun)] {
			return true
		}
		found++
		if guarded(stack, asksHold, src) {
			return true
		}
		t.Errorf("%s: %s is not behind the actuation hold", fset.Position(call.Pos()), src(call.Fun))
		return true
	})
	if found < 6 {
		t.Fatalf("found %d send calls in main.go; the list above is stale", found)
	}
	raw, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "owesDefaults(hold.Held())") {
		t.Error("stale defaults are not owed through the hold")
	}
}

// guarded walks outwards from a send call to its function.
func guarded(stack []ast.Node, asksHold func(ast.Node) bool, src func(ast.Node) string) bool {
	for i := len(stack) - 2; i >= 0; i-- {
		switch n := stack[i].(type) {
		case *ast.IfStmt:
			if asksHold(n.Cond) {
				return true
			}
		case *ast.RangeStmt:
			// Stale defaults are owed only while no hold is set:
			// staleDefaults.update(freshness.owesDefaults(hold.Held()), ...).
			if src(n.X) == "pendingDefaults" {
				return true
			}
		case *ast.FuncLit:
			for _, st := range n.Body.List {
				if is, ok := st.(*ast.IfStmt); ok && asksHold(is.Cond) && returns(is.Body) {
					return true
				}
			}
			// A literal run inside a guarded block, as the supervisor's
			// per-driver send is, takes the guard of the block around it.
		case *ast.FuncDecl:
			// sendDriverDefault itself: its callers are checked.
			return n.Name.Name == "sendDriverDefault"
		}
	}
	return false
}

func returns(b *ast.BlockStmt) bool {
	if len(b.List) == 0 {
		return false
	}
	_, ok := b.List[len(b.List)-1].(*ast.ReturnStmt)
	return ok
}
