package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// callPositions returns the position of the first call of each name (a plain
// function or a selector such as procsec.LoadSecret) inside func run.
func callPositions(t *testing.T, file, function string) map[string]token.Pos {
	t.Helper()
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]token.Pos{}
	for _, decl := range parsed.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != function {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := ""
			switch f := call.Fun.(type) {
			case *ast.Ident:
				name = f.Name
			case *ast.SelectorExpr:
				if x, ok := f.X.(*ast.Ident); ok {
					name = x.Name + "." + f.Sel.Name
				} else {
					name = f.Sel.Name
				}
			}
			if _, seen := found[name]; !seen {
				found[name] = call.Pos()
			}
			return true
		})
	}
	return found
}

// The database password is read from its file, and the process is made
// non-dumpable, before the service can start Chainsaw (newEngine runs it for the
// version, the worker for the analysis).
func TestCollectorReadsTheSecretAndLocksTheProcessBeforeAnyChildCanStart(t *testing.T) {
	calls := callPositions(t, "main.go", "run")
	load, ok := calls["procsec.LoadSecret"]
	if !ok {
		t.Fatal("run does not call procsec.LoadSecret")
	}
	for _, later := range []string{"collector.LoadProfiles", "collector.VersionOf", "worker.Run", "ledger.OpenWithPassword", "keepAlive"} {
		pos, present := calls[later]
		if !present {
			t.Errorf("run does not call %s", later)
			continue
		}
		if pos < load {
			t.Errorf("%s is called before procsec.LoadSecret", later)
		}
	}
	if _, ok := calls["ledger.Open"]; ok {
		t.Error("run opens the ledger with a password in the URL: use ledger.OpenWithPassword")
	}
}
