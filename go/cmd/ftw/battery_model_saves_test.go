package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/battery"
	"github.com/srcfl/ftw/go/internal/state"
)

// A day of control ticks used to store the models every twelfth one: 1,440
// times at five seconds and 3,600 at two, each with a sync of state.db.
func TestBatteryModelsAreStoredOnceAnHourAndAtStop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := st.RegisterDevice(state.Device{DriverName: "battery", Make: "maker", Serial: "1"})
	if err != nil {
		t.Fatal(err)
	}
	writes := st.NewBatteryModelWrites()
	model := battery.New("battery")
	now := time.Now()
	start := now
	saves := newBatteryModelSaves(writes, &sync.Mutex{}, map[string]*battery.Model{"battery": model},
		func(string) (string, bool) { return id, true }, start)
	stored := func() string {
		t.Helper()
		if err := writes.Flush(context.Background()); err != nil {
			t.Fatal(err)
		}
		value, _, _ := writes.CommittedConfig(id)
		return value
	}
	count, before := 0, stored()
	var first time.Time
	for range 24 * 3600 / 2 {
		now = now.Add(2 * time.Second)
		model.NSamples++
		saves.tick(now)
		if after := stored(); after != before {
			count, before = count+1, after
			if first.IsZero() {
				first = now
			}
		}
	}
	// A Core that crashes every few minutes keeps what it learned.
	if first.IsZero() || first.Sub(start) > 5*time.Minute {
		t.Errorf("first stored %v after the start, want within 5 minutes", first.Sub(start))
	}
	if count != 24 {
		t.Errorf("stored %d times in a day, want 24", count)
	}

	calibrated := now.UnixMilli()
	model.LastCalibrated = &calibrated
	saves.tick(now.Add(2 * time.Second))
	if !strings.Contains(stored(), "last_calibrated_ts_ms") {
		t.Error("an owner's calibration waits for the hour")
	}

	model.NSamples = 123456
	saves.close()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if st, err = state.Open(path); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	all, err := st.LoadAllBatteryModels()
	if err != nil || !strings.Contains(all["battery"], `"n_samples":123456`) {
		t.Errorf("a stop lost the newest model: %v %v", all, err)
	}
}

// A stop must store the newest models before their writes close. main.go is
// read rather than run: it has to defer close on the saves it makes, and
// must not close their writes another way first.
func TestMainStoresTheBatteryModelsAtStop(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	made, deferred := "", false
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if call, ok := n.Rhs[0].(*ast.CallExpr); ok && len(n.Rhs) == 1 {
				if fn, ok := call.Fun.(*ast.Ident); ok && fn.Name == "newBatteryModelSaves" {
					made = n.Lhs[0].(*ast.Ident).Name
				}
			}
		case *ast.DeferStmt:
			if sel, ok := n.Call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "close" {
				if x, ok := sel.X.(*ast.Ident); ok && made != "" && x.Name == made {
					deferred = true
				}
			}
		case *ast.CallExpr:
			if fn, ok := n.Fun.(*ast.Ident); ok && fn.Name == "closeControlWrites" && len(n.Args) > 0 {
				if arg, ok := n.Args[0].(*ast.Ident); ok && arg.Name == "modelWrites" {
					t.Error("main.go closes the battery-model writes without storing the models")
				}
			}
		}
		return true
	})
	if made == "" {
		t.Fatal("main.go makes no newBatteryModelSaves")
	}
	if !deferred {
		t.Errorf("main.go does not defer %s.close(); a stop loses up to an hour of learning", made)
	}
}
