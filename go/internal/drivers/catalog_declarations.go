package drivers

import (
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"github.com/yuin/gopher-lua/ast"
	"github.com/yuin/gopher-lua/parse"

	"github.com/srcfl/ftw/go/internal/config"
)

// VerifyDeclarations parses source the way the catalog does and proves that
// the DRIVER table the VM builds says the same. The catalog reads DRIVER with
// regular expressions, so a second `DRIVER = {` in a comment or a string, a
// field the expressions miss, or code that changes DRIVER after load could
// make Core enforce one set of permissions while the VM declares another.
//
// It accepts a narrow, common shape: one top-level `DRIVER = { ... }` whose
// checked fields are literals, no other text that reads as a DRIVER block,
// and no code that writes DRIVER, passes it on or reaches the global table.
// Code may read a scalar field such as DRIVER.version.
func VerifyDeclarations(source string) (CatalogEntry, error) {
	chunk, err := parse.Parse(strings.NewReader(source), "<draft>")
	if err != nil {
		return CatalogEntry{}, fmt.Errorf("the Lua does not parse: %w", err)
	}
	v := &declarationCheck{}
	for _, stmt := range chunk {
		v.stmt(stmt, true, true)
	}
	if v.err == nil && len(v.tables) != 1 {
		v.fail("declare DRIVER once, as `DRIVER = { ... }` at the top level of the file")
	}
	if v.err != nil {
		return CatalogEntry{}, v.err
	}
	driver := v.tables[0]
	// Reads of DRIVER fields are checked once the table is known.
	fields, err := constructorFields(driver.table)
	if err != nil {
		return CatalogEntry{}, err
	}
	for _, key := range v.reads {
		if value, ok := fields[key]; ok && !scalarLiteral(value) {
			return CatalogEntry{}, fmt.Errorf("code reads DRIVER.%s, which is a table; read only plain values from DRIVER", key)
		}
	}

	// The catalog's own reading must find this assignment and nothing else.
	lines := lineStarts(source)
	blocks := driverBlockRe.FindAllStringIndex(source, -1)
	if len(blocks) != 1 || lineOf(lines, blocks[0][0]) != driver.line || driverAliasRe.MatchString(source) {
		return CatalogEntry{}, errors.New("text that looks like a DRIVER table appears outside the real one, in a comment or a string; remove it")
	}
	entry := ParseCatalogSource(source)
	if err := compareDeclarations(entry, fields); err != nil {
		return CatalogEntry{}, err
	}
	if err := checkIdleToleranceDeclaration(fields); err != nil {
		return CatalogEntry{}, err
	}
	return entry, nil
}

// errIdleToleranceDeclaration names the field and the range a draft must keep.
var errIdleToleranceDeclaration = fmt.Errorf("DRIVER.idle_tolerance_w must be a number from %d to %d W",
	config.MinBatteryIdleToleranceW, config.MaxBatteryIdleToleranceW)

// checkIdleToleranceDeclaration refuses a draft whose DRIVER.idle_tolerance_w
// Core would ignore at runtime (driverIdleToleranceW), so the author hears it
// now instead of finding a warning in the log. Absent and nil are fine.
func checkIdleToleranceDeclaration(fields map[string]ast.Expr) error {
	value, ok := fields["idle_tolerance_w"]
	if !ok {
		return nil
	}
	switch x := value.(type) {
	case *ast.NilExpr:
		return nil
	case *ast.NumberExpr:
		if w, err := strconv.ParseFloat(x.Value, 64); err == nil && config.ValidBatteryIdleToleranceW(w) {
			return nil
		}
	}
	return errIdleToleranceDeclaration
}

type driverTable struct {
	table *ast.TableExpr
	line  int
}

type declarationCheck struct {
	tables []driverTable
	reads  []string
	err    error
}

// Names that reach the global table, load code, or are absent from the
// driver VM. A draft has no reason to use them.
var forbiddenDraftNames = map[string]bool{
	"_G": true, "getfenv": true, "setfenv": true, "load": true, "loadstring": true,
	"loadfile": true, "dofile": true, "require": true, "module": true,
	"package": true, "debug": true,
}

func (v *declarationCheck) fail(format string, args ...any) {
	if v.err == nil {
		v.err = fmt.Errorf(format, args...)
	}
}

func (v *declarationCheck) name(name string) {
	if name == "DRIVER" {
		v.fail("do not use DRIVER as a local, parameter or loop variable")
	}
}

// stmt walks one statement. top is true for the chunk's own statements,
// where DRIVER is assigned. chunkLevel is true outside any function, where a
// return or goto could skip that assignment.
func (v *declarationCheck) stmt(stmt ast.Stmt, top, chunkLevel bool) {
	if v.err != nil {
		return
	}
	block := func(list []ast.Stmt) {
		for _, s := range list {
			v.stmt(s, false, chunkLevel)
		}
	}
	switch s := stmt.(type) {
	case *ast.AssignStmt:
		for _, lhs := range s.Lhs {
			if ident, ok := lhs.(*ast.IdentExpr); ok && ident.Value == "DRIVER" {
				var table *ast.TableExpr
				if len(s.Rhs) == 1 {
					table, _ = s.Rhs[0].(*ast.TableExpr)
				}
				if !top || len(s.Lhs) != 1 || table == nil {
					v.fail("assign DRIVER only once, as `DRIVER = { ... }` at the top level of the file")
					return
				}
				v.tables = append(v.tables, driverTable{table: table, line: s.Line()})
				continue
			}
			v.target(lhs)
		}
		v.exprs(s.Rhs)
	case *ast.LocalAssignStmt:
		for _, name := range s.Names {
			v.name(name)
		}
		v.exprs(s.Exprs)
	case *ast.FuncCallStmt:
		v.expr(s.Expr)
	case *ast.DoBlockStmt:
		block(s.Stmts)
	case *ast.WhileStmt:
		v.expr(s.Condition)
		block(s.Stmts)
	case *ast.RepeatStmt:
		block(s.Stmts)
		v.expr(s.Condition)
	case *ast.IfStmt:
		v.expr(s.Condition)
		block(s.Then)
		block(s.Else)
	case *ast.NumberForStmt:
		v.name(s.Name)
		v.expr(s.Init)
		v.expr(s.Limit)
		if s.Step != nil {
			v.expr(s.Step)
		}
		block(s.Stmts)
	case *ast.GenericForStmt:
		for _, name := range s.Names {
			v.name(name)
		}
		v.exprs(s.Exprs)
		block(s.Stmts)
	case *ast.FuncDefStmt:
		if s.Name.Func != nil {
			v.target(s.Name.Func)
		}
		if s.Name.Receiver != nil {
			v.target(s.Name.Receiver)
		}
		v.function(s.Func)
	case *ast.ReturnStmt:
		if chunkLevel {
			v.fail("do not return from the top level of the file; DRIVER must always be set")
			return
		}
		v.exprs(s.Exprs)
	case *ast.GotoStmt:
		if chunkLevel {
			v.fail("do not use goto at the top level of the file; DRIVER must always be set")
		}
	case *ast.BreakStmt, *ast.LabelStmt:
	default:
		v.fail("the draft uses a Lua statement FTW does not check")
	}
}

// target checks an assignment target. Nothing may write into DRIVER.
func (v *declarationCheck) target(expr ast.Expr) {
	if driverRooted(expr) {
		v.fail("do not change DRIVER after it is declared")
		return
	}
	switch e := expr.(type) {
	case *ast.IdentExpr:
		if forbiddenDraftNames[e.Value] {
			v.fail("the draft may not use %s", e.Value)
		}
	case *ast.AttrGetExpr:
		v.expr(e.Object)
		v.expr(e.Key)
	default:
		v.expr(expr)
	}
}

func driverRooted(expr ast.Expr) bool {
	for {
		switch e := expr.(type) {
		case *ast.IdentExpr:
			return e.Value == "DRIVER"
		case *ast.AttrGetExpr:
			expr = e.Object
		default:
			return false
		}
	}
}

func (v *declarationCheck) function(fn *ast.FunctionExpr) {
	if fn.ParList != nil {
		for _, name := range fn.ParList.Names {
			v.name(name)
		}
	}
	for _, s := range fn.Stmts {
		v.stmt(s, false, false)
	}
}

func (v *declarationCheck) exprs(list []ast.Expr) {
	for _, e := range list {
		v.expr(e)
	}
}

func (v *declarationCheck) expr(expr ast.Expr) {
	if v.err != nil || expr == nil {
		return
	}
	switch e := expr.(type) {
	case *ast.TrueExpr, *ast.FalseExpr, *ast.NilExpr, *ast.NumberExpr, *ast.StringExpr, *ast.Comma3Expr:
	case *ast.IdentExpr:
		switch {
		case e.Value == "DRIVER":
			v.fail("use DRIVER only to read a plain field such as DRIVER.version")
		case forbiddenDraftNames[e.Value]:
			v.fail("the draft may not use %s", e.Value)
		}
	case *ast.AttrGetExpr:
		if ident, ok := e.Object.(*ast.IdentExpr); ok && ident.Value == "DRIVER" {
			key, ok := e.Key.(*ast.StringExpr)
			if !ok {
				v.fail("read DRIVER fields by name, such as DRIVER.version")
				return
			}
			v.reads = append(v.reads, key.Value)
			return
		}
		v.expr(e.Object)
		v.expr(e.Key)
	case *ast.TableExpr:
		for _, field := range e.Fields {
			v.expr(field.Key)
			v.expr(field.Value)
		}
	case *ast.FuncCallExpr:
		v.expr(e.Func)
		v.expr(e.Receiver)
		v.exprs(e.Args)
	case *ast.LogicalOpExpr:
		v.expr(e.Lhs)
		v.expr(e.Rhs)
	case *ast.RelationalOpExpr:
		v.expr(e.Lhs)
		v.expr(e.Rhs)
	case *ast.StringConcatOpExpr:
		v.expr(e.Lhs)
		v.expr(e.Rhs)
	case *ast.ArithmeticOpExpr:
		v.expr(e.Lhs)
		v.expr(e.Rhs)
	case *ast.UnaryMinusOpExpr:
		v.expr(e.Expr)
	case *ast.UnaryNotOpExpr:
		v.expr(e.Expr)
	case *ast.UnaryLenOpExpr:
		v.expr(e.Expr)
	case *ast.FunctionExpr:
		v.function(e)
	default:
		v.fail("the draft uses a Lua expression FTW does not check")
	}
}

// constructorFields maps the named fields of the DRIVER constructor. A name
// given twice is refused: Lua keeps one, the catalog may read the other.
func constructorFields(table *ast.TableExpr) (map[string]ast.Expr, error) {
	fields := map[string]ast.Expr{}
	for _, field := range table.Fields {
		if field.Key == nil {
			continue
		}
		key, ok := field.Key.(*ast.StringExpr)
		if !ok {
			return nil, errors.New("give every DRIVER field a plain name")
		}
		if _, seen := fields[key.Value]; seen {
			return nil, fmt.Errorf("DRIVER sets %s twice", key.Value)
		}
		fields[key.Value] = field.Value
	}
	return fields, nil
}

func scalarLiteral(expr ast.Expr) bool {
	switch expr.(type) {
	case *ast.StringExpr, *ast.NumberExpr, *ast.TrueExpr, *ast.FalseExpr, *ast.NilExpr:
		return true
	}
	return false
}

// compareDeclarations checks each permission-bearing field of the catalog
// entry against the literal the VM will hold.
func compareDeclarations(entry CatalogEntry, fields map[string]ast.Expr) error {
	literal := func(name string) (any, error) {
		value, ok := fields[name]
		if !ok {
			return nil, nil
		}
		switch x := value.(type) {
		case *ast.NilExpr:
			return nil, nil
		case *ast.StringExpr:
			return x.Value, nil
		case *ast.TrueExpr:
			return true, nil
		case *ast.FalseExpr:
			return false, nil
		case *ast.NumberExpr:
			n, err := strconv.Atoi(x.Value)
			if err != nil {
				return nil, fmt.Errorf("write DRIVER.%s as a whole number", name)
			}
			return n, nil
		case *ast.TableExpr:
			list := []string{}
			for _, item := range x.Fields {
				text, ok := item.Value.(*ast.StringExpr)
				if item.Key != nil || !ok {
					return nil, fmt.Errorf("write DRIVER.%s as a list of strings", name)
				}
				list = append(list, text.Value)
			}
			return list, nil
		}
		return nil, fmt.Errorf("write DRIVER.%s as a literal value", name)
	}
	str := func(name, parsed string) error {
		value, err := literal(name)
		if err != nil {
			return err
		}
		text, isText := value.(string)
		if value != nil && !isText || text != parsed {
			return fmt.Errorf("FTW reads DRIVER.%s differently from Lua; write it as a plain double-quoted string", name)
		}
		return nil
	}
	boolean := func(name string, parsed bool) error {
		value, err := literal(name)
		if err != nil {
			return err
		}
		flag, isBool := value.(bool)
		if value != nil && !isBool || flag != parsed {
			return fmt.Errorf("FTW reads DRIVER.%s differently from Lua; write it as true or false", name)
		}
		return nil
	}
	integer := func(name string, parsed, fallback int) error {
		value, err := literal(name)
		if err != nil {
			return err
		}
		n, isInt := value.(int)
		if value != nil && !isInt {
			return fmt.Errorf("write DRIVER.%s as a whole number", name)
		}
		if n == 0 {
			n = fallback
		}
		if n != parsed {
			return fmt.Errorf("FTW reads DRIVER.%s differently from Lua", name)
		}
		return nil
	}
	list := func(name string, parsed []string) error {
		value, err := literal(name)
		if err != nil {
			return err
		}
		items, isList := value.([]string)
		if value != nil && !isList {
			return fmt.Errorf("write DRIVER.%s as a list of strings", name)
		}
		if len(items) == 0 && len(parsed) == 0 {
			return nil
		}
		if !reflect.DeepEqual(items, parsed) {
			return fmt.Errorf("FTW reads DRIVER.%s differently from Lua; write it as one line of double-quoted strings", name)
		}
		return nil
	}
	hostMin := entry.HostAPIMin
	checks := []error{
		str("id", entry.ID),
		str("auth_post_path", entry.AuthPostPath),
		boolean("read_only", entry.ReadOnly),
		boolean("telemetry_wake", entry.TelemetryWake),
		integer("host_api_min", entry.HostAPIMin, 1),
		integer("host_api_max", entry.HostAPIMax, hostMin),
		integer("measurement_version", entry.MeasurementVersion, 0),
		list("protocols", entry.Protocols),
		list("capabilities", entry.Capabilities),
		list("http_hosts", entry.HTTPHosts),
		list("ws_hosts", entry.WSHosts),
		list("config_secrets", entry.ConfigSecrets),
		list("write_capabilities", entry.WriteCapabilities),
		list("replaces", entry.Replaces),
		list("auth_post_paths", entry.AuthPostPaths),
	}
	return errors.Join(checks...)
}

func lineStarts(source string) []int {
	starts := []int{0}
	for i, c := range source {
		if c == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

// lineOf answers with the 1-based line of offset.
func lineOf(starts []int, offset int) int {
	line := 0
	for line < len(starts) && starts[line] <= offset {
		line++
	}
	return line
}
