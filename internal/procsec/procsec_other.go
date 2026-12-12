//go:build !linux

package procsec

// SetNonDumpable does nothing where the process flag does not exist.
func SetNonDumpable() error { return nil }
