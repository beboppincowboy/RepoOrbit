package archtest

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

const module = "github.com/repoorbit/repoorbit/backend"

// forbidden lists, per package directory under internal/, the import paths (and everything under them) its non-test
// files must not import.
var forbidden = map[string][]string{
	"issues/application": {
		"net/http",
		module + "/graphql",
		"github.com/99designs/gqlgen",
		module + "/internal/githubapp",
		module + "/internal/db",
		"github.com/jackc/pgx/v5",
		module + "/internal/accessfence",
		module + "/internal/ingestion",
		module + "/internal/repositories",
	},
	"readguard": {
		"net/http",
		module + "/graphql",
		"github.com/99designs/gqlgen",
	},
	"board": {
		"net/http",
		module + "/graphql",
		"github.com/99designs/gqlgen",
	},
}

func imports(t *testing.T, dir string) []string {
	t.Helper()
	pkg, err := build.Default.ImportDir(filepath.Join("..", dir), 0)
	if err != nil {
		t.Fatalf("load %s: %v", dir, err)
	}
	return pkg.Imports
}

func TestPackageBoundaries(t *testing.T) {
	for _, dir := range []string{"issues/domain"} {
		for _, imp := range imports(t, dir) {
			if strings.Contains(strings.Split(imp, "/")[0], ".") {
				t.Errorf("%s imports non-standard package %s", dir, imp)
			}
		}
	}
	for dir, banned := range forbidden {
		for _, imp := range imports(t, dir) {
			for _, p := range banned {
				if imp == p || strings.HasPrefix(imp, p+"/") {
					t.Errorf("%s imports %s", dir, imp)
				}
			}
		}
	}
}

// TestIngestionHasNoRuntimeCapabilityChecks keeps ingestion's collaborators and evidence pages statically typed: a
// missing GitHub capability must fail at compile time or startup, not in a claimed job, and a page passes from fetch to
// commit with its own type. Its non-test files may assert types only on context values.
func TestIngestionHasNoRuntimeCapabilityChecks(t *testing.T) {
	dir := filepath.Join("..", "ingestion")
	pkg, err := build.Default.ImportDir(dir, 0)
	if err != nil {
		t.Fatalf("load ingestion: %v", err)
	}
	fset := token.NewFileSet()
	for _, name := range pkg.GoFiles {
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			assert, ok := n.(*ast.TypeAssertExpr)
			if !ok {
				return true
			}
			if call, ok := assert.X.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Value" {
					return true // a context value
				}
			}
			t.Errorf("%s: type assertion in ingestion; declare a typed collaborator or page instead", fset.Position(assert.Pos()))
			return true
		})
	}
}
