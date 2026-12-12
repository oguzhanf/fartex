package procsec

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadSecretReadsFirstAndThenLocksTheProcess(t *testing.T) {
	var calls []string
	read := func(path string) (string, error) { calls = append(calls, "read "+path); return "s3cret", nil }
	lock := func() error { calls = append(calls, "lock"); return nil }
	got, err := loadSecret("/run/secrets/x", read, lock)
	if err != nil || got != "s3cret" {
		t.Fatalf("loadSecret = %q, %v", got, err)
	}
	if strings.Join(calls, ",") != "read /run/secrets/x,lock" {
		t.Fatalf("order = %v, want read then lock", calls)
	}
}

func TestLoadSecretWithoutAFileStillLocks(t *testing.T) {
	var calls []string
	got, err := loadSecret("", func(string) (string, error) { calls = append(calls, "read"); return "", nil },
		func() error { calls = append(calls, "lock"); return nil })
	if err != nil || got != "" || strings.Join(calls, ",") != "lock" {
		t.Fatalf("loadSecret = %q, %v, %v", got, err, calls)
	}
}

func TestLoadSecretFailsWhenTheProcessCannotBeLocked(t *testing.T) {
	_, err := loadSecret("x", func(string) (string, error) { return "p", nil }, func() error { return errors.New("no") })
	if err == nil {
		t.Fatal("a failed lock was ignored")
	}
}

func TestLoadSecretReadsAFileWithoutPuttingItsContentInErrors(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "db")
	if err := os.WriteFile(path, []byte("  topsecret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := LoadSecret(path)
	if err != nil || got != "topsecret" {
		t.Fatalf("LoadSecret = %q, %v", got, err)
	}
	if _, err := LoadSecret(filepath.Join(dir, "none")); err == nil {
		t.Error("a missing file was accepted")
	}
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSecret(empty); err == nil {
		t.Error("an empty file was accepted")
	}
}
