// Package collector holds the files that ship with the collection service: the
// collection profiles and the pinned triage artifact. They are built into the
// fartex-collector program and into the API (which lists the profiles).
package collector

import "embed"

// Files holds profiles/*.json and artifacts/Windows.Triage.Targets.yaml.
//
//go:embed profiles/*.json artifacts/Windows.Triage.Targets.yaml
var Files embed.FS
