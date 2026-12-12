package ledger

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The hazard that this file guards against.
//
// sqlArgs collects the arguments of one SQL text, and add appends to it. A call
// such as
//
//	db.Query(ctx, "... LIMIT "+args.add(n), args...)
//
// reads args in the same argument list that appends to it. The Go specification
// fixes the order of the function calls in an expression list, but not the order
// in which a plain variable is read relative to them. A compiler may read args
// before add has run, and then the query has a placeholder that has no value (or
// pgx meets a value of the wrong type). It showed up as a failure in the pgx
// encoder in Go 1.26.12, and only in an optimised build that inlines the closure
// (the same source worked with -N -l). The program is wrong, because it relies on an
// order that the language does not give.
// The cure is to build the text first, in a statement of its own, and to pass the
// arguments after it.

// sqlArgsHazards returns one line for every place in the source where an
// expression list both appends to an argument list and reads it.
func sqlArgsHazards(fset *token.FileSet, file *ast.File) []string {
	// A method value such as `arg := list.add` appends to list when it is called.
	alias := map[string]string{}
	ast.Inspect(file, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != len(assign.Rhs) {
			return true
		}
		for i, rhs := range assign.Rhs {
			sel, ok := rhs.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "add" {
				continue
			}
			if target := baseName(sel.X); target != "" {
				if name, ok := assign.Lhs[i].(*ast.Ident); ok {
					alias[name.Name] = target
				}
			}
		}
		return true
	})

	// mutated and read name the argument lists that an expression appends to and
	// reads. An identifier that is only the receiver of add is a mutation, not a read.
	analyse := func(expr ast.Expr) (mutated, read map[string]bool) {
		mutated, read = map[string]bool{}, map[string]bool{}
		receivers := map[*ast.Ident]bool{}
		ast.Inspect(expr, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fun := call.Fun.(type) {
			case *ast.SelectorExpr:
				if fun.Sel.Name == "add" {
					if id := baseIdent(fun.X); id != nil {
						mutated[id.Name] = true
						receivers[id] = true
					}
				}
			case *ast.Ident:
				if target, ok := alias[fun.Name]; ok {
					mutated[target] = true
				}
			}
			return true
		})
		ast.Inspect(expr, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && !receivers[id] {
				read[id.Name] = true
			}
			return true
		})
		return mutated, read
	}

	var found []string
	check := func(pos token.Pos, list []ast.Expr) {
		for i, a := range list {
			mutated, _ := analyse(a)
			for name := range mutated {
				for j, b := range list {
					if i == j {
						continue
					}
					if _, read := analyse(b); read[name] {
						found = append(found, fset.Position(pos).String()+": "+name+" is appended to and read in one expression list")
					}
				}
			}
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			check(x.Pos(), x.Args)
		case *ast.ReturnStmt:
			check(x.Pos(), x.Results)
		case *ast.CompositeLit:
			check(x.Pos(), x.Elts)
		case *ast.AssignStmt:
			check(x.Pos(), x.Rhs)
		}
		return true
	})
	sort.Strings(found)
	return dedupe(found)
}

func dedupe(list []string) []string {
	var out []string
	for i, s := range list {
		if i == 0 || s != list[i-1] {
			out = append(out, s)
		}
	}
	return out
}

func baseIdent(e ast.Expr) *ast.Ident {
	switch x := e.(type) {
	case *ast.Ident:
		return x
	case *ast.ParenExpr:
		return baseIdent(x.X)
	case *ast.StarExpr:
		return baseIdent(x.X)
	case *ast.UnaryExpr:
		return baseIdent(x.X)
	}
	return nil
}

func baseName(e ast.Expr) string {
	if id := baseIdent(e); id != nil {
		return id.Name
	}
	return ""
}

func parseSnippet(t *testing.T, body string) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "snippet.go", "package p\n"+body, 0)
	if err != nil {
		t.Fatalf("the snippet does not parse: %v", err)
	}
	return sqlArgsHazards(fset, file)
}

// The checker itself must fail on the bad forms and stay silent on the good ones,
// or the test over the module proves nothing.
func TestSQLArgsHazardCheckerSeesTheBadForms(t *testing.T) {
	bad := map[string]string{
		"spread in the call that appends": `func f() { args := sqlArgs{1}; db.Query(ctx, "x LIMIT "+args.add(2), args...) }`,
		"the slice passed whole":          `func f() { args := sqlArgs{1}; g("x LIMIT "+args.add(2), args, 3) }`,
		"a conversion of the pointer":     `func f() { list := &sqlArgs{1}; db.Query(ctx, "x LIMIT "+list.add(2), []any(*list)...) }`,
		"return of text and slice":        `func f() (string, []any) { list := &sqlArgs{1}; return "x LIMIT " + list.add(2), []any(*list) }`,
		"a method value that is called":   `func f() (string, []any) { list := &sqlArgs{1}; arg := list.add; return "x" + arg(2), []any(*list) }`,
		"a struct literal":                `func f() { list := &sqlArgs{1}; _ = q{text: "x" + list.add(2), args: *list} }`,
	}
	for name, body := range bad {
		if len(parseSnippet(t, body)) == 0 {
			t.Errorf("%s: the checker did not see the hazard in %s", name, body)
		}
	}
	good := map[string]string{
		"text first, arguments after": `func f() { args := sqlArgs{1}; query := "x LIMIT " + args.add(2); db.Query(ctx, query, args...) }`,
		"two appends in one call":     `func f() { args := sqlArgs{1}; g(args.add(2), args.add(3)) }`,
		"another list is read":        `func f() { a := sqlArgs{1}; b := sqlArgs{2}; g(a.add(2), b...) }`,
		"a method value, safe use":    `func f() (string, []any) { list := &sqlArgs{1}; arg := list.add; text := "x" + arg(2); return text, []any(*list) }`,
		"no list at all":              `func f() { g("x", 1, 2) }`,
	}
	for name, body := range good {
		if found := parseSnippet(t, body); len(found) != 0 {
			t.Errorf("%s: a safe form was flagged: %v", name, found)
		}
	}
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above the test directory")
		}
		dir = parent
	}
}

// No place in the module appends to an argument list and reads it in one
// expression list.
func TestNoSQLArgumentListIsReadWhileItIsAppendedTo(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()
	var all []string
	files := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "web", "dist", "site":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return nil
		}
		files++
		all = append(all, sqlArgsHazards(fset, file)...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 50 {
		t.Fatalf("the scan read only %d files: it did not find the module", files)
	}
	for _, line := range all {
		t.Error(line)
	}
}

var placeholder = regexp.MustCompile(`\$(\d+)`)

// highestPlaceholder returns the largest $n of a SQL text and how many distinct ones it holds.
func highestPlaceholder(sql string) (highest, distinct int) {
	seen := map[int]bool{}
	for _, m := range placeholder.FindAllStringSubmatch(sql, -1) {
		n, _ := strconv.Atoi(m[1])
		seen[n] = true
		highest = max(highest, n)
	}
	return highest, len(seen)
}

// Every placeholder of a built query has an argument, every argument has a
// placeholder, and the limit keeps its type.
func TestBuiltQueriesHaveOneArgumentForEachPlaceholder(t *testing.T) {
	at := time.Date(2021, 6, 10, 21, 0, 0, 0, time.UTC)
	for name, q := range map[string]TimelineQuery{
		"no filter":      {},
		"from":           {From: &at},
		"from and to":    {From: &at, To: &at},
		"keyset timed":   {From: &at, To: &at, After: &TimelineKey{At: &at, ID: 7}},
		"keyset untimed": {After: &TimelineKey{ID: 7}},
		"to and keyset":  {To: &at, After: &TimelineKey{At: &at, ID: 9}},
	} {
		for _, timed := range []bool{true, false} {
			sql, args := buildTimelineSQL("case-1", q, 1001, timed)
			if highest, distinct := highestPlaceholder(sql); highest != len(args) || distinct != len(args) {
				t.Errorf("%s (timed=%v): %d arguments for placeholders up to $%d (%d distinct)\n%s", name, timed, len(args), highest, distinct, sql)
			}
			if len(args) == 0 || args[0] != "case-1" {
				t.Errorf("%s: the first argument is %v", name, args)
				continue
			}
			if n, ok := args[len(args)-1].(int); !ok || n != 1001 {
				t.Errorf("%s (timed=%v): the limit is %T %v, want int 1001", name, timed, args[len(args)-1], args[len(args)-1])
			}
		}
	}
	var list sqlArgs
	if got := list.add("a"); got != "$1" {
		t.Errorf("first placeholder = %s", got)
	}
	if got := list.add(2); got != "$2" || len(list) != 2 {
		t.Errorf("second placeholder = %s, %d args", got, len(list))
	}
}
