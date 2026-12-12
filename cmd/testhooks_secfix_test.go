package cmd_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The environment variables FARTEX_TEST_* change how a service behaves, so that a
// test can stop it between two batches or shorten a deadline. They must not exist
// in a normal build: every non-test source file that names one must carry the
// fartextest build constraint. The ledger test helper reads FARTEX_TEST_DB_URL in
// the test binary only; it is the one allowed exception, because it is imported by
// test files alone.
func TestTestHooksExistOnlyInFilesWithTheFartextestBuildTag(t *testing.T) {
	root := filepath.Join("..")
	allowed := map[string]bool{filepath.Join("internal", "ledger", "ledgertest"): true}
	checked := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "web", ".private", "docs", "dist":
				return filepath.SkipDir
			}
			if allowed[rel] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		checked++
		if !strings.Contains(string(data), "FARTEX_TEST_") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, data, parser.ParseComments|parser.PackageClauseOnly)
		if err != nil {
			return err
		}
		tagged := false
		for _, group := range file.Comments {
			for _, c := range group.List {
				if strings.HasPrefix(c.Text, "//go:build") && strings.Contains(c.Text, "fartextest") && !strings.Contains(c.Text, "!fartextest") && c.Pos() < file.Package {
					tagged = true
				}
			}
		}
		if !tagged {
			t.Errorf("%s names FARTEX_TEST_ but has no //go:build fartextest constraint", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 20 {
		t.Fatalf("the walk saw %d files; it is not looking at the source tree", checked)
	}
}

func TestTestHookStubsExistForEveryTaggedFile(t *testing.T) {
	for _, dir := range []string{"fartex-detect", "fartex-collector"} {
		if _, err := os.Stat(filepath.Join(dir, "testhooks_fartextest.go")); err != nil {
			t.Errorf("%s: %v", dir, err)
		}
		stub, err := os.ReadFile(filepath.Join(dir, "testhooks_stub.go"))
		if err != nil {
			t.Errorf("%s: %v", dir, err)
			continue
		}
		if !strings.Contains(string(stub), "//go:build !fartextest") || strings.Contains(string(stub), "Getenv") {
			t.Errorf("%s: the stub must carry !fartextest and must not read the environment", dir)
		}
	}
}
