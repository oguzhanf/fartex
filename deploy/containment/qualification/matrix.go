package qualification

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
)

//go:embed matrix.json
var inventory string

// Pin exact reviewed bytes, including key spelling and ordering. Duplicate
// keys (even escaped aliases) must fail before the decoder can merge them.
const matrixSHA256 = "577d61ed8beab1194977af87f83b89494408a72184eb3712289653912c39bc27"

// Load returns a fresh copy of the reviewed disabled inventory.
func Load() (Matrix, error) {
	return parseMatrix([]byte(inventory))
}

func parseMatrix(raw []byte) (Matrix, error) {
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != matrixSHA256 {
		return Matrix{}, errors.New("unreviewed qualification matrix")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	var m Matrix
	if err := d.Decode(&m); err != nil {
		return Matrix{}, err
	}
	if d.Decode(new(any)) != io.EOF {
		return Matrix{}, errors.New("trailing matrix data")
	}
	if err := Validate(m); err != nil {
		return Matrix{}, err
	}
	return m, nil
}

type Matrix struct {
	Rows []Row `json:"rows"`
}

type Row struct {
	Action            string   `json:"action"`
	Version           uint16   `json:"version"`
	Platform          string   `json:"platform"`
	Build             string   `json:"build"`
	AdapterDigest     string   `json:"adapter_digest"`
	ObserverDigest    string   `json:"observer_digest"`
	PermissionProfile string   `json:"permission_profile"`
	KnownSurvivals    []string `json:"known_survivals"`
	RecoveryKind      string   `json:"recovery_kind"`
	AcceptanceChecks  []string `json:"acceptance_checks"`
	Status            string   `json:"status"`
	Enabled           bool     `json:"enabled"`
	UnsupportedReason string   `json:"unsupported_reason,omitempty"`
	Receipt           *Receipt `json:"receipt,omitempty"`
}

type Receipt struct {
	Lane                   string `json:"lane"`
	OwnerApprovalRef       string `json:"owner_approval_ref"`
	IndependentEvidenceRef string `json:"independent_evidence_ref"`
	ProfileDigest          string `json:"profile_digest"`
}

type variant struct{ action, platform string }

type requirements struct {
	recovery    string
	survivals   []string
	unsupported string
}

// S8 covers target platforms independently of installer platforms.
func requiredVariants() map[variant]requirements {
	isolate := requirements{recovery: "release_isolation", survivals: []string{"local_execution", "stored_data", "management", "dns", "dhcp"}}
	stop := requirements{recovery: "clean_restart", survivals: []string{"children", "relaunch", "persistent_files"}}
	return map[variant]requirements{
		{"isolate_host", "windows"}:  {recovery: isolate.recovery, survivals: append(isolate.survivals, "alternate_network_paths")},
		{"isolate_host", "linux"}:    isolate,
		{"isolate_host", "macos"}:    {unsupported: "no_macos_quarantine_actuator"},
		{"disable_account", "ad_ds"}: {recovery: "reenable_account", survivals: []string{"existing_logons", "issued_tickets", "service_sessions", "cached_logons"}},
		{"disable_account", "entra"}: {recovery: "reenable_account", survivals: []string{"access_tokens", "application_sessions", "other_issuers", "local_sessions"}},
		{"revoke_sessions", "entra"}: {recovery: "fresh_authentication", survivals: []string{"access_tokens", "application_sessions", "other_issuers", "fresh_sign_in"}},
		{"revoke_sessions", "ad_ds"}: {unsupported: "no_directory_wide_revocation_actuator"},
		{"stop_process", "windows"}:  {recovery: stop.recovery, survivals: append(stop.survivals, "other_processes", "services")},
		{"stop_process", "linux"}:    stop,
		{"stop_process", "macos"}:    {unsupported: "no_same_instance_stop_and_recovery"},
	}
}

// Validate checks the disabled qualification inventory. It grants no authority.
// No build, adapter, observer or effective permissions have been qualified yet.
// Empty digests denote absent artifacts and must never serve as wildcards.
func Validate(matrix Matrix) error {
	remaining := requiredVariants()
	for _, row := range matrix.Rows {
		key := variant{row.Action, row.Platform}
		want, ok := remaining[key]
		if !ok || row.Version != 1 {
			return errors.New("unknown or duplicate qualification variant")
		}
		delete(remaining, key)
		if err := validateRow(row, want); err != nil {
			return fmt.Errorf("%s/%s: %w", row.Action, row.Platform, err)
		}
	}
	if len(remaining) != 0 {
		return errors.New("missing S8 qualification variant")
	}
	return nil
}

func validateRow(row Row, want requirements) error {
	switch row.Status {
	case "qualified":
		// Task 13 must verify owner approval and independent isolated-lane
		// evidence against the exact profile using an external trust root.
		return errors.New("no trusted qualification receipts")
	case "unsupported":
		if want.unsupported == "" {
			return errors.New("unsupported status without an S8 reason")
		}
	case "fixture":
		if want.unsupported != "" {
			return errors.New("no fixture actuator")
		}
	case "unverified", "blocked":
	default:
		return errors.New("unknown qualification status")
	}
	if row.Enabled || row.Receipt != nil {
		return errors.New("unqualified profile must be disabled without a receipt")
	}
	if row.Build != "unverified" || row.AdapterDigest != "" || row.ObserverDigest != "" || row.PermissionProfile != "none" {
		return errors.New("unreviewed profile")
	}
	checks := []string{"independent_effect", "residual_access", "management_survival", "recovery", "single_effect"}
	if want.unsupported != "" {
		checks = []string{"zero_writes"}
	}
	if row.UnsupportedReason != want.unsupported || row.RecoveryKind != want.recovery ||
		!slices.Equal(row.KnownSurvivals, want.survivals) || !slices.Equal(row.AcceptanceChecks, checks) {
		return errors.New("changed S8 qualification requirements")
	}
	return nil
}
