package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSelfcheckNeedsTheLicencesAndTheSourceOffer(t *testing.T) {
	root := t.TempDir()
	paths := selfcheckPaths{
		Licences: []string{filepath.Join(root, "licenses/chainsaw/LICENCE"), filepath.Join(root, "licenses/sigma/LICENSE.Detection.Rules.md")},
		Offer:    filepath.Join(root, "app/SOURCE-OFFER.txt"),
		Rules:    filepath.Join(root, "app/rules/windows"),
	}
	if err := checkImageFiles(paths); err == nil {
		t.Fatal("an empty image passed")
	}
	for _, p := range paths.Licences {
		write(t, p, "licence text")
	}
	write(t, paths.Offer, "offer")
	err := checkImageFiles(paths)
	if err == nil || !strings.Contains(err.Error(), "rules") {
		t.Fatalf("without rules: %v", err)
	}
	write(t, filepath.Join(paths.Rules, "a/b.yml"), "title: x")
	if err := checkImageFiles(paths); err != nil {
		t.Fatalf("complete image: %v", err)
	}
	// An empty licence file is as bad as none.
	write(t, paths.Licences[0], "")
	if err := checkImageFiles(paths); err == nil {
		t.Error("an empty licence passed")
	}
}

func TestHealthcheckReadsTheAgeOfTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alive")
	t.Setenv("FARTEX_HEALTH_FILE", path)
	if err := healthcheck(); err == nil {
		t.Error("a missing file passed")
	}
	write(t, path, "ok")
	if err := healthcheck(); err != nil {
		t.Errorf("a fresh file failed: %v", err)
	}
	old := time.Now().Add(-2 * healthMaxAge)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if err := healthcheck(); err == nil {
		t.Error("a stale file passed")
	}
}
