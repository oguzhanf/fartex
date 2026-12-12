// Package procsec holds the small process-level protections of the services.
//
// A service that holds a database password in memory should not let another
// process of the same user read that memory. On Linux, a process that is not
// "dumpable" cannot be traced or have its memory and environment read through
// /proc by processes of the same user, and it leaves no core dump. The detection
// service starts a program that fartex does not write (Chainsaw), which runs as
// the same user, so the service makes itself non-dumpable before any such child
// starts.
package procsec

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// LoadSecret reads a secret file once and then makes the process non-dumpable.
// The order is the point: the secret is in memory only after the read, and the
// process is locked before the caller can start any child. An empty path means
// there is no secret file (development, tests); the process is still locked. The
// content is returned without surrounding white space and is never put into an
// error.
func LoadSecret(path string) (string, error) { return loadSecret(path, readSecretFile, SetNonDumpable) }

func loadSecret(path string, read func(string) (string, error), lock func() error) (string, error) {
	secret := ""
	if path != "" {
		var err error
		if secret, err = read(path); err != nil {
			return "", err
		}
	}
	if err := lock(); err != nil {
		return "", fmt.Errorf("the process could not be made non-dumpable: %w", err)
	}
	return secret, nil
}

func readSecretFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("the secret file could not be read: %w", err)
	}
	secret := strings.TrimSpace(string(data))
	if secret == "" {
		return "", errors.New("the secret file is empty")
	}
	return secret, nil
}
