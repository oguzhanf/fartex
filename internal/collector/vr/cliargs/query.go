// Package cliargs formats the same argument vector for the read client and
// offline transport recordings. It has no credential access or runner.
package cliargs

import (
	"path/filepath"
	"sort"
)

func Query(keyDir, identity, text string, env map[string]string) []string {
	args := []string{"--api_config", filepath.Join(keyDir, identity+".yaml"), "query", "--format", "jsonl"}
	names := make([]string, 0, len(env))
	for name := range env {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		args = append(args, "--env", name+"="+env[name])
	}
	return append(args, text)
}
