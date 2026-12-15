package sitelogic

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// stdAllowed is the standard library sitelogic may use. Each builds with
// TinyGo without reflection-heavy code. fmt, encoding/json, reflect,
// log/slog, sync, context, net and os are left out on purpose.
var stdAllowed = []string{
	"cmp", "errors", "maps", "math", "slices", "sort", "strconv", "strings", "time",
}

// internalAllowed are FTW packages sitelogic may import. They must keep to
// stdAllowed themselves.
var internalAllowed = map[string]string{
	"github.com/srcfl/ftw/go/internal/socfloor": "../socfloor",
}

func TestImportsStayInsideTheBoundary(t *testing.T) {
	checkImports(t, ".", true)
	for path, dir := range internalAllowed {
		t.Run(path, func(t *testing.T) { checkImports(t, dir, false) })
	}
}

func checkImports(t *testing.T, dir string, allowInternal bool) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, src, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		for _, imp := range f.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			if slices.Contains(stdAllowed, path) {
				continue
			}
			if _, ok := internalAllowed[path]; ok && allowInternal {
				continue
			}
			t.Errorf("%s imports %q, outside sitelogic's boundary (boundary_test.go)", file, path)
		}
	}
	if checked == 0 {
		t.Fatalf("no Go files in %s", dir)
	}
}
